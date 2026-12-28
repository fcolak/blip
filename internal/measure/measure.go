// Package measure turns received sequence numbers into outages. It has no I/O.
package measure

import "time"

// Flow collects what is known about the probes of one flow. Times are
// nanoseconds on the clock shared by all blip processes.
type Flow struct {
	First    int64 // when probe 0 is due
	Interval int64
	got      []bool
	crossed  []int64 // when a probe was seen on the part under test
}

// MarkReceived records that a probe arrived.
func (f *Flow) MarkReceived(seq uint32) {
	for int(seq) >= len(f.got) {
		f.got = append(f.got, false)
	}
	f.got[seq] = true
}

// MarkCrossed records that a probe was captured on the part under test.
func (f *Flow) MarkCrossed(at int64) { f.crossed = append(f.crossed, at) }

// FirstCross returns the first crossing at or after t.
func (f *Flow) FirstCross(t int64) (int64, bool) {
	for i := len(f.crossed) - 1; i >= 0; i-- { // recent ones matter most
		if f.crossed[i] < t {
			if i+1 < len(f.crossed) {
				return f.crossed[i+1], true
			}
			return 0, false
		}
	}
	if len(f.crossed) > 0 {
		return f.crossed[0], true
	}
	return 0, false
}

func (f *Flow) due(seq int) int64 { return f.First + int64(seq)*f.Interval }

// seqAt returns the first probe due at or after t.
func (f *Flow) seqAt(t int64) int {
	if t <= f.First {
		return 0
	}
	return int((t - f.First + f.Interval - 1) / f.Interval)
}

func (f *Flow) received(seq int) bool { return seq < len(f.got) && f.got[seq] }

// Lost counts the lost probes that were due in [from, to).
func (f *Flow) Lost(from, to int64) int {
	n := 0
	for s, end := f.seqAt(from), f.seqAt(to); s < end; s++ {
		if !f.received(s) {
			n++
		}
	}
	return n
}

// Loss is the loss in one phase of a run.
type Loss struct {
	Outage time.Duration // longest run of lost probes x interval
	Lost   int           // all lost probes
}

// Phases splits the loss of a flow into failover and recovery. A run of lost
// probes belongs to the phase in which it starts. A run that was under way at
// failStart is failover, because probes in flight at that moment are lost too.
// Only probes due before end count, so end must leave time for late arrivals.
func (f *Flow) Phases(failStart, restoreStart, end int64) (failover, recovery Loss) {
	last := f.seqAt(end)
	for s := 0; s < last; s++ {
		if f.received(s) {
			continue
		}
		first := s
		for s+1 < last && !f.received(s+1) {
			s++
		}
		if f.due(s) < failStart {
			continue // ended before the failure
		}
		p := &failover
		if f.due(first) >= restoreStart {
			p = &recovery
		}
		n := s - first + 1
		p.Lost += n
		p.Outage = max(p.Outage, time.Duration(int64(n)*f.Interval))
	}
	return failover, recovery
}
