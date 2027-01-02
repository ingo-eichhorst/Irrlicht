package metrics

import (
	"os"
	"slices"
	"sync"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/application/replayengine"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
	"irrlicht/core/ports/outbound"
)

// lockedTailer wraps a TranscriptTailer with its own mutex so that
// concurrent ComputeMetrics calls for different sessions don't block
// each other — only calls for the same transcript path serialize.
type lockedTailer struct {
	mu sync.Mutex
	t  *tailer.TranscriptTailer
	lp string // path to the session ledger file; empty when ledger dir is unavailable
	// p is the parser instance this tailer feeds — the ONLY one that has seen
	// this transcript's lines. Held so per-parser state (e.g. an adapter's
	// open-subagent set) can be read back; see countOpenSubagents.
	p tailer.TranscriptParser
	// dropText keeps the conversation's text out of the ledger (#2372).
	dropText bool
}

// Adapter implements ports/outbound.MetricsCollector using the transcript-tailer package.
// It caches TranscriptTailer instances per path so that lastOffset-based
// incremental reads work across calls, avoiding re-parsing the full 64KB tail.
//
// For adapters that register a MetricsProvider (e.g. OpenCode with its SQLite
// database), ComputeMetrics delegates to that provider instead of the tailer.
type Adapter struct {
	mu               sync.Mutex // protects the tailers map only
	tailers          map[string]*lockedTailer
	parsers          map[string]agents.ParserFactory
	subagents        map[string]agents.SubagentCounter
	metricsProviders map[string]agents.MetricsProvider
	usageCoverage    map[string]*session.UsageCoverage
	fallbackName     string // adapter name to use when the requested name is unknown
	// converter performs the tailer→domain conversion, including the one-line
	// intent/question headline compaction (issue #759). Built once from the
	// Registry's compactor; nil compactor → identity headlines.
	converter *replayengine.MetricsConverter
	// ledgersWithoutText is Registry.LedgersWithoutText.
	ledgersWithoutText bool
}

// Registry holds the per-adapter behaviour the metrics adapter dispatches
// on. Callers populate it from an []agent.Agent slice via the helpers in
// core/adapters/inbound/agents (Parsers, SubagentCounters,
// MetricsProviders).
type Registry struct {
	Parsers          map[string]agents.ParserFactory
	SubagentCounters map[string]agents.SubagentCounter
	MetricsProviders map[string]agents.MetricsProvider
	// UsageCoverage maps an adapter name to its usage declaration (#2061),
	// stamped onto every session's metrics. An adapter absent here declares
	// nothing. Nil is allowed and declares nothing for anyone.
	UsageCoverage map[string]*session.UsageCoverage
	// FallbackName is the adapter name whose parser handles unknown
	// adapters (preserves the "default to Claude Code" behaviour). Looked
	// up in Parsers at parse time — single source of truth for the
	// fallback factory, and zero ambiguity if Parsers["claude-code"] is
	// ever swapped.
	FallbackName string
	// Compactor produces the one-line intent/question headlines (issue #759).
	// Nil means identity (headlines carry the full text) — what existing tests
	// that build a bare Registry get.
	Compactor outbound.TextCompactor
	// LedgersWithoutText keeps the conversation's text out of every ledger
	// until KeepLedgerText allows it for that transcript (#2372). Set when the
	// user lists numbers-only folders: a ledger is written before anyone can
	// say which folder the session is in.
	LedgersWithoutText bool
}

// New returns a metrics Adapter configured from the given Registry.
func New(r Registry) *Adapter {
	return &Adapter{
		tailers:          make(map[string]*lockedTailer),
		parsers:          r.Parsers,
		subagents:        r.SubagentCounters,
		metricsProviders: r.MetricsProviders,
		usageCoverage:    r.UsageCoverage,
		fallbackName:     r.FallbackName,
		converter:        replayengine.NewMetricsConverter(r.Compactor),

		ledgersWithoutText: r.LedgersWithoutText,
	}
}

// parserFor returns a fresh TranscriptParser for the given adapter name,
// falling back to the parser registered under fallbackName for unknown
// names. Returns nil when neither lookup yields a factory.
func (a *Adapter) parserFor(name string) tailer.TranscriptParser {
	if f, ok := a.parsers[name]; ok {
		return f()
	}
	if f, ok := a.parsers[a.fallbackName]; ok {
		return f()
	}
	return nil
}

