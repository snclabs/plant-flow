package gen

// javaRandom is the linear congruential generator of java.util.Random, as far as the generator
// needs it. The Java version shuffled the assets and drew the demand values with it; keeping
// the generator keeps the meaning of every seed: a seed gives the same network and the same
// demand as it did there.
type javaRandom struct {
	seed uint64
}

const (
	javaRandomMultiplier = 0x5DEECE66D
	javaRandomMask       = 1<<48 - 1
)

// newJavaRandom returns the generator in the state of new java.util.Random(seed).
func newJavaRandom(seed int64) javaRandom {
	return javaRandom{seed: (uint64(seed) ^ javaRandomMultiplier) & javaRandomMask}
}

// next31 returns the next 31 random bits (java.util.Random.next(31)).
func (r *javaRandom) next31() int32 {
	r.seed = (r.seed*javaRandomMultiplier + 0xB) & javaRandomMask
	return int32(r.seed >> 17)
}

// nextInt returns a number that is evenly spread over [0, bound); bound must be positive
// (java.util.Random.nextInt(int)).
func (r *javaRandom) nextInt(bound int32) int32 {
	v := r.next31()
	m := bound - 1
	if bound&m == 0 {
		// A power of two: the high bits of the 31.
		return int32((int64(bound) * int64(v)) >> 31)
	}
	// Draw again while the value falls into the last, incomplete run of bound numbers. The
	// test relies on the sum wrapping around as a Java int does.
	for u := v; ; u = r.next31() {
		v = u % bound
		if u-v+m >= 0 {
			return v
		}
	}
}

// shuffle puts s into a random order that depends on the seed only. It is
// java.util.Collections.shuffle(list, new Random(seed)): the same seed gives the same order as
// it did in the Java version.
func shuffle[T any](s []T, seed int64) {
	rnd := newJavaRandom(seed)
	for i := len(s); i > 1; i-- {
		j := rnd.nextInt(int32(i))
		s[i-1], s[j] = s[j], s[i-1]
	}
}
