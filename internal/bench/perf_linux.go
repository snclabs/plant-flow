//go:build linux

package bench

import (
	"encoding/binary"
	"errors"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

// What perf_event_open(2) documents, as far as one counter of cache misses needs it.
const (
	// perfTypeHardware and perfTypeHWCache are the values of perf_event_attr.type for the
	// generalised hardware events and for the hardware cache events.
	perfTypeHardware = 0
	perfTypeHWCache  = 3
	// perfCountHWCacheMisses is the generalised event "cache misses" (PERF_COUNT_HW_CACHE_MISSES).
	perfCountHWCacheMisses = 3
	// A hardware cache event is cache | operation<<8 | result<<16; this is the last-level
	// cache (PERF_COUNT_HW_CACHE_LL), reads (..._OP_READ), misses (..._RESULT_MISS).
	perfCacheLLReadMiss = 2 | 0<<8 | 1<<16
	// perfAttrSize is PERF_ATTR_SIZE_VER0, the size of the first published perf_event_attr.
	// Every kernel takes it, and nothing a plain counter needs lies beyond it.
	perfAttrSize = 64
	// The flags of perf_event_attr are one-bit fields of a 64-bit word, counted from the
	// lowest bit on a little-endian machine: exclude_kernel is the sixth, exclude_hv the
	// seventh. Without them the counter would need the right to observe the kernel.
	perfExcludeKernel = 1 << 5
	perfExcludeHV     = 1 << 6
	// perfFlagFDCloexec closes the descriptor in a child process.
	perfFlagFDCloexec = 8
)

// Offsets of the fields of perf_event_attr that are set; all others stay zero.
const (
	perfOffType   = 0  // __u32 type
	perfOffSize   = 4  // __u32 size
	perfOffConfig = 8  // __u64 config
	perfOffFlags  = 40 // the one-bit fields
)

// perfAttr returns a perf_event_attr for one counter that counts in user mode only and starts
// counting when it is opened. order is the byte order of the machine.
func perfAttr(order binary.ByteOrder, typ uint32, config uint64) [perfAttrSize]byte {
	var a [perfAttrSize]byte
	order.PutUint32(a[perfOffType:], typ)
	order.PutUint32(a[perfOffSize:], perfAttrSize)
	order.PutUint64(a[perfOffConfig:], config)
	flags := uint64(perfExcludeKernel | perfExcludeHV)
	if order == binary.ByteOrder(binary.BigEndian) {
		// A big-endian C compiler hands out one-bit fields from the highest bit down.
		flags = 1<<(63-5) | 1<<(63-6)
	}
	order.PutUint64(a[perfOffFlags:], flags)
	return a
}

// nativeOrder returns the byte order of the machine.
func nativeOrder() binary.ByteOrder {
	if binary.NativeEndian.Uint16([]byte{1, 0}) == 1 {
		return binary.LittleEndian
	}
	return binary.BigEndian
}

// perfCounter is an open counter of the calling thread.
type perfCounter struct {
	fd int
}

func (c *perfCounter) read() (uint64, error) {
	var buf [8]byte
	n, err := syscall.Read(c.fd, buf[:])
	if err != nil {
		return 0, errors.New("reading the cache-miss counter: " + err.Error())
	}
	if n != len(buf) {
		return 0, errors.New("reading the cache-miss counter: short read")
	}
	return binary.NativeEndian.Uint64(buf[:]), nil
}

func (c *perfCounter) close() {
	syscall.Close(c.fd)
}

// openLLCCounter opens a counter of last-level-cache misses for the calling thread, on
// whichever processor it runs: the cache event "last level, read, miss" if the processor has
// it, else the generalised event "cache misses". The caller must have locked its goroutine to
// the thread. The error says why the system refused; on most systems it does unless
// kernel.perf_event_paranoid is 2 or lower.
func openLLCCounter() (missCounter, string, error) {
	events := []struct {
		name   string
		typ    uint32
		config uint64
	}{
		{"last-level cache read misses (PERF_TYPE_HW_CACHE)", perfTypeHWCache, perfCacheLLReadMiss},
		{"cache misses (PERF_COUNT_HW_CACHE_MISSES)", perfTypeHardware, perfCountHWCacheMisses},
	}
	var refused syscall.Errno
	for i, ev := range events {
		attr := perfAttr(nativeOrder(), ev.typ, ev.config)
		// perf_event_open(attr, pid 0: the calling thread, cpu -1: any, group -1: none, flags).
		fd, _, errno := syscall.Syscall6(syscall.SYS_PERF_EVENT_OPEN, uintptr(unsafe.Pointer(&attr[0])), 0, ^uintptr(0), ^uintptr(0), perfFlagFDCloexec, 0)
		if errno == 0 {
			return &perfCounter{fd: int(fd)}, ev.name, nil
		}
		if i == 0 {
			refused = errno
		}
	}
	reason := "perf_event_open: " + refused.Error()
	if level, err := os.ReadFile("/proc/sys/kernel/perf_event_paranoid"); err == nil {
		reason += " (kernel.perf_event_paranoid is " + strings.TrimSpace(string(level)) + ")"
	}
	return nil, "", errors.New(reason)
}
