//go:build !linux

package bench

import "errors"

// openLLCCounter says that cache misses cannot be counted here: the counters are read through
// perf_event_open, which only Linux has.
func openLLCCounter() (missCounter, string, error) {
	return nil, "", errors.New("hardware counters are read through perf_event_open, which only Linux has")
}
