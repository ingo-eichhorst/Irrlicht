package main

// `irrlicht-ls --herdr-usage` answers herdr's `usage` plugin action (#2061):
// one schema-1 usage document — Factory's contract, mirrored field for field
// in herdrusage_contract_test.go — for the herdr pane named by HERDR_PANE_ID.
//
// herdr hands a plugin action the pane it was invoked for as HERDR_PANE_ID,
// which over the socket API is `context.focused_pane_id` — not necessarily
// the pane a person has focused. This mode reads only that variable; it never
// asks herdr which pane is focused.
//
// Every number it prints is one Irrlicht already holds. Where Irrlicht cannot
// vouch for a number it prints null, and when it knows why, the reason goes
// under `unavailable` keyed by the field's dotted path. A missing count is
// never written as zero.

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/daemonaddr"
)

// usageSchema is the contract version this mode writes.
const usageSchema = 1

// herdrUsageTimeout bounds the one daemon request. Factory gives the whole
// usage read — finding the action, invoking it, polling its log — 5s
// (runtime_herdr.rs USAGE_TIMEOUT at factory c3caaafe4), so the request must
// fail well inside that rather than be cut off by it.
const herdrUsageTimeout = 3 * time.Second

// usageDoc and the types below it are what this mode writes: schema 1.
type usageDoc struct {
	Schema    int            `json:"schema"`
	PaneID    string         `json:"pane_id"`
	SampledAt string         `json:"sampled_at"`
	Sessions  []harnessUsage `json:"sessions"`
	// Unavailable says why Sessions is empty, under "sessions". A document
	// that lists a session does not have it.
	Unavailable map[string]string `json:"unavailable,omitempty"`
	// Shortened is set when entries were left out to stay within herdr's limit.
	Shortened *session.LeftOut `json:"shortened,omitempty"`
}

type harnessUsage struct {
	SessionID      string          `json:"session_id"`
	Adapter        *string         `json:"adapter"`
	Model          *string         `json:"model"`
	Tokens         tokenCounts     `json:"tokens"`
	Cost           usageCost       `json:"cost"`
	ElapsedSeconds *float64        `json:"elapsed_seconds"`
	ActiveSeconds  *float64        `json:"active_seconds"`
	Subagents      []subagentUsage `json:"subagents"`
	RateLimit      *rateLimit      `json:"rate_limit"`
	// AccountRef names the account as the accounts document does (#2374).
	AccountRef *string    `json:"account_ref"`
	PlanShare  *planShare `json:"plan_share"`
	// EndedAt is when Irrlicht saw the session end (#2374). A session that is
	// still running does not have it.
	EndedAt     *string           `json:"ended_at,omitempty"`
	Unavailable map[string]string `json:"unavailable,omitempty"`
}

type tokenCounts struct {
	Input      *int64 `json:"input"`
	Output     *int64 `json:"output"`
	CacheRead  *int64 `json:"cache_read"`
	CacheWrite *int64 `json:"cache_write"`
}

type usageCost struct {
	USD           *float64 `json:"usd"`
	PricingSource *string  `json:"pricing_source"`
}

type subagentUsage struct {
	SessionID string      `json:"session_id"`
	Tokens    tokenCounts `json:"tokens"`
	Cost      usageCost   `json:"cost"`
	PlanShare *planShare  `json:"plan_share"`
}

// planShare is what a session used of the subscription it runs on (#2369).
type planShare struct {
	// MonthPercent is the share in percent of one month of the plan.
	MonthPercent float64 `json:"month_percent"`
	// USD is that share at the plan's price.
	USD *float64 `json:"usd"`
	// UncoveredUSD is the API token cost the share does not stand for.
	UncoveredUSD float64 `json:"uncovered_usd"`
}

type rateLimit struct {
	Provider           *string           `json:"provider"`
	PlanType           *string           `json:"plan_type"`
	AttributionQuality *string           `json:"attribution_quality"`
	Windows            []rateLimitWindow `json:"windows"`
}

type rateLimitWindow struct {
	WindowMinutes *int     `json:"window_minutes"`
	UsedPercent   *float64 `json:"used_percent"`
	ResetsAt      *string  `json:"resets_at"`
}

