package shard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Hold is a cell's structured hold record (#2227), the top-level "hold" key
// of its metadata.json. It makes two things data that used to live only in
// PR prose (#2201's "Not explained"): that a cell is held back, and whether
// its behaviour is explained.
//
//	reason     why the cell is held; `of ledger` groups held cells by it
//	explained  whether the cell's behaviour is understood; required, so an
//	           omitted value cannot silently read as either answer
//	pr         the PR that holds it, when there is one
//
// The record is committed, so it carries no paths: a run bundle holds the
// evidence, and the bundle stays outside replaydata/.
type Hold struct {
	Reason    string `json:"reason"`
	Explained bool   `json:"explained"`
	PR        int    `json:"pr,omitempty"`
}

// ParseHold decodes a cell's raw "hold" value strictly and returns every way
// it breaks the schema. An empty raw value means the cell has no hold, which
// is not a violation. It is the one check `of cell write` runs before writing
// a hold and `of validate` runs over every committed one, so the writer and
// the gate cannot disagree about what a hold is.
//
// The decode is strict because the writer round-trips the raw bytes: a key
// this type does not know would otherwise reach disk and be ignored by every
// reader, which is how a misspelled "explained" would read as no answer.
func ParseHold(raw json.RawMessage) (*Hold, []string) {
	if len(raw) == 0 {
		return nil, nil
	}
	body := bytes.TrimSpace(raw)
	if len(body) == 0 || body[0] != '{' {
		return nil, []string{fmt.Sprintf("hold must be an object {reason, explained, pr}, got %s", body)}
	}
	var wire struct {
		Reason    *string `json:"reason"`
		Explained *bool   `json:"explained"`
		PR        *int    `json:"pr"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wire); err != nil {
		return nil, []string{fmt.Sprintf("hold is not a well-formed hold record: %v", err)}
	}
	var violations []string
	if wire.Reason == nil || strings.TrimSpace(*wire.Reason) == "" {
		violations = append(violations, "hold.reason is missing or blank: a hold names why the cell is held")
	}
	if wire.Explained == nil {
		violations = append(violations, "hold.explained is missing: say true or false, an absent value reads as neither")
	}
	if wire.PR != nil && *wire.PR <= 0 {
		violations = append(violations, fmt.Sprintf("hold.pr must be a positive PR number, got %d", *wire.PR))
	}
	if len(violations) > 0 {
		return nil, violations
	}
	h := &Hold{Reason: *wire.Reason, Explained: *wire.Explained}
	if wire.PR != nil {
		h.PR = *wire.PR
	}
	return h, nil
}
