package runner

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fcolak/blip/internal/lab"
	"github.com/fcolak/blip/internal/measure"
	"github.com/fcolak/blip/internal/probe"
)

const (
	firstDstPort = 47000 // one per test
	firstSrcPort = 40000

	settle = 500 * time.Millisecond // how long a probe may take before it counts as lost
	warmUp = 2 * time.Second        // ARP and MAC learning, not measured
	// The warm-up goes on while probes are still being lost, but not longer than this.
	maxWarmUp = 15 * time.Second
	poll      = 100 * time.Millisecond
)

// stream is the traffic of one test.
type stream struct {
	pair     lab.Pair
	run      uint32
	basePort int
	start    int64 // when probe 0 is due
	from     int64 // when the warm-up was over; 0 while it lasts
	baseLost int   // probes lost after the warm-up, before anything was broken
	late     int64 // how far the sender fell behind at worst
	flows    []*measure.Flow
	links    []map[int]int64 // per flow: captured links, and when it was last seen there
	procs    []*helper
}

// session runs the helper processes and collects what they report.
type session struct {
	cfg     Config
	mu      sync.Mutex
	streams map[uint32]*stream
	procs   []*helper // captures
	failed  chan error
}

func newSession(cfg Config) *session {
	return &session{cfg: cfg, streams: map[uint32]*stream{}, failed: make(chan error, 64)}
}

// helper is a blip process inside the network namespace of a container.
type helper struct {
	cmd      *exec.Cmd
	stdin    io.Closer
	stopping chan struct{}
	done     chan struct{}
}

func (h *helper) stop() {
	close(h.stopping)
	h.stdin.Close()
	select {
	case <-h.done:
	case <-time.After(2 * time.Second):
		h.cmd.Process.Kill()
		<-h.done
	}
}

// launch starts a helper and waits until it is ready.
func (s *session) launch(what string, pid int, on func(probe.Record), args ...string) (*helper, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := lab.InNetns(context.Background(), pid, exe, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	h := &helper{cmd: cmd, stdin: stdin, stopping: make(chan struct{}), done: make(chan struct{})}
	ready := make(chan struct{})
	exited := make(chan error, 1)
	go func() {
		defer close(h.done)
		isReady := false
		records := bufio.NewReader(stdout)
		for {
			r, err := probe.ReadRecord(records)
			if err != nil {
				break
			}
			on(r)
			if r.Kind == probe.Ready && !isReady {
				isReady = true
				close(ready)
			}
		}
		werr := cmd.Wait()
		err := fmt.Errorf("%s stopped: %s (%v)", what, strings.TrimSpace(stderr.String()), werr)
		exited <- err
		select {
		case <-h.stopping:
		default:
			if isReady {
				s.failed <- err
			}
		}
	}()
	select {
	case <-ready:
		return h, nil
	case err := <-exited:
		return nil, err
	case <-time.After(10 * time.Second):
		h.stop()
		return nil, fmt.Errorf("%s did not start", what)
	}
}

// capture watches links, each at one end. ends[i] belongs to link number i.
func (s *session) capture(ctx context.Context, ends []lab.End) error {
	byNode := map[string][]int{}
	for i, e := range ends {
		byNode[e.Container] = append(byNode[e.Container], i)
	}
	for container, idx := range byNode {
		pid, err := lab.PID(ctx, container)
		if err != nil {
			return err
		}
		args := []string{"_capture"}
		for _, i := range idx {
			args = append(args, ends[i].Iface)
		}
		h, err := s.launch("capture on "+container, pid, func(r probe.Record) {
			if r.Kind != probe.Seen {
				return
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if st := s.streams[r.Run]; st != nil && int(r.Flow) < len(st.flows) {
				st.flows[r.Flow].MarkCrossed(r.Time)
				st.links[r.Flow][idx[r.Iface]] = r.Time
			}
		}, args...)
		if err != nil {
			return err
		}
		s.procs = append(s.procs, h)
	}
	return nil
}

// startStream starts the receiver and the sender of a test.
func (s *session) startStream(p lab.Pair, index, basePort int) (*stream, error) {
	st := &stream{pair: p, run: rand.Uint32(), basePort: basePort}
	for range s.cfg.Flows {
		st.flows = append(st.flows, &measure.Flow{Interval: int64(s.cfg.Interval)})
		st.links = append(st.links, map[int]int64{})
	}
	s.mu.Lock()
	s.streams[st.run] = st
	s.mu.Unlock()

	on := func(r probe.Record) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case r.Kind == probe.Late:
			st.late = r.Time
		case r.Kind == probe.Seen && int(r.Flow) < len(st.flows):
			st.flows[r.Flow].MarkReceived(r.Seq)
		}
	}
	onSender := func(r probe.Record) {
		on(r)
		if r.Kind == probe.Ready {
			s.mu.Lock()
			defer s.mu.Unlock()
			st.start = r.Time
			for i, f := range st.flows {
				f.First = probe.DueAt(r.Time, s.cfg.Interval, s.cfg.Flows, i, 0)
			}
		}
	}
	run := strconv.FormatUint(uint64(st.run), 10)
	port := strconv.Itoa(firstDstPort + index)
	h, err := s.launch("receiver on "+p.DstNode, p.DstPID, on, "_receive", p.DstIP, port, p.SrcIP, run)
	if err != nil {
		return nil, err
	}
	st.procs = append(st.procs, h)
	h, err = s.launch("sender on "+p.SrcNode, p.SrcPID, onSender, "_send", p.SrcIface, p.NextHop, p.SrcIP, p.DstIP, port,
		strconv.Itoa(basePort), strconv.Itoa(s.cfg.Flows), s.cfg.Interval.String(), run)
	if err != nil {
		s.stopStream(st)
		return nil, err
	}
	st.procs = append(st.procs, h)
	return st, nil
}

