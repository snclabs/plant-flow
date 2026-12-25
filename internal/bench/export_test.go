package bench

import (
	"runtime"

	"github.com/snclabs/plant-flow/internal/engine"
)

// SetWarmUpRounds sets the number of rounds of the warm-up and returns the number it had.
func SetWarmUpRounds(n int) int {
	old := warmUpRounds
	warmUpRounds = n
	return old
}

// WarmUpRounds returns the number of rounds of the warm-up.
func WarmUpRounds() int {
	return warmUpRounds
}

// TimedOps holds the timed operations of one layout: the i-th zone query, search and subtree
// query, and a whole timed round.
type TimedOps struct {
	Layout  string
	Queries int
	Traces  int
	Zone    func(i int) int64
	Trace   func(i int) int64
	// Subtree is nil when the network is not a tree.
	Subtree func(i int) int64
	// Round is a whole timed round, with its bookkeeping.
	Round func() int64
	// Collections returns the garbage collections counted in the timed rounds so far.
	Collections func() int64
}

// OpenTimedOps builds the data and the layouts of o as Run does and returns the timed
// operations of each layout. The caller calls done when it is finished.
func OpenTimedOps(o Options) (ops []TimedOps, done func(), err error) {
	if err := o.Validate(); err != nil {
		return nil, nil, err
	}
	net, w, hot, _, err := prepare(o)
	if err != nil {
		return nil, nil, err
	}
	db, all, err := openViews(o, net, w, hot)
	if err != nil {
		return nil, nil, err
	}
	ms := new(runtime.MemStats)
	for _, v := range all {
		t := TimedOps{
			Layout:      v.policy.Label(),
			Queries:     len(v.zoneMembers),
			Traces:      len(v.traceStart),
			Zone:        v.zone,
			Trace:       v.trace,
			Round:       func() int64 { return v.timedRound(0, ms) },
			Collections: func() int64 { return v.gc },
		}
		if v.subFrom != nil {
			t.Subtree = v.subtree
		}
		ops = append(ops, t)
	}
	return ops, func() { db.Close() }, nil
}

// fakeCounter is a miss counter whose readings come from a function.
type fakeCounter struct {
	read_  func() (uint64, error)
	closed *int
}

func (c *fakeCounter) read() (uint64, error) { return c.read_() }
func (c *fakeCounter) close()                { *c.closed++ }

// SetMissCounter puts a counter of cache misses in the place of the one of the system: open
// either fails, or returns the function that gives the readings and the name of the event.
// closed is counted up when the counter is closed. The returned function puts the counter of
// the system back.
func SetMissCounter(open func() (read func() (uint64, error), event string, err error), closed *int) (restore func()) {
	old := openMissCounter
	openMissCounter = func() (missCounter, string, error) {
		read, event, err := open()
		if err != nil {
			return nil, "", err
		}
		return &fakeCounter{read_: read, closed: closed}, event, nil
	}
	return func() { openMissCounter = old }
}

// Turn returns which of n layouts is timed k-th in a round.
func Turn(k, round, n int) int {
	return turn(k, round, n)
}

// Distribution returns what is reported for the samples of some rounds, in nanoseconds.
func Distribution(rounds [][]int64) *engine.OrderedMap {
	return row(newDist(rounds))
}

// Hot returns the hot zones of a run that receive a query, in the order of their first query,
// and the zones of the network.
func Hot(o Options) (hot, zones []string, err error) {
	net, _, hot, _, err := prepare(o)
	if err != nil {
		return nil, nil, err
	}
	return hot, net.Zones, nil
}
