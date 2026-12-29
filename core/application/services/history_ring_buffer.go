package services

import "sync"

var validGranularities = []int{1, 10, 60}

func validGranularity(sec int) bool {
	for _, g := range validGranularities {
		if g == sec {
			return true
		}
	}
	return false
}

// ringBuffer is a fixed-size circular buffer of state strings.
type ringBuffer struct {
	buckets [HistoryBucketCount]int8
	// unencodable holds the verbatim state string for those buckets whose
	// priority is bucketNoData BECAUSE the state has no wire code — keyed by
	// bucket index, nil until one appears (#1807). It is what lets save()
	// write back a value this build cannot render instead of erasing it.
	// Genuinely empty slots are absent from the map, not stored as "".
	unencodable map[int]string
	head        int
	size        int
	tickMod     int
	tickAcc     int
	lastState   string
}

func newRingBuffer(granularitySec int) *ringBuffer {
	rb := &ringBuffer{tickMod: granularitySec}
	for i := range rb.buckets {
		rb.buckets[i] = bucketNoData
	}
	return rb
}

// setBucket writes bucket i from a state string, keeping the verbatim value
// when the state has no wire code. Every write to buckets[] goes through here
// so buckets and unencodable cannot drift apart.
func (rb *ringBuffer) setBucket(i int, state string) {
	p := statePriority(state)
	rb.buckets[i] = p
	if p == bucketNoData && state != "" {
		if rb.unencodable == nil {
			rb.unencodable = make(map[int]string, 1)
		}
		rb.unencodable[i] = state
		return
	}
	// Guarded rather than unconditional: this is the common path (every
	// encodable tick, for every session, every second), and `delete` on a nil
	// map is a real out-of-line runtime call — ~1.0 ns/op unguarded vs
	// ~0.25 ns/op behind this len check (measured, go test -bench, go1.25
	// darwin/arm64), which is most of the per-tick cost this field added.
	if len(rb.unencodable) > 0 {
		delete(rb.unencodable, i)
	}
}

func (rb *ringBuffer) current() int {
	if rb.size == 0 {
		return -1
	}
	return (rb.head - 1 + HistoryBucketCount) % HistoryBucketCount
}

func (rb *ringBuffer) upgrade(newState string) {
	p := statePriority(newState)
	if rb.size == 0 {
		rb.setBucket(rb.head, newState)
		rb.head = (rb.head + 1) % HistoryBucketCount
		rb.size = 1
	} else {
		cur := rb.current()
		// `>=`, not `>`, and the difference is load-bearing (#1807). An
		// unencodable state carries bucketNoData, which is below every real
		// priority, so it still cannot displace activity the bucket observed.
		// What the equal case buys is bucketNoData meeting bucketNoData: the
		// bucket holds nothing, so recording the verbatim string overwrites
		// nothing, and a live `error` stops being dropped purely because of
		// which tick phase it arrived in. A tie between two REAL priorities is
		// a no-op write — each code maps to exactly one state name, so the
		// value is the one already there.
		if p >= rb.buckets[cur] {
			rb.setBucket(cur, newState)
		}
	}
	rb.lastState = newState
}

// tick advances the ring by one granularity-second when its accumulator
// reaches the threshold. Returns (rolled, priority) so callers can build
// per-granularity Tick events without re-reading the ring.
func (rb *ringBuffer) tick() (bool, uint8) {
	rb.tickAcc++
	if rb.tickAcc < rb.tickMod {
		return false, 0
	}
	rb.tickAcc = 0

	rb.setBucket(rb.head, rb.lastState)
	p := rb.buckets[rb.head]
	rb.head = (rb.head + 1) % HistoryBucketCount
	if rb.size < HistoryBucketCount {
		rb.size++
	}
	// The caller ships this straight to clients, so hand back the wire code:
	// a sealed bucket carrying an unencodable state (or a session that has not
	// reported one yet) is no-data, which both decoders render blank.
	return true, wireCode(p)
}