func (s *session) stopStream(st *stream) {
	for i := len(st.procs) - 1; i >= 0; i-- { // sender first
		st.procs[i].stop()
	}
	st.procs = nil
	s.mu.Lock()
	delete(s.streams, st.run)
	s.mu.Unlock()
}

func (s *session) close() {
	s.mu.Lock()
	var all []*stream
	for _, st := range s.streams {
		all = append(all, st)
	}
	s.mu.Unlock()
	for _, st := range all {
		s.stopStream(st)
	}
	for _, h := range s.procs {
		h.stop()
	}
	s.procs = nil
}

// wait checks cond every 100 ms until it is true or the deadline passes. It
// returns early with an error on Ctrl+C or when a helper process dies.
func (s *session) wait(ctx context.Context, deadline int64, cond func(now int64) bool) (bool, error) {
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		now := probe.Now()
		s.mu.Lock()
		ok := cond(now)
		s.mu.Unlock()
		if ok {
			return true, nil
		}
		if now >= deadline {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, errInterrupted
		case err := <-s.failed:
			return false, err
		case <-t.C:
		}
	}
}

// waitUntil waits for a moment on the shared clock.
func (s *session) waitUntil(ctx context.Context, t int64) error {
	_, err := s.wait(ctx, t, func(int64) bool { return false })
	return err
}

var errInterrupted = errors.New("interrupted")

func (st *stream) lost(from, to int64) (probes, flows int) {
	for _, f := range st.flows {
		if n := f.Lost(from, to); n > 0 {
			probes += n
			flows++
		}
	}
	return probes, flows
}

// uses tells whether a flow was seen on a captured link after the warm-up.
// Before that, switches may flood packets to links that are not on its path.
func (st *stream) uses(f *measure.Flow) bool {
	_, ok := f.FirstCross(st.from)
	return ok
}

func (st *stream) crossing() (n int) {
	for _, f := range st.flows {
		if st.uses(f) {
			n++
		}
	}
	return n
}
