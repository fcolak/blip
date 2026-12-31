// Package runner carries out checks and failover tests.
package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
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
	Repeat   int       // how often to test each failure
	Log      io.Writer // progress and warnings
}

const (
	baseline     = 3 * time.Second
	stable       = 5 * time.Second // loss-free time that counts as recovered
	portAttempts = 3
	undoTimeout  = 5 * time.Minute

	// Routers send BGP keepalives every 30 s by default and detect a silent
	// failure a fixed time after the last one. Repeated runs follow each other
	// in a regular rhythm, so without a varying delay they would all break the
	// link at the same point of that cycle and give misleadingly similar results.
	timerCycle = 30 * time.Second
)

// target is the part under test: a link, or a node with all its links.
type target struct {
	failure spec.Failure
	what    string // for people, such as "node spine1"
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
func (c Config) target(f spec.Failure, pairs []lab.Pair) (target, error) {
	t := target{failure: f}
	hosts := map[string]bool{}
	for _, p := range pairs {
		hosts[p.SrcNode], hosts[p.DstNode] = true, true
	}
	// Without another path there is no failover, only the time until the restore.
	otherPath := func(what string, broken func(lab.Link) bool) error {
		for _, p := range pairs {
			if !c.Lab.Connected(p.SrcNode, p.DstNode, broken, func(n string) bool { return hosts[n] }) {
				return fmt.Errorf("cannot test %s: %s and %s have no other path, so there is no failover to measure",
					what, p.SrcNode, p.DstNode)
			}
		}
		return nil
	}
	if f.Link != "" {
		k, err := c.Lab.FindLink(f.Link)
		if err != nil {
			return t, err
		}
		t.what = "link " + k.String()
		if err := otherPath(t.what, func(o lab.Link) bool { return o == k }); err != nil {
			return t, err
		}
		t.watch = []lab.End{k.A}
		t.change = c.Lab.DropLink(k)
		if f.Mode == spec.Down {
			// Watch the end that only loses its carrier and stays enabled.
			t.watch = []lab.End{k.B}
			t.change = c.Lab.LinkDown(k)
		}
		return t, nil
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
		if far.Container == "" || far.Node == n.Name {
			return t, fmt.Errorf("cannot reboot %s: link %s does not lead to another container", n.Name, k)
		}
		t.watch = append(t.watch, far)
	}
	t.what = "node " + n.Name
	if err := otherPath(t.what, func(k lab.Link) bool { return k.Has(n.Name) }); err != nil {
		return t, err
	}
	t.change = c.Lab.StopNode(n)
	return t, nil
}

// stepf logs the steps of a run, unless there are many runs.
func (c Config) stepf(format string, a ...any) {
	if c.Repeat <= 1 {
		c.logf(format, a...)
	}
}

// delays returns how long each run waits before it breaks something. They
// cover the timer cycle evenly, in random order.
func delays(n int, r *rand.Rand) []time.Duration {
	out := make([]time.Duration, n)
	if n <= 1 {
		return out
	}
	for i, slot := range r.Perm(n) {
		out[i] = time.Duration((float64(slot) + r.Float64()) / float64(n) * float64(timerCycle))
	}
	return out
}

func (c Config) logf(format string, a ...any) { fmt.Fprintf(c.Log, format+"\n", a...) }

// Run tests every failure in turn, c.Repeat times each. It calls done once per
// failure with the results of all its runs. On an error or Ctrl+C the lab is
// restored, and done still gets the runs that were finished.
func Run(ctx context.Context, c Config, done func(report.Outcome), warn func(string)) error {
	pairs, err := c.resolveAll(ctx)
	if err != nil {
		return err
	}
	var targets []target
	for _, f := range c.Spec.Fail { // find mistakes before breaking anything
		t, err := c.target(f, pairs)
		if err != nil {
			return err
		}
		if err := t.change.Check(ctx); err != nil {
			return err
		}
		targets = append(targets, t)
	}
	for i, t := range targets {
		o := report.Outcome{What: t.what, Failure: t.failure, Timeout: c.Timeout, Planned: c.Repeat}
		err := c.repeat(ctx, fmt.Sprintf("Failure %d of %d: %s", i+1, len(targets), t.what), t, pairs, &o, warn)
		if len(o.Results) > 0 {
			done(o)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", t.failure, err)
		}
	}
	return nil
}

func (c Config) repeat(ctx context.Context, title string, t target, pairs []lab.Pair, o *report.Outcome, warn func(string)) error {
	if c.Repeat > 1 {
		title += fmt.Sprintf(", %d runs", c.Repeat)
	}
	c.logf("%s", title)
	for n, delay := range delays(c.Repeat, rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))) {
		if c.Repeat > 1 {
			c.logf("  run %d of %d: checking for loss, then breaking the %s after a random wait of %s",
				n+1, c.Repeat, part(t.failure), delay.Round(time.Second))
		}
		res, err := c.runOne(ctx, t, pairs, delay, func(w string) {
			if c.Repeat > 1 {
				w = fmt.Sprintf("run %d: %s", n+1, w)
			}
			warn(w)
		})
		if err != nil {
			return err
		}
		used := false
		var lines []string
		for i := range res {
			res[i].Run = n + 1
			used = used || res[i].Status != report.Inconclusive
			lines = append(lines, report.RunLine(res[i]))
		}
		o.Results = append(o.Results, res...)
		if c.Repeat > 1 {
			c.logf("     longest outage: %s", strings.Join(lines, ", "))
		}
		if !used && n == 0 {
			return nil // nothing was broken, and trying again would not change that
		}
	}
	return nil
}

