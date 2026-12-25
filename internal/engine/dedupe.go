package engine

import "container/heap"

// idBuckets holds the remembered event ids by the minute of their event time, so that the
// oldest can be forgotten first (the TreeMap of the Java version).
type idBuckets struct {
	ids map[int64][]string
	// keys holds the keys of ids as a min-heap.
	keys int64Heap
}

// add notes id in a bucket.
func (b *idBuckets) add(bucket int64, id string) {
	if b.ids == nil {
		b.ids = map[int64][]string{}
	}
	list, ok := b.ids[bucket]
	if !ok {
		heap.Push(&b.keys, bucket)
	}
	b.ids[bucket] = append(list, id)
}

// len returns the number of buckets.
func (b *idBuckets) len() int {
	return len(b.keys)
}

// first returns the oldest bucket; there must be one.
func (b *idBuckets) first() int64 {
	return b.keys[0]
}

// pollFirst removes the oldest bucket and returns its ids; there must be one.
func (b *idBuckets) pollFirst() []string {
	bucket := heap.Pop(&b.keys).(int64)
	list := b.ids[bucket]
	delete(b.ids, bucket)
	return list
}

// clear forgets everything.
func (b *idBuckets) clear() {
	b.ids = nil
	b.keys = nil
}

// int64Heap is a min-heap of numbers for container/heap.
type int64Heap []int64

func (h int64Heap) Len() int           { return len(h) }
func (h int64Heap) Less(i, j int) bool { return h[i] < h[j] }
func (h int64Heap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }

// Push appends x, as container/heap asks.
func (h *int64Heap) Push(x any) { *h = append(*h, x.(int64)) }

// Pop removes the last element, as container/heap asks.
func (h *int64Heap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	*h = old[:n-1]
	return x
}

// floorDiv is Java's Math.floorDiv: the quotient rounded towards negative infinity.
func floorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}
