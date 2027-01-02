package filesystem

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

const (
	costDirName = "cost"

	// costFileExt is the on-disk extension for one project's per-line JSONL
	// cost log (project+costFileExt under costDirName).
	costFileExt = ".jsonl"

	// costWriteInterval throttles how often a new row may be appended for a
	// given session. Keeps files small when cumulative totals tick forward
	// every couple of seconds during active work.
	costWriteInterval = 60 * time.Second

	// costSchemaVersion documents the on-disk row shape. v2 (#750) added the
	// branch and model columns; the format is forward/backward compatible
	// JSONL with omitempty, so pre-v2 rows simply decode with empty branch and
	// model (read back as "unknown" for those group axes) — no migration and
	// no daemon-restart requirement. The constant is documentary; rows do not
	// carry it. Note: rows written between #750 and #792's fix are also
	// schema-v2 but have an empty model for a different reason (a dead source
	// field, not a pre-v2 row) — no backfill for those either, they age out
	// under normal retention.
	costSchemaVersion = 2
)

// snapshotRow is the on-disk JSON shape for one cost-tracker line. One row
// per line (JSONL).
type snapshotRow struct {
	TS       int64  `json:"ts"`
	Project  string `json:"project,omitempty"`  // raw SessionState.ProjectName (filename is sanitized)
	Branch   string `json:"branch,omitempty"`   // SessionState.GitBranch ("" = detached/unknown); see #750
	Provider string `json:"provider,omitempty"` // "anthropic", "openai", or "" (unknown); see providerForSession
	// AttributionQuality records the confidence in Provider for THIS row,
	// added additively the same way CO2Grams was (issue #1996; see that
	// field's comment below for the precedent). Holds
	// session.AttributionQualityConfirmed when providerOf resolved Provider
	// from session-specific evidence at write time
	// (attributionQualityForProvider below); empty for every row written
	// before this field existed —
	// including a pre-#1994 row whose Provider was populated by the old
	// adapter-name guess, which never had evidence behind it. Read via
	// rowAttributionQuality, never re-derived from Provider or Model: a row
	// with no quality field reads back as guessed, never as confirmed, and
	// is never backfilled from a model catalog even when one names a
	// provider for that row's model.
	AttributionQuality string  `json:"attribution_quality,omitempty"`
	Model              string  `json:"model,omitempty"` // Metrics.ModelName, falling back to SessionState.Model ("" = unknown)
	Session            string  `json:"session"`
	Cost               float64 `json:"cost"`
	CO2Grams           float64 `json:"co2,omitempty"` // cumulative estimated CO2e grams (issue #829); rows written before this field existed read back as 0
	CumIn              int64   `json:"cum_in,omitempty"`
	CumOut             int64   `json:"cum_out,omitempty"`
	CumRead            int64   `json:"cum_read,omitempty"`
	CumCreate          int64   `json:"cum_create,omitempty"`
	// Refs are the session's labels by name when the row was written (#2373).
	// Left out when it had none, as in every row written before this field
	// existed. Their sources are on the session only: every scan decodes every
	// row, and no filter asks for a source.
	Refs map[string]string `json:"refs,omitempty"`
	// Account, Share and Uncovered are SessionState.PlanUsage (issue #2369):
	// the subscription account (session.PlanAccount.Key), the cumulative share
	// of a month of its plan, and the part of Cost no share stands for. Empty
	// and 0 on rows written before the fields existed and on sessions that never
	// had an account with a reading: their whole Cost is uncovered.
	Account   string  `json:"account,omitempty"`
	Share     float64 `json:"share,omitempty"`
	Uncovered float64 `json:"uncovered,omitempty"`
}

// setPlanUsage puts u on the row.
func (r *snapshotRow) setPlanUsage(u *session.PlanUsage) {
	r.Account, r.Share, r.Uncovered = u.Account().Key(), u.MonthShare, u.UncoveredUSD
}