// herdrUsageEnv is what the mode reads from its environment and the clock —
// injected so tests need neither.
type herdrUsageEnv struct {
	paneID     string // HERDR_PANE_ID
	socketPath string // HERDR_SOCKET_PATH, which herdr 0.8.0 also passes
	url        string // the daemon's /api/v1/sessions
	warning    string // daemonaddr.ClientConfigWarning, folded into an error line
	client     *http.Client
	now        func() time.Time
	limit      int // bytes of output
}

// runHerdrUsage writes the usage document to stdout and returns the exit
// code. On any failure it writes exactly one line to stderr and nothing to
// stdout: 1 when the daemon could not answer, 2 when the request cannot be
// answered as asked. No panic escapes it.
func runHerdrUsage(env herdrUsageEnv, stdout, stderr io.Writer) (code int) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(stderr, "irrlicht-ls --herdr-usage: internal error: %v\n", r)
			code = 1
		}
	}()
	if env.paneID == "" {
		// Every session outside herdr has an empty pane id, so an empty
		// request would match all of them.
		fmt.Fprintln(stderr, "irrlicht-ls --herdr-usage: HERDR_PANE_ID is not set; herdr sets it for a plugin action")
		return 2
	}
	all, finished, err := fetchSessions(env)
	if err != nil {
		msg := err.Error()
		if env.warning != "" {
			msg += " (" + env.warning + ")"
		}
		fmt.Fprintf(stderr, "irrlicht-ls --herdr-usage: %s\n", oneLine(msg))
		return 1
	}
	doc, err := buildUsageDoc(all, finished, paneRequest{paneID: env.paneID, socketPath: env.socketPath}, env.now())
	if err != nil {
		fmt.Fprintf(stderr, "irrlicht-ls --herdr-usage: %s\n", oneLine(err.Error()))
		return 2
	}
	out, err := fitted(env.limit, doc.entries(), func(n int) any { return doc.without(n) })
	if err != nil {
		fmt.Fprintf(stderr, "irrlicht-ls --herdr-usage: %s\n", oneLine(err.Error()))
		return 1
	}
	if _, err := stdout.Write(out); err != nil {
		return 1
	}
	return 0
}

// defaultHerdrUsageEnv reads the real environment.
func defaultHerdrUsageEnv(getenv func(string) string) herdrUsageEnv {
	return herdrUsageEnv{
		paneID:     getenv("HERDR_PANE_ID"),
		socketPath: getenv("HERDR_SOCKET_PATH"),
		// A daemon from before finished_sessions reads the first include only.
		url:     daemonaddr.ClientURL("/api/v1/sessions?include=finished_subagents&include=finished_sessions"),
		warning: daemonaddr.ClientConfigWarning(),
		client:  &http.Client{Timeout: herdrUsageTimeout},
		now:     time.Now,
		limit:   herdrOutputLimit,
	}
}

// oneLine keeps a message to the single stderr line the contract allows.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// buildUsageDoc answers for one pane: every root session running in it, each
// with its child sessions listed as subagents. Only when none runs there does
// it answer with the sessions that ended there.
func buildUsageDoc(all []*session.SessionState, finished []session.FinishedSession, pane paneRequest, now time.Time) (usageDoc, error) {
	matched, err := sessionsInPane(all, pane)
	if err != nil {
		return usageDoc{}, err
	}
	childrenOf := childrenIndex(all)
	doc := usageDoc{
		Schema:    usageSchema,
		PaneID:    pane.paneID,
		SampledAt: now.UTC().Format(time.RFC3339),
		Sessions:  []harnessUsage{},
	}
	for _, r := range rootsOf(matched) {
		doc.Sessions = append(doc.Sessions, harnessUsageFor(r, descendants(r, childrenOf)))
	}
	if len(doc.Sessions) > 0 {
		return doc, nil
	}
	ended, err := sessionsInPane(endedStates(finished), pane)
	if err != nil {
		return usageDoc{}, err
	}
	for _, s := range ended {
		if s.SessionID != "" {
			doc.Sessions = append(doc.Sessions, endedUsageFor(s, childrenOf))
		}
	}
	if len(doc.Sessions) == 0 {
		doc.Unavailable = map[string]string{"sessions": noSessionReason(ended)}
	}
	return doc, nil
}