func (c Config) runOne(ctx context.Context, t target, pairs []lab.Pair, delay time.Duration, warn func(string)) (res []report.Result, err error) {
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
		c.stepf("     test %s: %d of %d flows use this %s", st.pair.Test.Name, n, c.Flows, part(t.failure))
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

	if err := s.waitUntil(ctx, probe.Now()+int64(delay)); err != nil {
		return nil, err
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
			c.logf("  stopping early, restoring the lab")
			err = errors.Join(err, undo())
		}
	}()
	breaking, restoring := "dropping all packets on the link", "removing the packet drop"
	if t.failure.Mode == spec.Down {
		breaking, restoring = "taking the link down", "bringing the link up"
	}
	if t.failure.Node != "" {
		breaking, restoring = "stopping the node", "starting the node"
	}
	c.stepf("  2. %s, then waiting for traffic to flow again (at most %s)", breaking, c.Timeout)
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

	c.stepf("  3. %s, then waiting for traffic to use the %s again (at most %s)", restoring, part(t.failure), c.Timeout)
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
		r.Flows = append(r.Flows, report.Flow{ID: i + 1, SrcPort: st.basePort + i, OnFailedPart: st.uses(f)})
	}
	return r
}

// prepare starts all tests and checks the baseline. With retry, a test whose
// flows all miss the captured links is started again with other source ports.
func (s *session) prepare(ctx context.Context, pairs []lab.Pair, retry bool) ([]*stream, error) {
	streams := make([]*stream, len(pairs))
	ports := max(1000, s.cfg.Flows)
	for attempt := range portAttempts {
		var start int64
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
			start = streams[i].start
		}
		if !started {
			break
		}
		if attempt == 0 {
			if retry {
				s.cfg.stepf("  1. sending %d flows per test, to check for loss and see which flows use it", s.cfg.Flows)
			}
		} else {
			s.cfg.stepf("     no flow of some tests uses it, trying other source ports")
		}
		if err := s.awaitWarm(ctx, streams, start); err != nil {
			return nil, err
		}
		if err := s.checkBaseline(streams); err != nil {
			return streams, err // complete, so that check can still show the paths
		}
		if !retry {
			break
		}
	}
	return streams, nil
}