// providerForSession resolves the billing provider whose subscription/usage
// a session's cost draws from, using the same evidence rule as
// services.ProviderForSession (issue #1994; duplicated here rather than
// imported because an outbound adapter may not depend on application/
// services — see architecture_test.go): there is no adapter-name switch.
// This reads the session's own rate_limit snapshot's Provider and
// AttributionQuality — stamped at the moment an adapter observed native
// evidence for it (claudecode/statusline.go, codex/parser_ratelimit.go) — rather
// than guessing from the adapter string, which cannot distinguish a claude-code
// session running against Bedrock/Vertex (a different billing relationship
// that never populates this stamp) from one running directly against
// Anthropic. A session with no snapshot, or one whose AttributionQuality
// isn't "confirmed" (including every row written before this field
// existed, which reads back as "" — the zero value), records "" (unknown).
// Such rows land in the per-provider rollup's reserved "unattributed" bucket
// (issue #1996 — see providerCostsByProvider in core/cmd/irrlichd/
// handlers.go) rather than being dropped from it, and are still counted in
// the per-project totals as before.
func providerForSession(state *session.SessionState) string {
	if state == nil || state.Metrics == nil || state.Metrics.RateLimit == nil {
		return ""
	}
	rl := state.Metrics.RateLimit
	if rl.AttributionQuality != session.AttributionQualityConfirmed {
		return ""
	}
	return rl.Provider
}

// attributionQualityGuessed is rowAttributionQuality's answer for a row that
// carries a Provider with no confirmation behind it — the shape a pre-#1994
// row has, since the adapter-name guess populated Provider without ever
// setting a quality stamp. Distinct from session.AttributionQualityEstimated
// (a future heuristic source; nothing sets it yet) — "guessed" names a
// specific historical cause (issue #1996), not a present quality tier.
const attributionQualityGuessed = "guessed"

// attributionQualityForProvider derives the AttributionQuality to persist on
// a NEW row from providerOf's resolved provider: session.
// AttributionQualityConfirmed whenever a provider was resolved, empty
// (nothing to grade — the row is unattributed, not guessed) otherwise.
//
// This is correct only as long as providerOf never returns a non-empty
// provider without evidence behind it — true today for providerForSession
// (the default) and, per SetProviderResolver's comment above, for the
// daemon's injected resolver too (issue #1994). A future resolver that
// returns a non-empty *guessed* provider would need this function widened to
// consult more than the resolver's return value alone.
func attributionQualityForProvider(provider string) string {
	if provider == "" {
		return ""
	}
	return session.AttributionQualityConfirmed
}

// rowAttributionQuality reports the confidence in row's Provider, read from
// the row's own AttributionQuality field only — never re-derived from
// Provider or Model, and never backfilled from a model catalog (issue
// #1996). Three outcomes: "" when Provider itself is empty (unattributed —
// there is no attribution to grade); session.AttributionQualityConfirmed
// when the row's own field says so; attributionQualityGuessed for
// everything else — most importantly a legacy row written before this field
// existed, which decodes with AttributionQuality == "" while still carrying
// a non-empty Provider from the pre-#1994 adapter-name guess. That legacy
// shape must never read back as confirmed just because Provider is
// populated; this function is the one place that rule is enforced — see
// TestRowAttributionQuality_LegacyRowReadsAsGuessed and the tools/mutate.sh
// run against the guard's default branch, in that test's own comment.
func rowAttributionQuality(r snapshotRow) string {
	if r.Provider == "" {
		return ""
	}
	if r.AttributionQuality == session.AttributionQualityConfirmed {
		return session.AttributionQualityConfirmed
	}
	return attributionQualityGuessed
}

