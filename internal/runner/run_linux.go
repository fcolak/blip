// Package runner carries out checks and failover tests.
package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/fcolak/blip/internal/lab"
	"github.com/fcolak/blip/internal/probe"
	"github.com/fcolak/blip/internal/report"
	"github.com/fcolak/blip/internal/spec"
)

// Config is what the user asked for.
type Config struct {
	Lab      *lab.Lab
	Spec     spec.Spec
	Flows    int
	Interval time.Duration
	Timeout  time.Duration
	Log      io.Writer // progress and warnings
}

const (
	baseline     = 3 * time.Second
	stable       = 5 * time.Second // loss-free time that counts as recovered
	portAttempts = 3
	undoTimeout  = 5 * time.Minute
)

// target is the part under test: a link, or a node with all its links.
type target struct {
	failure spec.Failure
	change  *lab.Change
	watch   []lab.End // one end of each link of the part, outside a rebooted node
}

func (c Config) resolveAll(ctx context.Context) ([]lab.Pair, error) {
	var pairs []lab.Pair
	for _, t := range c.Spec.Tests {
		p, err := c.Lab.Resolve(ctx, t)
		if err != nil {
			return nil, err
		}
		pairs = append(pairs, p)
	}
	return pairs, nil
}

// target checks a failure against the lab, before anything is broken.
func (c Config) target(ctx context.Context, f spec.Failure, pairs []lab.Pair) (target, error) {
	t := target{failure: f}
	hosts := map[string]bool{}
	for _, p := range pairs {
		hosts[p.SrcNode], hosts[p.DstNode] = true, true
	}
	const noPath = "the test host %s is connected to it and has no other path; multihomed hosts are planned for v0.2"
	if f.Link != "" {
		k, err := c.Lab.FindLink(f.Link)
		if err != nil {
			return t, err
		}
		for _, e := range []lab.End{k.A, k.B} {
			if hosts[e.Node] {
				return t, fmt.Errorf("cannot fail link %s: "+noPath, k, e.Node)
			}
		}
		t.watch = []lab.End{k.A}
		t.change = c.Lab.DropLink(k)
		return t, t.change.Check(ctx)
	}
	n, ok := c.Lab.Nodes[f.Node]
	if !ok {
		return t, fmt.Errorf("the lab has no container node %s", f.Node)
	}
	if hosts[n.Name] {
		return t, fmt.Errorf("cannot reboot %s: it is a test host", n.Name)
	}
	links := c.Lab.LinksOf(n.Name)
	if len(links) == 0 {
		return t, fmt.Errorf("node %s has no links", n.Name)
	}
	for _, k := range links {
		far := k.A
		if far.Node == n.Name {
			far = k.B
		}
		if hosts[far.Node] {
			return t, fmt.Errorf("cannot reboot %s: "+noPath, n.Name, far.Node)
		}
		if far.Container == "" || far.Node == n.Name {
			return t, fmt.Errorf("cannot reboot %s: link %s does not lead to another container", n.Name, k)
		}
		t.watch = append(t.watch, far)
	}
	t.change = c.Lab.StopNode(n)
	return t, nil
}

func (c Config) logf(format string, a ...any) { fmt.Fprintf(c.Log, format+"\n", a...) }

// Run tests every failure in turn and calls each after every one. On an error
// or Ctrl+C the lab is restored before Run returns.
func Run(ctx context.Context, c Config, each func(i int, f spec.Failure, r []report.Result), warn func(string)) error {
	pairs, err := c.resolveAll(ctx)
	if err != nil {
		return err
	}
	var targets []target
	for _, f := range c.Spec.Fail { // find mistakes before breaking anything
		t, err := c.target(ctx, f, pairs)
		if err != nil {
			return err
		}
		targets = append(targets, t)
	}
	for i, t := range targets {
		c.logf("[%d/%d] %s", i+1, len(targets), t.failure)
		r, err := c.runOne(ctx, t, pairs, warn)
		if err != nil {
			return fmt.Errorf("%s: %w", t.failure, err)
		}
		each(i, t.failure, r)
	}
	return nil
}