// countOpenSubagents returns the adapter-specific count of in-process child
// agents currently running, or zero when the adapter did not register a counter.
//
// The LIVE parser wins over the registry closure. agents.SubagentCounters
// builds one parser at wiring time and closes over it, while this Adapter
// builds a separate parser per transcript path — so the closed-over instance
// never consumes a line, and an adapter whose count lives in parser state
// (copilot's open-subagent set, #1256) would read zero forever. Claude Code
// was immune only by accident: its counter is a pure function of the metrics
// passed in and ignores the receiver, so it reads identically either way.
//
// The registry lookup stays as the fallback for a counter registered without
// a corresponding parser instance.
func (a *Adapter) countOpenSubagents(name string, m *tailer.SessionMetrics, p tailer.TranscriptParser) int {
	if sc, ok := p.(agent.SubagentCounter); ok {
		return sc.OpenSubagents(m)
	}
	if f, ok := a.subagents[name]; ok {
		return f(m)
	}
	return 0
}

// billingArrangement is what the live parser's transcript shows about who pays
// for the session's current model (agent.BillingEvidencer, issue #2011), "" for
// an adapter that reports nothing.
func billingArrangement(p tailer.TranscriptParser) string {
	if be, ok := p.(agent.BillingEvidencer); ok {
		return be.BillingArrangement()
	}
	return ""
}

// transcriptProvider is the provider that the live parser's transcript names
// for the session's current model (agent.ProviderEvidencer, issue #2396), "" for
// an adapter that reports nothing.
func transcriptProvider(p tailer.TranscriptParser) string {
	if pe, ok := p.(agent.ProviderEvidencer); ok {
		return pe.TranscriptProvider()
	}
	return ""
}

// ComputeMetrics analyses the transcript at transcriptPath and returns session metrics.
// The adapter parameter selects the correct transcript parser.
// Returns (nil, nil) when the transcript doesn't exist yet or yields no data.
//
// For adapters with a registered MetricsProvider (e.g. OpenCode), the provider
// is called directly. The transcriptPath for such adapters doubles as a session
// discriminator: it is formatted as "<dbPath>?session=<sessionID>" so the
// provider can extract both the database path and the session ID.
func (a *Adapter) ComputeMetrics(transcriptPath, adapter string) (*session.SessionMetrics, error) {
	if transcriptPath == "" {
		return nil, nil
	}

	// Delegate to adapter-specific provider when registered.
	if provider, ok := a.metricsProviders[adapter]; ok {
		m, err := provider(transcriptPath, "")
		a.stampUsageCoverage(m, adapter)
		return m, err
	}

	a.mu.Lock()
	lt, ok := a.tailers[transcriptPath]
	if !ok {
		parser := a.parserFor(adapter)
		t := tailer.NewTranscriptTailer(transcriptPath, parser, adapter)
		lp := ledgerPath(transcriptPath)
		if s := loadLedger(lp); s != nil {
			t.SetLedgerState(*s)
		}
		lt = &lockedTailer{t: t, lp: lp, p: parser, dropText: a.ledgersWithoutText}
		a.tailers[transcriptPath] = lt
	}
	a.mu.Unlock()

	// Per-tailer lock: serializes calls for the same path but allows
	// different sessions to process concurrently.
	lt.mu.Lock()
	m, err := lt.t.TailAndProcess()
	if err == nil && m != nil {
		lt.saveLedger()
	}
	lt.mu.Unlock()
	if err != nil || m == nil {
		return nil, nil //nolint:nilerr — absent transcript is not an error
	}
	// Plain field copies + headline compaction live in the shared
	// MetricsConverter — the single tailer→domain conversion shared with the
	// replay paths. Everything below is a live-only enrichment.
	result := a.converter.Convert(m)
	result.OpenSubagents = a.countOpenSubagents(adapter, m, lt.p)
	result.BillingArrangement = billingArrangement(lt.p)
	result.TranscriptProvider = transcriptProvider(lt.p)
	// The tailer keeps the last snapshot it saw. After Pi has moved on to another
	// provider that is the one of the provider before, which would also keep the
	// new provider's reading out (SessionDetector.SetProviderRateLimit).
	if own := RateLimitToDomain(m.RateLimit); own != nil && session.ReadingFits(own, result) {
		result.RateLimit = own
		history := tailerRateLimitHistoryToDomain(m.RateLimitHistory)
		if eta := session.ForecastCap(history, time.Now()); eta != nil {
			etaUnix := eta.Unix()
			result.RateLimitForecastEta = &etaUnix
		}
	}
	markerEst := tailerTaskEstimateToDomain(m.TaskEstimate)
	var markerBase *session.TaskEstimate
	if markerEst != nil {
		markerBase = tailerTaskEstimateToDomain(m.TaskEstimateBase)
	}
	enrichTaskForecast(result, markerEst, markerBase, time.Now())
	a.stampUsageCoverage(result, adapter)
	if result.ModelName == "" {
		result.ModelName = "unknown"
	}
	if result.PressureLevel == "" {
		result.PressureLevel = "unknown"
	}
	return result, nil
}