// CostTracker persists per-session cost snapshots in append-only JSONL files,
// one file per project, under <appSupport>/cost/.
type CostTracker struct {
	dir string

	// providerOf resolves a session's billing provider for the snapshot row.
	// Defaults to providerForSession (first-party adapters only); the daemon
	// injects a resolver that also attributes wrapper agents — see
	// SetProviderResolver.
	providerOf func(*session.SessionState) string

	// planPrices returns the plan prices entered so far, nil while there are
	// none. See SetPlanPrices.
	planPrices func() outbound.PlanPricer

	// mu guards fileMus and lastWrite.
	mu        sync.Mutex
	fileMus   map[string]*sync.Mutex // projectName → per-file write mutex
	lastWrite map[string]snapshotRow // sessionID → last row we wrote
}

// NewCostTracker returns a tracker rooted at the user's Application Support
// directory. The directory is created on the first write.
func NewCostTracker() (*CostTracker, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("cannot determine home directory: %w", err)
	}
	return NewCostTrackerWithDir(filepath.Join(homeDir, appSupportDir, costDirName)), nil
}

// NewCostTrackerWithDir returns a tracker rooted at the given directory
// (useful for tests).
func NewCostTrackerWithDir(dir string) *CostTracker {
	return &CostTracker{
		dir:        dir,
		providerOf: providerForSession,
		planPrices: func() outbound.PlanPricer { return nil },
		fileMus:    make(map[string]*sync.Mutex),
		lastWrite:  make(map[string]snapshotRow),
	}
}

// Dir returns the directory where cost files live.
func (t *CostTracker) Dir() string { return t.dir }

// SetProviderResolver overrides how snapshot rows are attributed to a billing
// provider. The daemon injects a resolver backed by services.ProviderForSession
// so both copies of the evidence rule stay in one place; as of #1994 that
// resolver and this file's own default apply the identical rule (an adapter
// name alone is not evidence — see providerForSession above), so the
// injection is a no-op today but keeps a single call site ready for a future
// evidence source (e.g. a real account anchor) without touching this file.
// Call once at wiring time — not safe to call concurrently with
// RecordSnapshot.
func (t *CostTracker) SetProviderResolver(fn func(*session.SessionState) string) {
	if fn != nil {
		t.providerOf = fn
	}
}

// SetPlanPrices installs the source of the plan prices (issue #2369), read anew
// for every query. Call once at wiring time, like SetProviderResolver.
func (t *CostTracker) SetPlanPrices(fn func() outbound.PlanPricer) {
	if fn != nil {
		t.planPrices = fn
	}
}

// modelForRow resolves a session's model name for a cost row: prefer the
// live Metrics.ModelName (populated by the adapters/tailer as turns stream
// in), falling back to the SessionState.Model field when ModelName is empty
// or the "unknown" sentinel. Mirrors the equivalent resolution in the
// session-list handler (handlers_daemon.go's /state endpoint) — shared here between
// RecordSnapshot and RecordBaseline, the two callers within this file.
func modelForRow(state *session.SessionState) string {
	if state.Metrics.ModelName != "" && state.Metrics.ModelName != "unknown" {
		return state.Metrics.ModelName
	}
	return state.Model
}

// newRow is the snapshot row for state at ts. state must have metrics.
func (t *CostTracker) newRow(state *session.SessionState, ts int64) snapshotRow {
	m := state.Metrics
	provider := t.providerOf(state)
	row := snapshotRow{
		TS:                 ts,
		Project:            state.ProjectName,
		Branch:             state.GitBranch,
		Provider:           provider,
		AttributionQuality: attributionQualityForProvider(provider),
		Model:              modelForRow(state),
		Session:            state.SessionID,
		Cost:               m.EstimatedCostUSD,
		CO2Grams:           m.EstimatedCO2Grams,
		CumIn:              m.CumInputTokens,
		CumOut:             m.CumOutputTokens,
		CumRead:            m.CumCacheReadTokens,
		CumCreate:          m.CumCacheCreationTokens,
		Refs:               state.Refs.Values(),
	}
	if state.PlanUsage != nil {
		row.setPlanUsage(state.PlanUsage)
	}
	return row
}

// samePlanUsage reports whether r and other carry the same share of the same
// subscription.
func (r snapshotRow) samePlanUsage(other snapshotRow) bool {
	return r.Account == other.Account && r.Share == other.Share
}

