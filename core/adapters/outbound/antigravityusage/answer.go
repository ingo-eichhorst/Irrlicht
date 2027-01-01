package antigravityusage

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"irrlicht/core/domain/session"
)

// Snapshot stamps. The answer names no account, so what links a reading to a
// session is the user's word, given with the permission: agy is logged in to one
// account, and every agy session uses it.
const (
	AttributionEvidence = "user-asserted"
	ObservationSource   = "agent_cli"
)

var (
	// ErrUnreadable: the output is not the JSON object of the typed shape.
	ErrUnreadable = errors.New("antigravityusage: the answer does not have the expected shape")
	// ErrNoSuccess: the object is not the successful answer of `agy usage`.
	ErrNoSuccess = errors.New("antigravityusage: agy did not report a successful usage answer")
	// ErrNoWindow: the answer has no window Irrlicht can show for the pool.
	ErrNoWindow = errors.New("antigravityusage: no quota window to show for this model")
)

// answerJSON is the STRICT allowlist this package reads from an answer, and the
// redaction boundary: decoding into it drops every field not named here.
type answerJSON struct {
	Status  string      `json:"status"`
	Command commandJSON `json:"command"`
}

type commandJSON struct {
	Name string   `json:"name"`
	Data dataJSON `json:"data"`
}

type dataJSON struct {
	Groups []groupJSON `json:"groups"`
}

type groupJSON struct {
	Buckets []bucketJSON `json:"buckets"`
}

// bucketJSON has a pointer to keep an absent fraction apart from 0, which is a
// limit used up.
type bucketJSON struct {
	ID                string   `json:"id"`
	RemainingFraction *float64 `json:"remaining_fraction,omitempty"`
	ResetTime         string   `json:"reset_time,omitempty"`
}

// Pool is one of the separate allowances of a plan, by the models that share it. Its
// text is shown to the user.
type Pool string

const (
	PoolNone       Pool = ""
	PoolGemini     Pool = "Gemini"
	PoolThirdParty Pool = "Claude and GPT"
)

// PoolOf is the pool a model draws on, by the prefix of its canonical id, as the
// conversation store has it (gemini-3.5-flash-lite). Any other name is in none,
// also the display name ("Gemini 3.5 Flash") that a session has before its first
// answer and in the turn after a switch with /model. That Claude and GPT models share one pool is in agy's documentation
// (https://antigravity.google/docs/cli/commands/usage, read on 2027-01-01): a model
// group has one weekly and one five-hour limit, and "Claude and GPT models" is one
// group.
func PoolOf(model string) Pool {
	switch {
	case strings.HasPrefix(model, "gemini-"):
		return PoolGemini
	case strings.HasPrefix(model, "claude-"), strings.HasPrefix(model, "gpt-"):
		return PoolThirdParty
	}
	return PoolNone
}

const (
	fiveHours = 5 * 60
	oneWeek   = 7 * 24 * 60
)

// buckets is the closed table of the bucket ids: whose allowance each one is, and
// how many minutes its window has. gemini-weekly was in the answer measured with
// agy 1.6.7. The other three ids are copied from codeburn's recorded answer
// (THIRD_PARTY_NOTICES.md), which came from Antigravity's local server and not
// from `agy usage`.
var buckets = map[string]struct {
	pool    Pool
	minutes int
}{
	"gemini-5h":     {PoolGemini, fiveHours},
	"gemini-weekly": {PoolGemini, oneWeek},
	"3p-5h":         {PoolThirdParty, fiveHours},
	"3p-weekly":     {PoolThirdParty, oneWeek},
}

// Redact returns raw with only the fields of answerJSON, or refuses an output that
// is not a successful answer of `agy usage`.
func Redact(raw []byte) ([]byte, error) {
	a, err := read(raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(a)
}

func read(raw []byte) (answerJSON, error) {
	var a answerJSON
	if err := json.Unmarshal(raw, &a); err != nil {
		return answerJSON{}, ErrUnreadable
	}
	if a.Status != "SUCCESS" || a.Command.Name != "usage" {
		return answerJSON{}, ErrNoSuccess
	}
	return a, nil
}

// BuildSnapshot is what body says about pool, for a session whose model draws on
// it. PlanType and ConfirmedAccountRef stay empty, because the answer names
// neither.
func BuildSnapshot(body []byte, pool Pool, fetchedAt time.Time) (session.RateLimitSnapshot, error) {
	a, err := read(body)
	if err != nil {
		return session.RateLimitSnapshot{}, err
	}
	windows := a.windows(pool, fetchedAt)
	if len(windows) == 0 {
		return session.RateLimitSnapshot{}, ErrNoWindow
	}
	return session.RateLimitSnapshot{
		Windows:             windows,
		SampledAt:           fetchedAt.Unix(),
		Provider:            session.ProviderGoogle,
		Product:             "Antigravity (" + string(pool) + ")",
		QuotaScope:          session.QuotaScopeModelGroup,
		QuotaID:             string(pool),
		AttributionEvidence: AttributionEvidence,
		ObservationSource:   ObservationSource,
		AttributionQuality:  session.AttributionQualityConfirmed,
		LastSuccessAt:       fetchedAt.Unix(),
		LastAttemptAt:       fetchedAt.Unix(),
	}, nil
}

// windows are pool's buckets that can be shown, in the answer's order.
func (a answerJSON) windows(pool Pool, fetchedAt time.Time) []session.RateLimitWindow {
	var windows []session.RateLimitWindow
	for _, g := range a.Command.Data.Groups {
		for _, b := range g.Buckets {
			kind, known := buckets[b.ID]
			if !known || kind.pool != pool {
				continue
			}
			if w, ok := b.window(kind.minutes, fetchedAt); ok {
				windows = append(windows, w)
			}
		}
	}
	return windows
}

// window maps b to a window. ok is false when the fraction is missing or outside
// 0 to 1, or when the reset is missing, past or further ahead than any window
// lasts: such a bucket is left out, never filled in.
func (b bucketJSON) window(minutes int, fetchedAt time.Time) (w session.RateLimitWindow, ok bool) {
	if b.RemainingFraction == nil || *b.RemainingFraction < 0 || *b.RemainingFraction > 1 {
		return session.RateLimitWindow{}, false
	}
	reset, err := time.Parse(time.RFC3339, b.ResetTime)
	if err != nil || !reset.After(fetchedAt) || session.ResetTooFarAhead(reset.Unix(), fetchedAt) {
		return session.RateLimitWindow{}, false
	}
	return session.RateLimitWindow{
		UsedPercent:   (1 - *b.RemainingFraction) * 100,
		WindowMinutes: minutes,
		ResetsAt:      reset.Unix(),
		LimitKind:     session.LimitKindAllowance,
	}, true
}
