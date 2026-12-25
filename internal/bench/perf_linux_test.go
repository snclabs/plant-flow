//go:build linux

package bench_test

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/bench"
)

// The attribute structure handed to perf_event_open, byte for byte against the layout that
// perf_event_open(2) and include/uapi/linux/perf_event.h document:
//
//	offset  0  __u32 type
//	offset  4  __u32 size            64 = PERF_ATTR_SIZE_VER0
//	offset  8  __u64 config
//	offset 16  __u64 sample_period   0
//	offset 24  __u64 sample_type     0
//	offset 32  __u64 read_format     0: a read gives the count alone, 8 bytes
//	offset 40  __u64 one-bit fields  disabled, inherit, pinned, exclusive, exclude_user,
//	                                 exclude_kernel, exclude_hv, ... in this order
//	offset 48  __u32 wakeup_events, __u32 bp_type, __u64 config1: 0
func TestThePerfEventAttributeIsEncodedAsDocumented(t *testing.T) {
	zeros := func(n int) []byte { return make([]byte, n) }
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	cases := []struct {
		name   string
		order  binary.ByteOrder
		typ    uint32
		config uint64
		want   []byte
	}{
		{
			"last-level cache read misses, little-endian", binary.LittleEndian, bench.PerfTypeHWCache, bench.PerfCacheLLReadMiss,
			join(
				[]byte{3, 0, 0, 0},  // type: PERF_TYPE_HW_CACHE
				[]byte{64, 0, 0, 0}, // size
				// config: cache 2 (LL) in the lowest byte, operation 0 (read) in the next,
				// result 1 (miss) in the third.
				[]byte{2, 0, 1, 0, 0, 0, 0, 0},
				zeros(24),
				// exclude_kernel is the sixth one-bit field and exclude_hv the seventh: 0x60.
				[]byte{0x60, 0, 0, 0, 0, 0, 0, 0},
				zeros(16)),
		},
		{
			"cache misses, little-endian", binary.LittleEndian, bench.PerfTypeHardware, bench.PerfCountHWCacheMisses,
			join(
				[]byte{0, 0, 0, 0}, // type: PERF_TYPE_HARDWARE
				[]byte{64, 0, 0, 0},
				[]byte{3, 0, 0, 0, 0, 0, 0, 0}, // config: PERF_COUNT_HW_CACHE_MISSES
				zeros(24),
				[]byte{0x60, 0, 0, 0, 0, 0, 0, 0},
				zeros(16)),
		},
		{
			// A big-endian compiler hands out one-bit fields from the highest bit down, so
			// the sixth and seventh fields are the bits 0x04 and 0x02 of the first byte.
			"last-level cache read misses, big-endian", binary.BigEndian, bench.PerfTypeHWCache, bench.PerfCacheLLReadMiss,
			join(
				[]byte{0, 0, 0, 3},
				[]byte{0, 0, 0, 64},
				[]byte{0, 0, 0, 0, 0, 1, 0, 2},
				zeros(24),
				[]byte{0x06, 0, 0, 0, 0, 0, 0, 0},
				zeros(16)),
		},
	}
	for _, c := range cases {
		got := bench.PerfAttr(c.order, c.typ, c.config)
		if len(got) != 64 {
			t.Errorf("%s: %d bytes, want 64", c.name, len(got))
		}
		if !bytes.Equal(got, c.want) {
			t.Errorf("%s:\n got %x\nwant %x", c.name, got, c.want)
		}
	}
	if bench.PerfTypeHWCache != 3 || bench.PerfTypeHardware != 0 || bench.PerfCountHWCacheMisses != 3 || bench.PerfCacheLLReadMiss != 0x10002 {
		t.Error("the event numbers are not those of perf_event.h")
	}
	// The order used for the system call is the one of this machine.
	if got := bench.NativeOrder(); got.Uint16([]byte{1, 0}) != binary.NativeEndian.Uint16([]byte{1, 0}) {
		t.Errorf("native order is %v", got)
	}
}

// The counter of the system either opens, and then counts upwards, or is refused with the
// reason of the system. Where these tests are usually run it is refused
// (kernel.perf_event_paranoid above 2), so the first branch is seldom exercised.
func TestTheSystemCounterOpensOrSaysWhyNot(t *testing.T) {
	var first, second uint64
	var readErr error
	event, err := bench.SystemCounter(func(read func() (uint64, error)) {
		if first, readErr = read(); readErr != nil {
			return
		}
		// Something that misses the cache: a walk over 64 MB.
		block := make([]byte, 64<<20)
		for i := 0; i < len(block); i += 4096 {
			block[i]++
		}
		second, readErr = read()
	})
	if err != nil {
		if !strings.HasPrefix(err.Error(), "perf_event_open: ") {
			t.Errorf("refusal %q does not name the system call", err)
		}
		t.Logf("the counter is unavailable here: %v", err)
		return
	}
	if readErr != nil {
		t.Fatalf("reading the counter: %v", readErr)
	}
	if event == "" {
		t.Error("the counter does not name its event")
	}
	if second < first {
		t.Errorf("the counter went from %d back to %d", first, second)
	}
	t.Logf("%s: %d misses while touching 64 MB", event, second-first)
}
