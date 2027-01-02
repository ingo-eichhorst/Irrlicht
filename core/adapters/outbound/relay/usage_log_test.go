package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

func randomUsageRows(rng *rand.Rand, n int) []outbound.UsageRow {
	name := func() string {
		return []string{"", "a", "b/c", "ü \"quoted\"", "x\u2028y", strings.Repeat("n", 300)}[rng.Intn(6)]
	}
	count := func() int64 { return rng.Int63() >> uint(rng.Intn(63)) }
	rows := make([]outbound.UsageRow, n)
	for i := range rows {
		rows[i] = outbound.UsageRow{
			TS: count(), Project: name(), Branch: name(), Provider: name(), Model: name(), Session: name(),
			Cost: rng.NormFloat64() * math.Pow(10, float64(rng.Intn(30)-15)), CO2Grams: rng.Float64(),
			CumIn: count(), CumOut: count(), CumRead: count(), CumCreate: count(),
		}
	}
	return rows
}

// TestUsageLogCarriesRowsUnchanged sends random rows through a frame and JSON.
func TestUsageLogCarriesRowsUnchanged(t *testing.T) {
	for seed := int64(0); seed < 200; seed++ {
		rng := rand.New(rand.NewSource(seed))
		part := outbound.UsageLogPart{Log: "log", Rows: randomUsageRows(rng, rng.Intn(40))}
		data, err := json.Marshal(newUsageLog(part))
		if err != nil {
			t.Fatalf("seed %d: marshal: %v", seed, err)
		}
		var frame UsageLog
		mustUnmarshal(t, data, &frame)
		got, err := frame.Part()
		if err != nil {
			t.Fatalf("seed %d: unpack: %v", seed, err)
		}
		if got.Log != part.Log || len(got.Rows) != len(part.Rows) {
			t.Fatalf("seed %d: log %q with %d rows, want %q with %d", seed, got.Log, len(got.Rows), part.Log, len(part.Rows))
		}
		for i := range part.Rows {
			if got.Rows[i] != part.Rows[i] {
				t.Fatalf("seed %d: row %d is %+v, want %+v", seed, i, got.Rows[i], part.Rows[i])
			}
		}
	}
}

// TestUsageColumnsHoldEveryField: a field that is added to a row and not to the
// frame would be lost on the way without an error.
func TestUsageColumnsHoldEveryField(t *testing.T) {
	row, columns := reflect.TypeOf(outbound.UsageRow{}), reflect.TypeOf(UsageColumns{})
	for i := 0; i < row.NumField(); i++ {
		if _, ok := columns.FieldByName(row.Field(i).Name); !ok {
			t.Errorf("UsageColumns has no column for UsageRow.%s", row.Field(i).Name)
		}
	}
	if row.NumField() != columns.NumField() {
		t.Errorf("UsageRow has %d fields, UsageColumns %d", row.NumField(), columns.NumField())
	}
}

// fakeUsageLog is a cost log in memory. fail is returned once by the next read.
type fakeUsageLog struct {
	mu     sync.Mutex
	rows   []outbound.UsageRow
	fail   error
	opened int
	onRead func() // called by each read
}

func (l *fakeUsageLog) add(n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := 0; i < n; i++ {
		l.rows = append(l.rows, outbound.UsageRow{TS: int64(len(l.rows)), Session: "s"})
	}
}

// timesOpened is how often a connection began to read the log.
func (l *fakeUsageLog) timesOpened() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.opened
}

func (l *fakeUsageLog) OpenUsageLog() outbound.UsageLogReader {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.opened++
	return &fakeUsageReader{log: l}
}

type fakeUsageReader struct {
	log *fakeUsageLog
	at  int
}

func (r *fakeUsageReader) Next(max int) (outbound.UsageLogPart, error) {
	r.log.mu.Lock()
	defer r.log.mu.Unlock()
	if r.log.onRead != nil {
		r.log.onRead()
	}
	if err := r.log.fail; err != nil {
		r.log.fail = nil
		return outbound.UsageLogPart{}, err
	}
	rows := r.log.rows[r.at:]
	if len(rows) > max {
		rows = rows[:max]
	}
	r.at += len(rows)
	return outbound.UsageLogPart{Log: "log", Rows: rows}, nil
}

// received is what a relay got from one connection, in order.
type received struct {
	types []string
	rows  []outbound.UsageRow
	parts []UsageLog
}