func (rb *ringBuffer) snapshot() []string {
	if rb.size == 0 {
		return nil
	}
	out := make([]string, rb.size)
	start := (rb.head - rb.size + HistoryBucketCount) % HistoryBucketCount
	for i := 0; i < rb.size; i++ {
		idx := (start + i) % HistoryBucketCount
		// A state this build cannot encode round-trips verbatim, so save()
		// writes back what it read rather than a coerced value (#1807). Only a
		// no-data bucket can carry one, and asking that first is deliberate
		// twice over: it gates on the priority rather than trusting the map, so
		// a future write straight to buckets[] degrades to a blank bucket
		// instead of resurrecting a dead state name into a live one — and it
		// skips the map lookup entirely for every encodable bucket.
		if rb.buckets[idx] == bucketNoData {
			if s, ok := rb.unencodable[idx]; ok {
				out[i] = s
				continue
			}
		}
		out[i] = priorityToState(rb.buckets[idx])
	}
	return out
}

// encodePriorities returns the buffer's 60 buckets oldest→newest as one wire
// code per bucket (0/1/2/3 = ready/working/waiting/error, wireCodeNoData =
// no-data). Unfilled slots in a partially-filled ring pad the front so the
// newest bucket is always at index 59.
//
// The result is already the wire payload — one byte per bucket since #1805 —
// so Encode base64s it directly and no packing step stands between the two.
// One granularity is therefore HistoryBucketCount bytes, which base64-std
// encodes to 80 chars with no padding (60 % 3 == 0).
//
// The 2-bit packing this replaced only ever paid off here: a tick sends one raw
// code per session and was never packed, and a snapshot goes out on connect and
// session-create only. So a packer plus two hand-written client decoders existed
// to save 45 bytes on a rare message, and each decoder was a place the three
// independent implementations could drift apart.
func (rb *ringBuffer) encodePriorities() [HistoryBucketCount]uint8 {
	var out [HistoryBucketCount]uint8
	for i := range out {
		out[i] = wireCodeNoData
	}
	if rb.size == 0 {
		return out
	}
	start := (rb.head - rb.size + HistoryBucketCount) % HistoryBucketCount
	dst := HistoryBucketCount - rb.size
	for i := 0; i < rb.size; i++ {
		out[dst+i] = wireCode(rb.buckets[(start+i)%HistoryBucketCount])
	}
	return out
}

// restore pre-populates the buffer from a saved snapshot (oldest→newest).
func (rb *ringBuffer) restore(states []string) {
	if len(states) == 0 {
		return
	}
	if len(states) > HistoryBucketCount {
		states = states[len(states)-HistoryBucketCount:]
	}
	for i := range rb.buckets {
		rb.buckets[i] = bucketNoData
	}
	rb.unencodable = nil
	for i, s := range states {
		rb.setBucket(i, s)
	}
	n := len(states)
	rb.head = n % HistoryBucketCount
	rb.size = n
	rb.lastState = states[n-1]
}

type sessionBuffers struct {
	mu   sync.Mutex
	bufs [3]*ringBuffer // index 0=1s, 1=10s, 2=60s
	// tickGen[i] increments by 1 each time bufs[i] rolls a bucket. Captured
	// alongside bucket state under mu so snapshots and tick events can be
	// reconciled by the client (see EncodeWithGens / tick(): if a snapshot
	// already reflects a tick, the matching tick message arrives with a gen
	// equal to the snapshot's, and the client skips it).
	tickGen [3]uint64
}

func newSessionBuffers() *sessionBuffers {
	return &sessionBuffers{
		bufs: [3]*ringBuffer{
			newRingBuffer(1),
			newRingBuffer(10),
			newRingBuffer(60),
		},
	}
}

func granularityIndex(sec int) int {
	switch sec {
	case 10:
		return 1
	case 60:
		return 2
	default:
		return 0
	}
}
