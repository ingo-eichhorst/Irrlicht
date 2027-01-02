package outbound

// MaxSeriesBuckets caps how many buckets a series has, so that a wide custom
// window or a tiny bucket cannot make an answer of any size.
const MaxSeriesBuckets = 10000

// Buckets lays out q's window: the start of every bucket, and their width. The
// width is q.BucketSeconds, or more where the window would otherwise take more
// than MaxSeriesBuckets. An empty window has no buckets.
func (q SeriesQuery) Buckets() (bucketSeconds int64, starts []int64) {
	if q.BucketSeconds <= 0 || q.End <= q.Start {
		return q.BucketSeconds, []int64{}
	}
	span, bucketSeconds := q.End-q.Start, q.BucketSeconds
	if span/bucketSeconds+1 > MaxSeriesBuckets {
		bucketSeconds = ceilDiv(span, MaxSeriesBuckets)
	}
	starts = make([]int64, ceilDiv(span, bucketSeconds))
	for i := range starts {
		starts[i] = q.Start + int64(i)*bucketSeconds
	}
	return bucketSeconds, starts
}

// ceilDiv is a/b rounded up, for positive a and b. Adding b-1 to a first would
// overflow for the longest spans and buckets a request can name.
func ceilDiv(a, b int64) int64 {
	n := a / b
	if a%b != 0 {
		n++
	}
	return n
}