// read takes frames until done is satisfied.
func (got *received) read(t *testing.T, tr *testRelay, what string, done func(*received) bool) {
	t.Helper()
	const limit = 10 * time.Second
	deadline := time.After(limit)
	for !done(got) {
		select {
		case data := <-tr.frames:
			kind := FrameType(data)
			got.types = append(got.types, kind)
			if kind != MsgUsageLog {
				continue
			}
			var u UsageLog
			mustUnmarshal(t, data, &u)
			part, err := u.Part()
			if err != nil {
				t.Fatalf("unpack %s: %v", data, err)
			}
			if u.Start {
				got.rows = nil
			}
			got.rows = append(got.rows, part.Rows...)
			got.parts = append(got.parts, u)
		case <-deadline:
			t.Fatalf("after %s the relay still waits for %s; frames so far: %v", limit, what, got.types)
		}
	}
}

func (got *received) complete() bool {
	return len(got.parts) > 0 && got.parts[len(got.parts)-1].Complete
}

func (got *received) inOrder(t *testing.T, n int) {
	t.Helper()
	if len(got.rows) != n {
		t.Fatalf("the relay has %d rows, want %d", len(got.rows), n)
	}
	for i, r := range got.rows {
		if r.TS != int64(i) {
			t.Fatalf("row %d is row %d of the log: one was lost, sent twice or out of order", i, r.TS)
		}
	}
}

func startUsageForwarder(t *testing.T, tr *testRelay, bc outbound.PushBroadcaster, log outbound.UsageLogSource, every time.Duration) {
	t.Helper()
	f := NewForwarder(tr.url, Identity{DaemonID: "d1"}, ForwarderDeps{Push: bc, UsageLog: log, UsageLogEvery: every})
	go f.Run(t.Context())
}

func TestForwarderSendsUsageLog(t *testing.T) {
	tr := newUsageTestRelay(t)
	log := &fakeUsageLog{}
	log.add(2*maxUsageLogRows + 7)
	startUsageForwarder(t, tr, newFakeBroadcaster(), log, 5*time.Millisecond)

	got := &received{}
	got.read(t, tr, "the whole log", (*received).complete)
	got.inOrder(t, 2*maxUsageLogRows+7)
	if got.types[0] != MsgHello || got.types[1] != MsgDaemonSnapshot {
		t.Errorf("the connection begins with %v, want hello and daemon_snapshot", got.types[:2])
	}
	for i, p := range got.parts {
		if p.Start != (i == 0) {
			t.Errorf("part %d: start=%v", i, p.Start)
		}
		if n := len(p.Rows.TS); n > maxUsageLogRows {
			t.Errorf("part %d has %d rows, want at most %d", i, n, maxUsageLogRows)
		}
	}

	before := len(got.parts)
	log.add(3)
	got.read(t, tr, "the later rows", func(g *received) bool { return len(g.rows) >= 2*maxUsageLogRows+10 })
	got.inOrder(t, 2*maxUsageLogRows+10)
	if len(got.parts) != before+1 || got.parts[before].Start {
		t.Errorf("the later rows came as %+v, want one part that does not open the log again", got.parts[before:])
	}
}

// TestForwarderSendsLiveFramesBetweenParts: the broadcaster drops an event when
// a subscriber's queue is full, so a long log must let live events through.
func TestForwarderSendsLiveFramesBetweenParts(t *testing.T) {
	tr := newUsageTestRelay(t)
	bc := newFakeBroadcaster()
	log := &fakeUsageLog{}
	log.add(400 * maxUsageLogRows)
	startUsageForwarder(t, tr, bc, log, time.Hour)

	got := &received{}
	got.read(t, tr, "the first part", func(g *received) bool { return len(g.parts) > 0 })
	bc.Broadcast(outbound.PushMessage{Type: outbound.PushTypeUpdated, Session: &session.SessionState{SessionID: "live"}})
	got.read(t, tr, "the live event", func(g *received) bool { return g.types[len(g.types)-1] == MsgPush })
	if got.complete() {
		t.Error("the live event came only after the whole log")
	}
	got.read(t, tr, "the whole log", (*received).complete)
	got.inOrder(t, 400*maxUsageLogRows)
}

