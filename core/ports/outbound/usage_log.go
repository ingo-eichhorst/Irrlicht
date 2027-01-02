package outbound

import "errors"

// UsageRow is one row of the cost log, in the form a daemon shares with a
// relay (#2385). It has the columns the Usage charts are calculated from and no
// others. A folder path, an account or text from a conversation is not among
// them.
type UsageRow struct {
	TS        int64 // unix seconds
	Project   string
	Branch    string
	Provider  string
	Model     string
	Session   string
	Cost      float64
	CO2Grams  float64
	CumIn     int64
	CumOut    int64
	CumRead   int64
	CumCreate int64
}

// UsageLogPart is a run of rows from one log, in the order they were written.
// Log is the log's name: the rows of one session in two logs are counted each
// for itself, and the name stands in for the project of a row that has none.
type UsageLogPart struct {
	Log  string
	Rows []UsageRow
}

// UsageLogReader reads the cost log from its first row on. Each row is returned
// once. Not safe for concurrent use.
type UsageLogReader interface {
	// Next returns the next rows, at most max of them. A part without rows
	// means that none are left for now: a later call returns what was written
	// since.
	//
	// ErrUsageLogRewritten means that the rows returned so far are not the log
	// any more. Every other error is a failure to read. After an error the
	// reader is of no further use.
	Next(max int) (UsageLogPart, error)
}

// UsageLogSource opens readers of the cost log.
type UsageLogSource interface {
	OpenUsageLog() UsageLogReader
}

// ErrUsageLogRewritten is UsageLogReader.Next's answer when a log was replaced,
// cut short or removed since it was read.
var ErrUsageLogRewritten = errors.New("the cost log was rewritten since it was read")
