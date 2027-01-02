package codexresets

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"

	"irrlicht/core/domain/session"
)

var (
	// errNoCount: the answer does not say how many resets are open. That is the
	// answer of a codex too old to know resets, and of an account without the field.
	errNoCount = errors.New("codexresets: the answer does not say how many resets are open")
	// errOtherAccount: the answer is about another account than the one asked for, or
	// does not say which one.
	errOtherAccount = errors.New("codexresets: the answer is not about the account that was asked for")
	// errUnreadable: what is kept of an answer is not of this package's shape.
	errUnreadable = errors.New("codexresets: the kept answer cannot be read")
)

// answerJSON is what this package reads of the result of account/rateLimits/read.
// Decoding into it drops the percentages, the plan and everything else.
type answerJSON struct {
	// AccountID is compared and then dropped (answerJSON.kept).
	AccountID string      `json:"accountId"`
	Resets    *resetsJSON `json:"rateLimitResetCredits"`
}

// resetsJSON has the list undecoded, so that an entry Irrlicht does not understand
// cannot spoil the count.
type resetsJSON struct {
	AvailableCount *int64          `json:"availableCount"`
	Credits        json.RawMessage `json:"credits"`
}

// resetJSON is the STRICT allowlist for one reset. Its id and description are not in
// it: a description can name the person who gave the reset.
type resetJSON struct {
	Status    string  `json:"status"`
	Title     *string `json:"title"`
	ExpiresAt *int64  `json:"expiresAt"`
}

// keptJSON is all that is kept of an answer, and the redaction boundary.
type keptJSON struct {
	Resets keptResetsJSON `json:"rateLimitResetCredits"`
}

// keptResetsJSON has null for the list when only the count is known, as codex has.
type keptResetsJSON struct {
	AvailableCount int64       `json:"availableCount"`
	Credits        []resetJSON `json:"credits"`
}

// statusAvailable is the status of a reset that is open. The others that codex
// 0.180.0 has are redeeming, redeemed and unknown.
const statusAvailable = "available"

// maxTitle is how many characters of a title are kept.
const maxTitle = 80

// kept is what stays of a, the answer for account.
func (a answerJSON) kept(account string) (keptResetsJSON, error) {
	if account == "" || a.AccountID != account {
		return keptResetsJSON{}, errOtherAccount
	}
	if a.Resets == nil || a.Resets.AvailableCount == nil || *a.Resets.AvailableCount < 0 {
		return keptResetsJSON{}, errNoCount
	}
	return keptResetsJSON{AvailableCount: *a.Resets.AvailableCount, Credits: readable(a.Resets.Credits)}, nil
}

// readable are the entries of raw that have the expected types, with their titles
// cleaned. It is nil when raw is no list.
func readable(raw json.RawMessage) []resetJSON {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil || entries == nil {
		return nil
	}
	list := make([]resetJSON, 0, len(entries))
	for _, entry := range entries {
		var r resetJSON
		if json.Unmarshal(entry, &r) != nil {
			continue
		}
		if r.Title != nil {
			title := cleanTitle(*r.Title)
			r.Title = &title
		}
		list = append(list, r)
	}
	return list
}

// cleanTitle is title on one line, with one space between its words: without control
// characters, and without the invisible ones that turn the direction of the text
// around it.
func cleanTitle(title string) string {
	title = strings.Join(strings.Fields(title), " ") // also at U+2028, a line separator
	title = strings.Map(func(c rune) rune {
		if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) {
			return -1
		}
		return c
	}, title)
	if runes := []rune(title); len(runes) > maxTitle {
		title = string(runes[:maxTitle])
	}
	return strings.TrimSpace(title)
}

// Build is what body, an answer that Fetch returned at fetchedAt, says about the
// open resets.
//
// Only a reset whose status is "available" is listed. One with another status, or
// with a date nobody can have meant, is still in the count, and the clients say that
// it has no details. A list that is longer than the count contradicts it, and then
// the count stands alone.
func Build(body []byte, fetchedAt time.Time) (session.LimitResets, error) {
	var k keptJSON
	if json.Unmarshal(body, &k) != nil {
		return session.LimitResets{}, errUnreadable
	}
	resets := session.LimitResets{Available: k.Resets.AvailableCount, SampledAt: fetchedAt.Unix()}
	for _, r := range k.Resets.Credits {
		if r.Status != statusAvailable || !r.plausibleDate(fetchedAt) {
			continue
		}
		listed := session.LimitReset{}
		if r.Title != nil {
			listed.Title = *r.Title
		}
		if r.ExpiresAt != nil {
			listed.ExpiresAt = *r.ExpiresAt
		}
		resets.List = append(resets.List, listed)
	}
	if int64(len(resets.List)) > resets.Available {
		resets.List = nil
	}
	resets.SortByExpiry()
	return resets, nil
}

// maxYearsAhead is far more than any offer lasts. A date beyond it is one in
// milliseconds, or a mistake.
const maxYearsAhead = 10

// plausibleDate reports whether r's expiry date can be one. No date at all means that
// the reset does not expire.
func (r resetJSON) plausibleDate(now time.Time) bool {
	return r.ExpiresAt == nil || (*r.ExpiresAt > 0 && *r.ExpiresAt < now.AddDate(maxYearsAhead, 0, 0).Unix())
}