// TestForwarderReopensUsageLogAfterError: the relay must not go on to show a log
// that the daemon cannot read on, and gets all of it again once it can.
func TestForwarderReopensUsageLogAfterError(t *testing.T) {
	for _, readErr := range []error{errors.New("disk")} {
		t.Run(readErr.Error(), func(t *testing.T) {
			tr := newUsageTestRelay(t)
			log := &fakeUsageLog{}
			log.add(5)
			startUsageForwarder(t, tr, newFakeBroadcaster(), log, 5*time.Millisecond)
			got := &received{}
			got.read(t, tr, "the log", (*received).complete)

			log.mu.Lock()
			log.fail = readErr
			log.mu.Unlock()
			got.read(t, tr, "the withdrawal", func(g *received) bool { return !g.complete() })
			if last := got.parts[len(got.parts)-1]; !last.Start || len(got.rows) != 0 {
				t.Errorf("after the error the relay got %+v and keeps %d rows, want an opened log without rows", last, len(got.rows))
			}
			got.read(t, tr, "the log again", (*received).complete)
			got.inOrder(t, 5)
		})
	}
}

// TestUsageLogSenderWaitsLonger: each try sends the log from its first row on, so
// a file that stays unreadable must not make that happen every minute.
func TestUsageLogSenderWaitsLonger(t *testing.T) {
	log := &fakeUsageLog{}
	s := &usageLogSender{source: log}
	fail := func() {
		log.fail = errors.New("disk")
		if _, err := s.next(); err == nil {
			t.Fatal("the read did not fail")
		}
	}
	for i, want := range []time.Duration{1, 2, 4, 8, 16, 32, 64, 64} {
		fail()
		if got := s.pause(time.Minute); got != want*time.Minute {
			t.Errorf("after failure %d: pause %s, want %s", i+1, got, want*time.Minute)
		}
	}
	if u, err := s.next(); err != nil || !u.Complete {
		t.Fatalf("the log again: %+v, %v", u, err)
	}
	fail()
	if got := s.pause(time.Minute); got != time.Minute {
		t.Errorf("after the relay had the log: pause %s, want a minute again", got)
	}
}

// TestForwarderSendsNothingAfterItWasStopped: somebody who turns the switch off
// during the first transfer has stopped it. Each round stops it at a part, where
// the next one is due at once.
func TestForwarderSendsNothingAfterItWasStopped(t *testing.T) {
	tr := newUsageTestRelay(t)
	go func() { // the relay stops reading when nobody takes what it got
		for {
			select {
			case <-tr.frames:
			case <-tr.conns:
			case <-t.Context().Done():
				return
			}
		}
	}()
	late := 0
	for range 20 {
		log := &fakeUsageLog{}
		log.add(50 * maxUsageLogRows)
		ctx, stop := context.WithCancel(t.Context())
		reads := 0
		log.onRead = func() {
			if reads++; reads == 3 {
				stop()
			}
		}
		f := NewForwarder(tr.url, Identity{DaemonID: "d1"}, ForwarderDeps{Push: newFakeBroadcaster(), UsageLog: log})
		f.Run(ctx)
		late += reads - 3
	}
	if late != 0 {
		t.Errorf("%d parts were read after the forwarder was stopped, want none", late)
	}
}

// TestForwarderSendsNoUsageLog: a relay that does not say that it takes the log
// gets none, and no relay gets one that is not shared. Live events still arrive.
func TestForwarderSendsNoUsageLog(t *testing.T) {
	log := &fakeUsageLog{}
	log.add(5)
	for name, tc := range map[string]struct {
		relay     func(*testing.T) *testRelay
		log       outbound.UsageLogSource
		announces string
	}{
		"an older relay": {newTestRelay, log, UsageLogShared},
		"not shared":     {newUsageTestRelay, nil, UsageLogNotShared},
	} {
		t.Run(name, func(t *testing.T) {
			tr := tc.relay(t)
			bc := newFakeBroadcaster()
			startUsageForwarder(t, tr, bc, tc.log, time.Millisecond)
			var hello Hello
			mustUnmarshal(t, tr.next(t), &hello)
			if hello.UsageLog != tc.announces {
				t.Errorf("hello says %q, want %q", hello.UsageLog, tc.announces)
			}
			got := &received{}
			for i := 0; i < 20; i++ {
				// Each round gives the sender several ticks of its interval.
				time.Sleep(2 * time.Millisecond)
				bc.Broadcast(outbound.PushMessage{Type: outbound.PushTypeUpdated, Session: &session.SessionState{SessionID: fmt.Sprint(i)}})
			}
			got.read(t, tr, "the live events", func(g *received) bool { return len(g.types) == 21 })
			if len(got.parts) != 0 || got.types[0] != MsgDaemonSnapshot {
				t.Errorf("the relay got %v, want daemon_snapshot and live events only", got.types)
			}
		})
	}
	if n := log.timesOpened(); n != 0 {
		t.Errorf("the log was opened %d times although nobody takes it", n)
	}
}
