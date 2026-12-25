package layout

// Hooks for the tests of the unexported helpers that keep the port equal to the Java version.

// LessUTF16 is lessUTF16.
var LessUTF16 = lessUTF16

// CompareDouble is compareDouble.
var CompareDouble = compareDouble

// JavaRandomInts returns one draw below each bound from the generator seeded with seed.
func JavaRandomInts(seed int64, bounds []int32) []int32 {
	r := newJavaRandom(seed)
	out := make([]int32, len(bounds))
	for i, bound := range bounds {
		out[i] = r.nextInt(bound)
	}
	return out
}