func (c Config) runOne(ctx context.Context, t target, pairs []lab.Pair, warn func(string)) (res []report.Result, err error) {
	s := newSession(c)
	defer s.close()
	if err := s.capture(ctx, t.watch); err != nil {
		return nil, err
	}
	streams, err := s.prepare(ctx, pairs, true)
	if err != nil {
		return nil, err
	}
	var used []*stream
	for _, st := range streams {
		n := st.crossing()
		c.logf("  %s: %d of %d flows use the %s", st.pair.Test.Name, n, c.Flows, part(t.failure))
		if n > 0 {
			used = append(used, st)
		}
	}
	if len(used) == 0 {
		for _, st := range streams {
			res = append(res, c.result(t, st, report.Inconclusive))
		}
		return res, nil
	}

	// Break it. From here on the lab must be restored on every way out. The
	// change itself is not interrupted by Ctrl+C, only the waiting is.
	undone := false
	undo := func() error {
		undone = true
		uctx, cancel := context.WithTimeout(context.Background(), undoTimeout)
		defer cancel()
		if err := t.change.Undo(uctx); err != nil {
			return fmt.Errorf("the lab is NOT restored (%s): %w; fix the cause and run: blip clean", t.change, err)
		}
		return nil
	}
	defer func() {
		if !undone {
			c.logf("  restoring the lab")
			err = errors.Join(err, undo())
		}
	}()
	c.logf("  breaking it, then waiting until all flows are loss-free for %s", stable)
	failStart := probe.Now()
	if err := t.change.Apply(context.WithoutCancel(ctx)); err != nil {
		return nil, err
	}
	failEnd := probe.Now()
	stableSince := func(from int64) func(int64) bool {
		return func(now int64) bool {
			to := now - int64(settle)
			if to-int64(stable) < from {
				return false
			}
			for _, st := range streams {
				if n, _ := st.lost(to-int64(stable), to); n > 0 {
					return false
				}
			}
			return true
		}
	}
	back, err := s.wait(ctx, failEnd+int64(c.Timeout), stableSince(failEnd))
	if err != nil {
		return nil, err
	}
	failBack := s.recovered(streams, back)

	c.logf("  restoring it, then waiting until probes use it again and are loss-free for %s", stable)
	restoreStart := probe.Now()
	if err := undo(); err != nil {
		return nil, err
	}
	restoreEnd := probe.Now()
	back, err = s.wait(ctx, restoreEnd+int64(c.Timeout), func(now int64) bool {
		from := restoreEnd
		for _, st := range used {
			at, ok := st.firstCross(restoreStart)
			if !ok {
				return false
			}
			from = max(from, at)
		}
		return stableSince(from)(now)
	})
	if err != nil {
		return nil, err
	}
	restBack := s.recovered(streams, back)
	end := probe.Now() - int64(settle)

	s.mu.Lock()
	defer s.mu.Unlock()
	for i, st := range streams {
		if st.crossing() == 0 {
			res = append(res, c.result(t, st, report.Inconclusive))
			continue
		}
		_, crossed := st.firstCross(restoreStart)
		r := c.result(t, st, report.OK)
		for j, f := range st.flows {
			fail, rec := f.Phases(failStart, restoreStart, end)
			fl := &r.Flows[j]
			fl.Lost, fl.RecoveryLost = fail.Lost, rec.Lost
			if failBack[i][j] {
				fl.FailoverMS = report.MS(fail.Outage)
			}
			if restBack[i][j] && crossed {
				fl.RecoveryMS = report.MS(rec.Outage)
			}
			if fl.FailoverMS == nil || fl.RecoveryMS == nil {
				r.Status = report.NotRecovered
			}
		}
		res = append(res, r)
		if !crossed {
			warn(fmt.Sprintf("%s: %s did not use the %s again within %s", t.failure, st.pair.Test.Name, part(t.failure), c.Timeout))
		}
		if st.late > int64(c.Interval) {
			warn(fmt.Sprintf("%s: the sender of %s fell behind by up to %s, so its times are less accurate; this machine is busy",
				t.failure, st.pair.Test.Name, time.Duration(st.late).Round(time.Millisecond)))
		}
	}
	return res, nil
}

func part(f spec.Failure) string {
	if f.Node != "" {
		return "node"
	}
	return "link"
}

// recovered tells for each flow whether it is loss-free now. all skips the
// check when every flow is known to be.
func (s *session) recovered(streams []*stream, all bool) [][]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	to := probe.Now() - int64(settle)
	out := make([][]bool, len(streams))
	for i, st := range streams {
		for _, f := range st.flows {
			out[i] = append(out[i], all || f.Lost(to-int64(stable), to) == 0)
		}
	}
	return out
}

