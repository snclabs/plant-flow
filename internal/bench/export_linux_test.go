//go:build linux

package bench

import (
	"encoding/binary"
	"runtime"
)

// The events the counter of the system is opened with.
const (
	PerfTypeHardware       = perfTypeHardware
	PerfTypeHWCache        = perfTypeHWCache
	PerfCountHWCacheMisses = perfCountHWCacheMisses
	PerfCacheLLReadMiss    = perfCacheLLReadMiss
)

// PerfAttr returns the encoded perf_event_attr.
func PerfAttr(order binary.ByteOrder, typ uint32, config uint64) []byte {
	a := perfAttr(order, typ, config)
	return a[:]
}

// NativeOrder returns the byte order of the machine.
func NativeOrder() binary.ByteOrder {
	return nativeOrder()
}

// SystemCounter opens the counter of the system on a locked thread and hands its readings to
// use; it returns the name of the event, or the error of the system.
func SystemCounter(use func(read func() (uint64, error))) (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c, event, err := openLLCCounter()
	if err != nil {
		return "", err
	}
	defer c.close()
	use(c.read)
	return event, nil
}
