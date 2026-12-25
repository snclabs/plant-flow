package bench

// javaRandom is the linear congruential generator of java.util.Random, as far as the benchmark
// needs it. The Java version chose the hot zones, the queries, the bursts and the scenario
// patches with it; keeping the generator keeps the meaning of every seed: a seed gives the
// same workload, and so the same checksum, as it did there. (Package gen holds the same
// generator for the networks; it does not export it.)
type javaRandom struct {
	seed uint64
}

const (
	javaRandomMultiplier = 0x5DEECE66D
	javaRandomMask       = 1<<48 - 1
)

// newJavaRandom returns the generator in the state of new java.util.Random(seed).
func newJavaRandom(seed int64) *javaRandom {
	return &javaRandom{seed: (uint64(seed) ^ javaRandomMultiplier) & javaRandomMask}
}

// next31 returns the next 31 random bits (java.util.Random.next(31)).
func (r *javaRandom) next31() int32 {
	r.seed = (r.seed*javaRandomMultiplier + 0xB) & javaRandomMask
	return int32(r.seed >> 17)
}

// nextInt returns a number that is evenly spread over [0, bound); bound must be positive
// (java.util.Random.nextInt(int)).
func (r *javaRandom) nextInt(bound int) int {
	b := int32(bound)
	v := r.next31()
	m := b - 1
	if b&m == 0 {
		// A power of two: the high bits of the 31.
		return int((int64(b) * int64(v)) >> 31)
	}
	// Draw again while the value falls into the last, incomplete run of bound numbers. The
	// test relies on the sum wrapping around as a Java int does.
	for u := v; ; u = r.next31() {
		v = u % b
		if u-v+m >= 0 {
			return int(v)
		}
	}
}

// shuffle puts s into a random order, drawing from r as
// java.util.Collections.shuffle(list, random) does.
func (r *javaRandom) shuffle(s []string) {
	for i := len(s); i > 1; i-- {
		j := r.nextInt(i)
		s[i-1], s[j] = s[j], s[i-1]
	}
}