func (st *stream) firstCross(t int64) (first int64, ok bool) {
	for _, f := range st.flows {
		if at, seen := f.FirstCross(t); seen && (!ok || at < first) {
			first, ok = at, true
		}
	}
	return first, ok
}

func (c Config) result(t target, st *stream, status string) report.Result {
	r := report.Result{Failure: t.failure, Test: st.pair.Test.Name, Status: status, IntervalMS: *report.MS(c.Interval)}
	for i, f := range st.flows {
		_, on := f.FirstCross(0)
		r.Flows = append(r.Flows, report.Flow{ID: i + 1, SrcPort: st.basePort + i, OnFailedPart: on})
	}
	return r
}

// prepare starts all tests and checks the baseline. With retry, a test whose
// flows all miss the captured links is started again with other source ports.
func (s *session) prepare(ctx context.Context, pairs []lab.Pair, retry bool) ([]*stream, error) {
	streams := make([]*stream, len(pairs))
	ports := max(1000, s.cfg.Flows)
	for attempt := range portAttempts {
		var measureEnd int64
		started := false
		for i, p := range pairs {
			if streams[i] != nil {
				if streams[i].crossing() > 0 {
					continue
				}
				s.stopStream(streams[i])
			}
			var err error
			if streams[i], err = s.startStream(p, i, firstSrcPort+attempt*ports); err != nil {
				return nil, err
			}
			started = true
			measureEnd = streams[i].start + int64(warmUp+baseline)
		}
		if !started {
			break
		}
		if attempt == 0 {
			s.cfg.logf("  checking the baseline")
		} else {
			s.cfg.logf("  no flow uses it in some tests, trying other source ports")
		}
		if err := s.waitUntil(ctx, measureEnd+int64(settle)); err != nil {
			return nil, err
		}
		if err := s.checkBaseline(streams, measureEnd); err != nil {
			return streams, err
		}
		if !retry {
			break
		}
	}
	return streams, nil
}

func (s *session) checkBaseline(streams []*stream, end int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var bad []string
	for _, st := range streams {
		if n, flows := st.lost(end-int64(baseline), end); n > 0 {
			total := s.cfg.Flows * int(baseline/s.cfg.Interval)
			bad = append(bad, fmt.Sprintf("%s lost %d of about %d probes on %d of %d flows",
				st.pair.Test.Name, n, total, flows, s.cfg.Flows))
		}
	}
	if len(bad) == 0 {
		return nil
	}
	return fmt.Errorf("probes are lost before anything is broken: %s; check that the hosts can ping each other, "+
		"or use a longer --interval than %s", strings.Join(bad, "; "), s.cfg.Interval)
}

// Check shows the endpoints and which links each flow uses. It breaks nothing.
func Check(ctx context.Context, c Config, w io.Writer) error {
	pairs, err := c.resolveAll(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "lab %s\n\n", c.Lab.Name)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprint(tw, "  test\tfrom\tto\n")
	for _, p := range pairs {
		fmt.Fprintf(tw, "  %s\t%s:%s %s\t%s:%s %s\n", p.Test.Name, p.SrcNode, p.SrcIface, p.SrcIP, p.DstNode, p.DstIface, p.DstIP)
	}
	tw.Flush()
	fmt.Fprintln(w)

	var links []lab.Link
	var ends []lab.End
	for _, k := range c.Lab.Links {
		switch {
		case k.A.Container != "":
			ends = append(ends, k.A)
		case k.B.Container != "":
			ends = append(ends, k.B)
		default:
			continue
		}
		links = append(links, k)
	}
	s := newSession(c)
	defer s.close()
	if err := s.capture(ctx, ends); err != nil {
		return err
	}
	streams, baseErr := s.prepare(ctx, pairs, false)
	if baseErr != nil && (len(streams) == 0 || errors.Is(baseErr, errInterrupted)) {
		return baseErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprint(tw, "  link")
	for _, st := range streams {
		fmt.Fprintf(tw, "\t%s", st.pair.Test.Name)
	}
	fmt.Fprintln(tw)
	for i, k := range links {
		fmt.Fprintf(tw, "  %s", k)
		for _, st := range streams {
			n := 0
			for _, seen := range st.links {
				if seen[i] {
					n++
				}
			}
			fmt.Fprintf(tw, "\t%d/%d", n, c.Flows)
		}
		fmt.Fprintln(tw)
	}
	tw.Flush()
	return baseErr
}