// awaitWarm ends the warm-up at the first moment that is followed by a baseline
// without loss, or gives up after maxWarmUp. It says so when that took longer
// than usual, because loss that comes and goes can be a fault of the lab.
func (s *session) awaitWarm(ctx context.Context, streams []*stream, start int64) error {
	var from int64
	first := start + int64(warmUp)
	last := start + int64(maxWarmUp)
	lost := 0
	clean, err := s.wait(ctx, last+int64(baseline+settle), func(now int64) bool {
		from = min(now-int64(baseline+settle), last)
		if from < first {
			return false
		}
		n := 0
		for _, st := range streams {
			m, _ := st.lost(from, from+int64(baseline))
			n += m
		}
		return n == 0
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, st := range streams {
		st.from = from
		n, _ := st.lost(first, from)
		lost += n
	}
	if clean && lost > 0 {
		s.cfg.logf("     note: %d packets were lost or late in the first %s, then none for %s; they are not counted",
			lost, time.Duration(from-start).Round(100*time.Millisecond), baseline)
	}
	return nil
}

func (s *session) checkBaseline(streams []*stream) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var bad []string
	for _, st := range streams {
		n, flows := st.lost(st.from, st.from+int64(baseline))
		st.baseLost = n
		if n > 0 {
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

// Check finds the path of every flow and what can be broken on it. It breaks
// nothing. When packets are lost, it returns both a result and an error.
func Check(ctx context.Context, c Config) (*report.Check, error) {
	pairs, err := c.resolveAll(ctx)
	if err != nil {
		return nil, err
	}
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
	c.logf("Checking lab %s: sending %d flows per test for at least %s and watching every link. Nothing will be broken.",
		c.Lab.Name, c.Flows, warmUp+baseline)
	s := newSession(c)
	defer s.close()
	if err := s.capture(ctx, ends); err != nil {
		return nil, err
	}
	streams, baseErr := s.prepare(ctx, pairs, false)
	if streams == nil {
		return nil, baseErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := &report.Check{Lab: c.Lab.Name}
	for _, st := range streams {
		p := st.pair
		t := report.CheckedTest{
			Name:       p.Test.Name,
			From:       report.Host{Node: p.SrcNode, Iface: p.SrcIface, IP: p.SrcIP},
			To:         report.Host{Node: p.DstNode, Iface: p.DstIface, IP: p.DstIP},
			LostProbes: st.baseLost,
		}
		onLink := make([]int, len(links))
		onNode := map[string]int{}
		var nodes []string
		for i, seen := range st.links {
			var used []lab.Link
			nodesSeen := map[string]bool{}
			for j, k := range links {
				if at, ok := seen[j]; !ok || at < st.from {
					continue
				}
				used = append(used, k)
				onLink[j]++
				for _, n := range []string{k.A.Node, k.B.Node} {
					if nodesSeen[n] {
						continue
					}
					nodesSeen[n] = true
					if onNode[n] == 0 {
						nodes = append(nodes, n)
					}
					onNode[n]++
				}
			}
			t.Flows = append(t.Flows, report.FlowPath{ID: i + 1, SrcPort: st.basePort + i, Path: lab.Path(used, p.SrcNode, p.DstNode)})
		}
		for j, k := range links {
			f := spec.Failure{Link: k.A.String(), Mode: spec.Silent}
			if _, err := c.target(f, pairs); err == nil && onLink[j] > 0 {
				t.Options = append(t.Options, report.Option{Failure: f, Between: k.A.Node + " - " + k.B.Node, Flows: onLink[j]})
			}
		}
		slices.Sort(nodes)
		for _, n := range nodes {
			f := spec.Failure{Node: n, Mode: spec.Reboot}
			if _, err := c.target(f, pairs); err == nil {
				t.Options = append(t.Options, report.Option{Failure: f, Flows: onNode[n]})
			}
		}
		out.Tests = append(out.Tests, t)
	}
	return out, baseErr
}
