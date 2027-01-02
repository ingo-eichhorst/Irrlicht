package metrics

import (
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// IngestRateLimit pushes a rate-limit snapshot into the tailer for
// transcriptPath. Used by the Claude Code statusline hook receiver. No-op
// when no tailer exists for the path (snapshot arrived before the session
// was detected) — the snapshot is simply dropped; the next statusline tick
// will populate it once the tailer exists. A nil snap goes to the parser when
// it is an agent.QuotaAbsenceObserver; the next ComputeMetrics saves what it
// makes of it.
func (a *Adapter) IngestRateLimit(transcriptPath string, snap *session.RateLimitSnapshot) {
	if transcriptPath == "" {
		return
	}
	a.mu.Lock()
	lt, ok := a.tailers[transcriptPath]
	a.mu.Unlock()
	if !ok {
		return
	}
	lt.mu.Lock()
	defer lt.mu.Unlock()
	if snap != nil {
		lt.t.IngestRateLimit(domainRateLimitToTailer(snap))
	} else if o, ok := lt.p.(agent.QuotaAbsenceObserver); ok {
		o.ObserveNoQuota()
	}
}

// IngestTaskEstimate implements ports/outbound.MetricsCollector. Mirrors
// IngestRateLimit: hook-delivered estimates (#604) reach the session's
// tailer when one exists; otherwise no-op — the next ComputeMetrics creates
// the tailer and the next hook delivery lands.
func (a *Adapter) IngestTaskEstimate(transcriptPath string, est *session.TaskEstimate) {
	if transcriptPath == "" || est == nil {
		return
	}
	a.mu.Lock()
	lt, ok := a.tailers[transcriptPath]
	a.mu.Unlock()
	if !ok {
		return
	}
	tailerEst := &tailer.TaskEstimate{
		TotalRounds:     est.TotalRounds,
		CompletedRounds: est.CompletedRounds,
		Risk:            est.Risk,
		Confidence:      est.Confidence,
		ObservedAt:      est.UpdatedAt,
	}
	lt.mu.Lock()
	lt.t.IngestTaskEstimate(tailerEst)
	lt.mu.Unlock()
}

// IngestTaskSummary implements ports/outbound.MetricsCollector. Mirrors
// IngestTaskEstimate: a hook-delivered task-summary marker (#738) reaches the
// session's tailer when one exists; otherwise no-op.
func (a *Adapter) IngestTaskSummary(transcriptPath, text string, observedAt int64) {
	if transcriptPath == "" || text == "" {
		return
	}
	a.mu.Lock()
	lt, ok := a.tailers[transcriptPath]
	a.mu.Unlock()
	if !ok {
		return
	}
	lt.mu.Lock()
	lt.t.IngestTaskSummary(&tailer.TaskSummary{Text: text, ObservedAt: observedAt})
	lt.mu.Unlock()
}

// ClearSessionError implements ports/outbound.MetricsCollector. Mirrors
// IngestRateLimit: the Stop hook's authoritative turn boundary retires the
// session's sticky error when a tailer exists; otherwise no-op. A missing
// tailer is the correct no-op here rather than a dropped signal — with no
// tailer there is no sticky error to clear, and the next ComputeMetrics
// rebuilds from the transcript.
func (a *Adapter) IngestTurnBoundary(transcriptPath string) {
	if transcriptPath == "" {
		return
	}
	a.mu.Lock()
	lt, ok := a.tailers[transcriptPath]
	a.mu.Unlock()
	if !ok {
		return
	}
	lt.mu.Lock()
	lt.t.IngestTurnBoundary()
	lt.mu.Unlock()
}

// PurgeDeadBackgroundProcs implements ports/outbound.MetricsCollector. The
// session detector calls it when its lsof liveness probe finds no live writer
// on any of the probed output files: those processes died without a
// transcript-observable termination, so the tailer's open set (and the ledger
// persisting it) would otherwise resurrect them as phantom open processes on
// every restart. Only entries matching the probed outputs are dropped — a
// process spawned after the probe's snapshot must survive. The ledger is
// saved immediately so the purge survives a restart that happens before the
// next TailAndProcess pass. No-op when no tailer exists for the path.
// See issue #649.
func (a *Adapter) PurgeDeadBackgroundProcs(transcriptPath string, outputs []string) {
	if transcriptPath == "" || len(outputs) == 0 {
		return
	}
	a.mu.Lock()
	lt, ok := a.tailers[transcriptPath]
	a.mu.Unlock()
	if !ok {
		return
	}
	lt.mu.Lock()
	lt.t.PurgeBackgroundProcs(outputs)
	saveLedger(lt.lp, lt.t.GetLedgerState())
	lt.mu.Unlock()
}

// PurgeDeadBackgroundPIDs implements ports/outbound.MetricsCollector — the
// PID-keyed counterpart to PurgeDeadBackgroundProcs for adapters that track a
// backgrounded command by PID (Gemini CLI). Same no-op-without-tailer and
// ledger-save semantics. See issue #661.
func (a *Adapter) PurgeDeadBackgroundPIDs(transcriptPath string, pids []string) {
	if transcriptPath == "" || len(pids) == 0 {
		return
	}
	a.mu.Lock()
	lt, ok := a.tailers[transcriptPath]
	a.mu.Unlock()
	if !ok {
		return
	}
	lt.mu.Lock()
	lt.t.PurgeBackgroundProcsByID(pids)
	saveLedger(lt.lp, lt.t.GetLedgerState())
	lt.mu.Unlock()
}
