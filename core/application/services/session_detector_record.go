package services

import (
	"sync/atomic"
	"time"

	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
)

// recordCost is a helper that calls the optional CostTracker and logs but
// does not propagate errors — cost tracking must never block the detector.
func (d *SessionDetector) recordCost(state *session.SessionState) {
	if d.costTracker == nil || state == nil {
		return
	}
	if err := d.costTracker.RecordSnapshot(state); err != nil {
		d.log.LogError("cost-tracker", state.SessionID, err.Error())
	}
}

// recordQuotaReading hands the quota reading state carries to the recorder. A
// plan that is polled gets there from its poll too, which is the only one of the
// two that sees an unchanged answer.
func (d *SessionDetector) recordQuotaReading(state *session.SessionState) {
	if state.Metrics != nil {
		d.recordQuota.record(state.Metrics.RateLimit)
	}
}

// record emits a lifecycle event if recording is enabled. It assigns a
// monotonic sequence number and fills in the timestamp if missing, and returns
// that sequence number (0 when recording is off) so recordBypass can join its
// trace line to exactly this event.
func (d *SessionDetector) record(ev lifecycle.Event) int64 {
	if ev.Kind == lifecycle.KindStateTransition && ev.NewState != "" {
		ts := ev.Timestamp
		if ts.IsZero() {
			ts = time.Now()
		}
		if d.historyTracker != nil {
			d.historyTracker.OnTransition(ev.SessionID, ev.NewState, ts)
		}
		if d.transitions != nil {
			rule := ""
			if ev.Inputs != nil {
				rule = ev.Inputs.DecidedByRule
			}
			d.transitions(ev.SessionID, ev.NewState, rule, ts)
		}
	}
	if d.recorder == nil {
		return 0
	}
	ev.Seq = atomic.AddInt64(&d.recorderSeq, 1)
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now()
	}
	d.recorder.Record(ev)
	return ev.Seq
}

// classifierInputs snapshots the transient SessionMetrics signals that drive
// ClassifyState into a lifecycle.ClassifierInputs for attaching to recorded
// state-transition events (issue #757). Returns nil when metrics is nil so the
// event's omitempty Inputs field stays absent.
func classifierInputs(m *session.SessionMetrics) *lifecycle.ClassifierInputs {
	if m == nil {
		return nil
	}
	in := &lifecycle.ClassifierInputs{
		HasLiveBackgroundProcess:          m.HasLiveBackgroundProcess,
		PermissionPending:                 m.PermissionPending,
		CompactInProgress:                 m.CompactInProgress,
		OpenToolStalled:                   m.OpenToolStalled,
		SawUserBlockingToolClosedThisPass: m.SawUserBlockingToolClosedThisPass,
		SawManualCompactBoundary:          m.SawManualCompactBoundary,
		NoSubstantiveActivity:             m.NoSubstantiveActivity,
		HasOpenToolCall:                   m.HasOpenToolCall,
		LastOpenToolNames:                 m.LastOpenToolNames,
		LastEventType:                     m.LastEventType,
		LastWasUserInterrupt:              m.LastWasUserInterrupt,
		LastWasToolDenial:                 m.LastWasToolDenial,
		HookTurnDone:                      m.HookTurnDone,
		IdlePromptPending:                 m.IdlePromptPending,
	}
	// #1798: the two facts that make an error transition debuggable from a
	// recording. Guarded rather than unconditional so a healthy session's
	// snapshot is byte-identical to what it was before this field existed —
	// both are omitempty, so a nil error adds nothing to any sidecar.
	if m.SessionError != nil {
		in.SessionErrorClass = m.SessionError.Class
		in.SessionErrorPhase = string(m.SessionError.Phase)
	}
	return in
}

// withProvenance stamps the deciding rule and tier onto a classifier-inputs
// snapshot. Separate from classifierInputs because provenance is a property of
// the *verdict*, not of the metrics: the synthesizers emit transitions that no
// rule decided, and those must record no tier rather than borrow whichever one
// the ladder would have reached on its own.
func withProvenance(in *lifecycle.ClassifierInputs, v StateVerdict) *lifecycle.ClassifierInputs {
	if in == nil || !v.Tier.Known() {
		return in
	}
	in.DecidedByTier = v.Tier.String()
	in.DecidedByRule = v.Rule
	return in
}
