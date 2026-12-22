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
// reader, which is how a misspelled "explained" would read as no answer. It
// walks the object's keys itself rather than decoding into a struct, because
// encoding/json matches struct fields case-insensitively and keeps the last
// of two duplicate keys: {"REASON": ...} and a repeated "reason" would both
// pass DisallowUnknownFields.
func ParseHold(raw json.RawMessage) (*Hold, []string) {
	if len(raw) == 0 {
		return nil, nil
	}
	body := bytes.TrimSpace(raw)
	if len(body) == 0 || body[0] != '{' {
		return nil, []string{fmt.Sprintf("hold must be an object {reason, explained, pr}, got %s", body)}
	}
	var (
		reason    *string
		explained *bool
		pr        *int
	)
	if err := walkHoldKeys(body, func(key string, value json.RawMessage) error {
		switch key {
		case "reason":
			return json.Unmarshal(value, &reason)
		case "explained":
			return json.Unmarshal(value, &explained)
		case "pr":
			return json.Unmarshal(value, &pr)
		}
		return fmt.Errorf("unknown field %q", key)
	}); err != nil {
		return nil, []string{fmt.Sprintf("hold is not a well-formed hold record: %v", err)}
	}
	var violations []string
	if reason == nil || strings.TrimSpace(*reason) == "" {
		violations = append(violations, "hold.reason is missing or blank: a hold names why the cell is held")
	}
	if explained == nil {
		violations = append(violations, "hold.explained is missing: say true or false, an absent value reads as neither")
	}
	if pr != nil && *pr <= 0 {
		violations = append(violations, fmt.Sprintf("hold.pr must be a positive PR number, got %d", *pr))
	}
	if len(violations) > 0 {
		return nil, violations
	}
	h := &Hold{Reason: *reason, Explained: *explained}
	if pr != nil {
		h.PR = *pr
	}
	return h, nil
}

// holdKey is the top-level key of a cell's metadata.json that carries its hold.
const holdKey = "hold"

// ParseCellHold finds the hold in a cell's whole metadata.json and checks it
// with ParseHold. It is what `of validate`, `of cell write` and `of ledger`
// read a hold with.
//
// The top-level key matches exactly and once, like the keys inside a hold. A
// decode into ShardAgent would match "Hold" or "HOLD" as the hold, while jq
// and Python see no hold under another case, so the readers of one committed
// file would disagree on whether a cell is held and whether it is explained
// (the #2251 delta review's finding 1, reproduced in
// TestValidateTopLevelHoldKey). A repeated "hold" does not split them: Go, jq
// and Python all keep the last of two. On {"hold":{"reason":"A"},
// "hold":{"reason":"B"}}, `jq -c .hold` (jq-1.7.1-apple) and python3 3.9.6's
// json.load(...)["hold"] both give reason B, as does encoding/json. It is
// refused because one of the two holds would be dropped in silence.
func ParseCellHold(metadata []byte) (*Hold, []string) {
	raw, violations := cellHoldValue(metadata)
	if len(violations) > 0 {
		return nil, violations
	}
	return ParseHold(raw)
}

// cellHoldValue returns the raw value of a metadata.json's "hold" key, and a
// violation for each top-level key that is "hold" in another case or repeats
// it. No other top-level key is checked here.
func cellHoldValue(metadata []byte) (json.RawMessage, []string) {
	dec := json.NewDecoder(bytes.NewReader(metadata))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, []string{"metadata.json is not a JSON object, so its hold cannot be read"}
	}
	var (
		raw        json.RawMessage
		violations []string
	)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, []string{fmt.Sprintf("metadata.json does not parse, so its hold cannot be read: %v", err)}
		}
		key, _ := tok.(string) // inside an object the decoder yields only string keys
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, []string{fmt.Sprintf("metadata.json does not parse, so its hold cannot be read: %v", err)}
		}
		switch {
		case key == holdKey && raw != nil:
			violations = append(violations, fmt.Sprintf("duplicate top-level key %q: a cell carries one hold", holdKey))
		case key == holdKey:
			raw = value
		// strings.EqualFold is the rule encoding/json matches a field with:
		// its foldName says it is identical to bytes.EqualFold (fold.go).
		case strings.EqualFold(key, holdKey):
			violations = append(violations, fmt.Sprintf("top-level key %q is not %q: the key matches exactly, and jq and Python do not read it as the hold", key, holdKey))
		}
	}
	return raw, violations
}

// walkHoldKeys hands each key of one JSON object, with its raw value, to
// visit, matching keys exactly and refusing a key that appears twice.
func walkHoldKeys(body []byte, visit func(key string, value json.RawMessage) error) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	if _, err := dec.Token(); err != nil { // the opening '{', checked by the caller
		return err
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, _ := tok.(string) // inside an object the decoder yields only string keys
		if seen[key] {
			return fmt.Errorf("duplicate field %q", key)
		}
		seen[key] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return err
		}
		if err := visit(key, value); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	return nil
}
