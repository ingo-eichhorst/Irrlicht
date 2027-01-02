package relay

import (
	"fmt"
	"time"

	"irrlicht/core/ports/outbound"
)

// What a daemon says about its usage log in Hello.UsageLog. A daemon from before
// #2385 says nothing.
const (
	UsageLogShared    = "shared"
	UsageLogNotShared = "not_shared"
)

// maxUsageLogRows is the most rows one UsageLog frame carries, so that a long
// log does not hold up the live frames that share the connection.
const maxUsageLogRows = 500

// UsageLog carries a run of rows from a daemon's cost log to the relay (#2385).
// A daemon sends it only to a relay that said in its HelloAck that it takes it.
//
// Start opens the log: the relay drops every row it had from this connection.
// Complete says that the relay now has all that was written so far. Later rows
// follow in further frames.
type UsageLog struct {
	Type     string `json:"type"`
	Start    bool   `json:"start,omitempty"`
	Complete bool   `json:"complete,omitempty"`
	// Log is the name of the log the rows come from.
	Log string `json:"log,omitempty"`
	// Names lists each text of the rows once. The columns project to session
	// hold positions in it.
	Names []string     `json:"names,omitempty"`
	Rows  UsageColumns `json:"rows"`
}

// UsageColumns holds the rows column by column: entry i of every column belongs
// to row i.
type UsageColumns struct {
	TS        []int64   `json:"ts,omitempty"`
	Project   []int     `json:"project,omitempty"`
	Branch    []int     `json:"branch,omitempty"`
	Provider  []int     `json:"provider,omitempty"`
	Model     []int     `json:"model,omitempty"`
	Session   []int     `json:"session,omitempty"`
	Cost      []float64 `json:"cost,omitempty"`
	CO2Grams  []float64 `json:"co2_grams,omitempty"`
	CumIn     []int64   `json:"cum_in,omitempty"`
	CumOut    []int64   `json:"cum_out,omitempty"`
	CumRead   []int64   `json:"cum_cache_read,omitempty"`
	CumCreate []int64   `json:"cum_cache_creation,omitempty"`
}

// newUsageLog packs part into a frame.
func newUsageLog(part outbound.UsageLogPart) UsageLog {
	u := UsageLog{Type: MsgUsageLog, Log: part.Log}
	known := map[string]int{}
	position := func(name string) int {
		i, ok := known[name]
		if !ok {
			i = len(u.Names)
			known[name] = i
			u.Names = append(u.Names, name)
		}
		return i
	}
	c := &u.Rows
	for _, r := range part.Rows {
		c.TS = append(c.TS, r.TS)
		c.Project = append(c.Project, position(r.Project))
		c.Branch = append(c.Branch, position(r.Branch))
		c.Provider = append(c.Provider, position(r.Provider))
		c.Model = append(c.Model, position(r.Model))
		c.Session = append(c.Session, position(r.Session))
		c.Cost = append(c.Cost, r.Cost)
		c.CO2Grams = append(c.CO2Grams, r.CO2Grams)
		c.CumIn = append(c.CumIn, r.CumIn)
		c.CumOut = append(c.CumOut, r.CumOut)
		c.CumRead = append(c.CumRead, r.CumRead)
		c.CumCreate = append(c.CumCreate, r.CumCreate)
	}
	return u
}

// Part unpacks the frame's rows. It refuses a frame whose columns differ in
// length or that points at a name it does not list, because a row left out
// would make the sums too low without a trace.
func (u UsageLog) Part() (outbound.UsageLogPart, error) {
	part := outbound.UsageLogPart{Log: u.Log}
	c := u.Rows
	n := len(c.TS)
	for _, length := range []int{
		len(c.Project), len(c.Branch), len(c.Provider), len(c.Model), len(c.Session),
		len(c.Cost), len(c.CO2Grams), len(c.CumIn), len(c.CumOut), len(c.CumRead), len(c.CumCreate),
	} {
		if length != n {
			return part, fmt.Errorf("usage_log: columns of %d and %d rows", n, length)
		}
	}
	part.Rows = make([]outbound.UsageRow, n)
	for i := range part.Rows {
		for _, at := range []int{c.Project[i], c.Branch[i], c.Provider[i], c.Model[i], c.Session[i]} {
			if at < 0 || at >= len(u.Names) {
				return part, fmt.Errorf("usage_log: name %d of %d", at, len(u.Names))
			}
		}
		for _, v := range []float64{c.Cost[i], c.CO2Grams[i]} {
			if v < -maxUsageValue || v > maxUsageValue {
				return part, fmt.Errorf("usage_log: a value of %g", v)
			}
		}
		part.Rows[i] = outbound.UsageRow{
			TS:        c.TS[i],
			Project:   u.Names[c.Project[i]],
			Branch:    u.Names[c.Branch[i]],
			Provider:  u.Names[c.Provider[i]],
			Model:     u.Names[c.Model[i]],
			Session:   u.Names[c.Session[i]],
			Cost:      c.Cost[i],
			CO2Grams:  c.CO2Grams[i],
			CumIn:     c.CumIn[i],
			CumOut:    c.CumOut[i],
			CumRead:   c.CumRead[i],
			CumCreate: c.CumCreate[i],
		}
	}
	return part, nil
}

// maxUsageValue bounds a row's cost and CO2, so that no sum of them overflows.
const maxUsageValue = 1e15

// usageLogSender turns the cost log into the frames of one connection. Not safe
// for concurrent use.
type usageLogSender struct {
	source   outbound.UsageLogSource
	reader   outbound.UsageLogReader // nil: the next frame opens the log
	complete bool                    // the relay was told that it has the log
	failed   int                     // how often reading failed since it last had it
}

// pause is how long to wait after a failed read. It doubles with each failure, up
// to 64 times every: each try sends the log from its first row on.
func (s *usageLogSender) pause(every time.Duration) time.Duration {
	return every << min(max(s.failed-1, 0), 6)
}

// next returns the next frame, or nil when there is nothing to send for now.
//
// After a failed read the sender starts over, so its next frame opens the log
// again. The frame returned with the error says the same to the relay at once:
// the relay must not go on to count a log that the daemon cannot read on.
func (s *usageLogSender) next() (*UsageLog, error) {
	start := s.reader == nil
	if start {
		s.reader = s.source.OpenUsageLog()
		s.complete = false
	}
	part, err := s.reader.Next(maxUsageLogRows)
	if err != nil {
		s.reader = nil
		s.failed++
		return &UsageLog{Type: MsgUsageLog, Start: true}, err
	}
	u := newUsageLog(part)
	u.Start = start
	if len(part.Rows) == 0 {
		if s.complete {
			return nil, nil
		}
		u.Complete = true
		s.complete = true
		s.failed = 0
	}
	return &u, nil
}