// RecordSnapshot appends a row for the session if cost, its uncovered part, any
// cumulative token count, or the resolved model has changed since the last
// stored row, and at least costWriteInterval has elapsed since that row. A
// changed share of a subscription is written at once: it changes far less often
// than the cost, and nothing would write it later if the session went idle.
// No-ops on sessions without metrics or a project name — nothing useful to
// store.
func (t *CostTracker) RecordSnapshot(state *session.SessionState) error {
	return t.appendSnapshot(state, costWriteInterval)
}

// FlushSnapshot is RecordSnapshot without the wait since the last row.
func (t *CostTracker) FlushSnapshot(state *session.SessionState) error {
	return t.appendSnapshot(state, 0)
}

func (t *CostTracker) appendSnapshot(state *session.SessionState, minInterval time.Duration) error {
	if state == nil || state.Metrics == nil || projectKey(state.ProjectName) == "" {
		return nil
	}
	row := t.newRow(state, time.Now().Unix())
	return t.appendRow(row, func(prev snapshotRow, hasPrev bool) bool {
		if !hasPrev || !prev.samePlanUsage(row) {
			return true
		}
		unchanged := prev.Cost == row.Cost &&
			prev.Uncovered == row.Uncovered &&
			prev.CO2Grams == row.CO2Grams &&
			prev.CumIn == row.CumIn &&
			prev.CumOut == row.CumOut &&
			prev.CumRead == row.CumRead &&
			prev.CumCreate == row.CumCreate &&
			prev.Model == row.Model
		return !unchanged && row.TS-prev.TS >= int64(minInterval/time.Second)
	})
}

// RecordBaseline writes a single snapshot row for an existing session using
// FirstSeen as the timestamp. Used on daemon startup so the table has a
// starting point for sessions that predate the tracker.
func (t *CostTracker) RecordBaseline(state *session.SessionState) error {
	if state == nil || state.Metrics == nil || projectKey(state.ProjectName) == "" {
		return nil
	}
	ts := state.FirstSeen
	if ts == 0 {
		ts = time.Now().Unix()
	}
	return t.appendRow(t.newRow(state, ts), func(_ snapshotRow, hasPrev bool) bool { return !hasPrev })
}

// RecordPlanUsage appends a row for a session that is no longer stored: its
// last row with the new share (issue #2369). A no-op for a session this
// tracker has written no row for.
func (t *CostTracker) RecordPlanUsage(sessionID string, usage session.PlanUsage) error {
	t.mu.Lock()
	row, ok := t.lastWrite[sessionID]
	t.mu.Unlock()
	if !ok {
		return nil
	}
	row.TS = time.Now().Unix()
	row.setPlanUsage(&usage)
	return t.appendRow(row, func(prev snapshotRow, _ bool) bool { return !prev.samePlanUsage(row) })
}

// PlanUsageOf implements outbound.CostTracker. It reads the whole file of the
// session's project.
func (t *CostTracker) PlanUsageOf(state *session.SessionState) (*session.PlanUsage, error) {
	id, err := json.Marshal(state.SessionID) // as the rows spell it
	if err != nil {
		return nil, err
	}
	var usage session.PlanUsage
	var cost float64
	err = scanCostRows(t.filePath(projectKey(state.ProjectName)), bytes.Trim(id, `"`), func(r snapshotRow) {
		if r.Session != state.SessionID {
			return
		}
		if r.Account == "" {
			usage = session.PlanUsage{}
			return
		}
		if r.Share > usage.MonthShare {
			usage = usage.Add(session.PlanDay(r.TS), r.Share-usage.MonthShare)
		}
		usage.PlanAccount = session.PlanAccountOfKey(r.Account)
		usage.UncoveredUSD, cost = r.Uncovered, r.Cost
	})
	if err != nil || usage.Account().IsZero() {
		return nil, err
	}
	if state.Metrics != nil {
		usage.UncoveredUSD += max(0, state.Metrics.EstimatedCostUSD-cost)
	}
	return &usage, nil
}