// stampUsageCoverage attaches the adapter's usage declaration (#2061) to m,
// keyed by the adapter name the session was registered under — the same name
// every other per-adapter lookup here uses, never a fallback adapter's:
// borrowing Claude Code's parser for an unknown name is not evidence that the
// session's agent counts what Claude Code counts.
//
// A coverage the metrics path already set is kept: opencode's 2.x store path
// declares its own (opencode/metrics_v2.go), because what it counts differs
// from the same adapter's 1.x path.
func (a *Adapter) stampUsageCoverage(m *session.SessionMetrics, adapter string) {
	if m == nil || m.UsageCoverage != nil {
		return
	}
	// A fresh copy per session, never the shared declaration: the session
	// snapshot outlives this call and must not alias registry state.
	if cov := a.usageCoverage[adapter]; cov != nil {
		c := *cov
		c.TokenTypes = slices.Clone(cov.TokenTypes)
		m.UsageCoverage = &c
	}
}

// ComputeMetricsTimeline returns cumulative SessionMetrics snapshots — one per
// transcript turn/accumulation point, ascending by VirtualTime — so a replay
// viewer can animate cost/tokens across the playhead instead of showing only
// the final total. It drives a throwaway replayengine pass on a private tailer
// (its own scratch file), so it never touches the per-path tailer cache or the
// on-disk ledger that ComputeMetrics maintains.
//
// Returns nil for an absent/empty transcript and for adapters backed by a
// MetricsProvider (e.g. OpenCode's SQLite store) which have no transcript-line
// stream to accumulate over — callers fall back to a single ComputeMetrics.
func (a *Adapter) ComputeMetricsTimeline(transcriptPath, adapter string) ([]session.MetricsTimelinePoint, error) {
	if transcriptPath == "" {
		return nil, nil
	}
	if _, ok := a.metricsProviders[adapter]; ok {
		return nil, nil // no transcript-line stream; caller uses single-shot
	}
	parser := a.parserFor(adapter)
	if parser == nil {
		return nil, nil
	}
	res, err := replayengine.ReplayTranscript(transcriptPath, replayengine.Options{
		Adapter:                    adapter,
		Parser:                     parser,
		DisableModelConfigFallback: true,
		EmitMetricsTimeline:        true,
	})
	if err != nil || res == nil || len(res.MetricsTimeline) == 0 {
		return nil, err //nolint:nilerr — absent/empty transcript is not an error
	}
	out := make([]session.MetricsTimelinePoint, 0, len(res.MetricsTimeline))
	for _, s := range res.MetricsTimeline {
		markerEst := tailerTaskEstimateToDomain(s.TaskEstimate)
		var markerBase *session.TaskEstimate
		if markerEst != nil {
			markerBase = tailerTaskEstimateToDomain(s.TaskEstimateBase)
		}
		// Anchor the forecast at the turn's VirtualTime, not wall-clock, so a
		// replayed timeline's ETA is reproducible from the transcript (#753).
		enrichTaskForecast(s.Metrics, markerEst, markerBase, s.VirtualTime)
		out = append(out, session.MetricsTimelinePoint{VirtualTime: s.VirtualTime, Metrics: s.Metrics})
	}
	return out, nil
}

// PruneEntry releases per-session state when a session ends: drops the
// in-memory tailer cache entry and removes the on-disk ledger file. Idempotent
// on a missing transcript path or already-removed ledger file. Silent on I/O
// errors — the ledger is best-effort cache, not authoritative state.
//
// We don't take the per-tailer lock — caller invariant is that PruneEntry runs
// in response to EventRemoved (transcript file gone), so any concurrent
// TailAndProcess returns nil metrics without saving. If a save did race in,
// the daemon-startup orphan sweep would clean it up on next restart.
func (a *Adapter) PruneEntry(transcriptPath string) {
	if transcriptPath == "" {
		return
	}
	a.mu.Lock()
	delete(a.tailers, transcriptPath)
	a.mu.Unlock()
	if lp := ledgerPath(transcriptPath); lp != "" {
		_ = os.Remove(lp)
	}
}