// appendRow writes row to its project's file when due says so. due gets the
// last row written for the session and runs under t.mu.
func (t *CostTracker) appendRow(row snapshotRow, due func(prev snapshotRow, hasPrev bool) bool) error {
	project := projectKey(row.Project)
	t.mu.Lock()
	prev, hasPrev := t.lastWrite[row.Session]
	if !due(prev, hasPrev) {
		t.mu.Unlock()
		return nil
	}
	fm, ok := t.fileMus[project]
	if !ok {
		fm = &sync.Mutex{}
		t.fileMus[project] = fm
	}
	t.lastWrite[row.Session] = row
	t.mu.Unlock()

	data, err := json.Marshal(row)
	if err != nil {
		return fmt.Errorf("marshal cost row: %w", err)
	}
	data = append(data, '\n')

	if err := os.MkdirAll(t.dir, 0700); err != nil {
		return fmt.Errorf("create cost dir: %w", err)
	}

	fm.Lock()
	defer fm.Unlock()
	f, err := os.OpenFile(t.filePath(project), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("open cost file: %w", err)
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("append cost row: %w", err)
	}
	return nil
}

// Prune rewrites each project file to drop rows older than olderThanDays.
// olderThanDays <= 0 is a no-op.
func (t *CostTracker) Prune(olderThanDays int) error {
	if olderThanDays <= 0 {
		return nil
	}
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	cutoff := time.Now().Add(-time.Duration(olderThanDays) * 24 * time.Hour).Unix()
	// Collect session IDs that survive pruning so we can opportunistically
	// drop lastWrite entries for sessions that no longer appear in any
	// file (e.g. whose baseline row was older than olderThanDays).
	survivors := make(map[string]struct{})
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), costFileExt) {
			continue
		}
		project := strings.TrimSuffix(e.Name(), costFileExt)
		if err := t.pruneFile(filepath.Join(t.dir, e.Name()), project, cutoff, survivors); err != nil {
			return err
		}
	}
	t.mu.Lock()
	for sid := range t.lastWrite {
		if _, ok := survivors[sid]; !ok {
			delete(t.lastWrite, sid)
		}
	}
	t.mu.Unlock()
	return nil
}

func (t *CostTracker) pruneFile(path, project string, cutoff int64, survivors map[string]struct{}) error {
	t.mu.Lock()
	fm, ok := t.fileMus[project]
	if !ok {
		fm = &sync.Mutex{}
		t.fileMus[project] = fm
	}
	t.mu.Unlock()

	fm.Lock()
	defer fm.Unlock()

	// The read-transform-atomic-rename mechanics live in pruneJSONLFile, which
	// the autonomy span log (#1905) shares — this store keeps only the part
	// that is its own: which rows survive, and recording their session IDs.
	return pruneJSONLFile(path, func(line []byte) bool {
		keep, sid := filterPruneLine(line, cutoff)
		if keep && sid != "" {
			survivors[sid] = struct{}{}
		}
		return keep
	})
}

// filterPruneLine reports whether a row survives pruning (parses and is at or
// after cutoff) and, when it does, the session ID to record as a survivor.
func filterPruneLine(line []byte, cutoff int64) (keep bool, sessionID string) {
	var r snapshotRow
	if err := json.Unmarshal(line, &r); err != nil {
		return false, ""
	}
	if r.TS < cutoff {
		return false, ""
	}
	return true, r.Session
}

func (t *CostTracker) filePath(project string) string {
	return filepath.Join(t.dir, project+costFileExt)
}

// unsafeFileCharRe matches characters not allowed in a project filename.
// Project names come from folder basenames and may contain slashes or other
// unusual chars on odd systems; replace anything non-safe with '_'.
var unsafeFileCharRe = regexp.MustCompile(`[^A-Za-z0-9._-]`)

func projectKey(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	return unsafeFileCharRe.ReplaceAllString(name, "_")
}
