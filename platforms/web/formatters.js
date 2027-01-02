import { displaySessionId } from './sessionIdentity.js';
import { planAmount, sessionCost } from './planCost.js';

// formatters.js — pure, stateless presentation helpers shared by row
// rendering and the quota chips: duration/cost/token/percentage text,
// the task-completion ETA chip's text/range logic (#558/#616/#753), and
// the per-state SVG icon registry. No DOM, no fetch, no module state —
// every function here is a straight input->output transform, which is
// what makes them directly unit-testable (irrlicht.test.js) without a
// jsdom render pass.

// --- SVG Icons (compact 12px) ---
const svgIcons = {
  working: '<svg viewBox="0 0 16 16" fill="none"><circle class="core" cx="8" cy="8" r="8" fill="#8B5CF6"/></svg>',
  waiting: '<svg viewBox="0 0 16 16" fill="none"><rect x="4" y="3" width="2.5" height="10" rx="1" fill="#FF9500"/><rect x="9.5" y="3" width="2.5" height="10" rx="1" fill="#FF9500"/></svg>',
  ready: '<svg viewBox="0 0 16 16" fill="none"><circle cx="8" cy="8" r="6.5" stroke="#34C759" stroke-width="1.5"/><path d="M5 8.2l2 2 4-4.4" stroke="#34C759" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/></svg>',
  cancelled: '<svg viewBox="0 0 16 16" fill="none"><circle cx="8" cy="8" r="6.5" stroke="#8E8E93" stroke-width="1.5"/><path d="M5.5 5.5l5 5M10.5 5.5l-5 5" stroke="#8E8E93" stroke-width="1.5" stroke-linecap="round"/></svg>',
  // Unknown / unrecognized state (#1797) — a session state this build has
  // never heard of, e.g. one written by a newer daemon. Deliberately
  // `currentColor` rather than an inlined hex: the .state-unknown rule in
  // irrlicht.css points that at var(--unknown), a token paired by value with
  // macOS IrrHex.unknown. (The `cancelled` entry above inlines its hex and so
  // follows no theme override at all — a known wart, left alone rather than
  // copied.)
  unknown: '<svg class="state-unknown" viewBox="0 0 16 16" fill="none"><circle cx="8" cy="8" r="6.5" stroke="currentColor" stroke-width="1.5"/><path d="M6.2 6.2a1.85 1.85 0 113 1.5c-.7.5-1.2.85-1.2 1.6" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/><circle cx="8" cy="11.6" r="0.85" fill="currentColor"/></svg>',
  // Session error (#1801) — the fourth lifecycle state: the agent's own
  // machinery failed. `currentColor` + a class hook, like `unknown` above and
  // for the same reason: the .state-error rule in irrlicht.css points it at
  // var(--error), whose light-theme value is a DIFFERENT hex (WCAG-corrected),
  // so an inlined hex here would render the light theme at 3.01:1. The four
  // entries above inline theirs and follow no override — the known wart #1797
  // recorded, deliberately not copied.
  //
  // Deliberately NOT given the `core` class: that is what
  // `.row-state-icon svg circle.core` animates, and a pulsing red dot would
  // read as "working" — the one thing an errored session is not.
  error: '<svg class="state-error" viewBox="0 0 16 16" fill="none"><circle cx="8" cy="8" r="6.5" stroke="currentColor" stroke-width="1.5"/><path d="M8 4.6v4.2" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/><circle cx="8" cy="11.4" r="0.9" fill="currentColor"/></svg>',
};

// stateIcon maps a session state to its 12px glyph. An unrecognized state gets
// the neutral `unknown` icon, NEVER the green ready checkmark (#1797): green
// reads as "this session finished cleanly", which is the single worst thing to
// claim at the exact moment the dashboard cannot interpret what the daemon
// said. A blank/missing state lands here too, for the same reason.
export function stateIcon(state) { return svgIcons[state] || svgIcons.unknown; }

// --- Helpers ---
export function shortModel(m) {
  if (!m || m === 'unknown') return '';
  return m.replace(/^claude-/, '').replace(/-(\d)/, '.$1');
}

export function formatCost(usd) {
  if (!usd || usd <= 0) return '';
  return '$' + usd.toFixed(2);
}

// formatCO2 renders an estimated CO2e footprint (issue #829). Grams span a
// wide range across sessions (milligrams for a short chat, kilograms for a
// long agentic run), so the unit adapts rather than showing e.g. "0.0g".
export function formatCO2(grams) {
  if (!grams || grams <= 0) return '';
  if (grams < 1) return (grams * 1000).toFixed(0) + 'mg CO2e';
  if (grams < 1000) return grams.toFixed(1) + 'g CO2e';
  return (grams / 1000).toFixed(2) + 'kg CO2e';
}

// co2TierTitle explains the confidence behind a CO2 estimate — every figure
// here is modeled from public disclosures, never measured (no provider
// exposes per-request energy telemetry), so the tooltip says so rather than
// presenting a bare number as fact. Mirrors capacity.CO2Tier's Go-side values.
export function co2TierTitle(tier) {
  if (tier === 'provider_disclosed') {
    return 'Estimated CO2e, normalized from a provider-published energy/CO2 disclosure — not a live measurement.';
  }
  return 'Estimated CO2e — no public per-model figure exists for this model, so a cross-model fallback average is used. Not a live measurement.';
}

// figureText is the text of a cost figure from planCost.js: a share of a plan
// shows its 0, an API token cost of 0 shows nothing.
export function figureText(cost) {
  return cost.isShare ? planAmount(cost.usd) : formatCost(cost.usd);
}

// costCellDisplay resolves the per-session row's cost/CO2 slot (issue #829)
// to its text + tooltip for the given display mode, keeping the mode
// branching out of updateSessionRow's already-large row-rendering function.
// In cost mode `planUsage` and `basis` decide which figure it is (#2369).
export function costCellDisplay(metrics, mode, planUsage, basis) {
  if (mode === 'co2') {
    return { text: formatCO2(metrics.estimated_co2_grams), title: co2TierTitle(metrics.co2_tier) };
  }
  const cost = sessionCost(metrics.estimated_cost_usd, planUsage, basis);
  return {
    text: figureText(cost),
    title: cost.note + ' Click to show CO2 estimate.',
  };
}

export function fmtDuration(secs) {
  const h = Math.floor(secs / 3600);
  const m = Math.floor((secs % 3600) / 60);
  const s = secs % 60;
  if (h > 0) return h + 'h' + m + 'm';
  if (m > 0) return m + 'm' + s + 's';
  return s + 's';
}

export function formatElapsed(firstSeen, elapsedStored, isActive) {
  if (isActive && firstSeen) {
    return fmtDuration(Math.max(0, Math.floor(Date.now() / 1000 - firstSeen)));
  }
  if (elapsedStored && elapsedStored > 0) return fmtDuration(elapsedStored);
  return '';
}

// Minute-resolution duration for the task-ETA chip — fmtDuration's
// second-level detail would make the chip flicker every tick for a
// number that is inherently rough.
export function fmtEtaDuration(secs) {
  if (secs < 60) return '<1m';
  const mins = Math.round(secs / 60);
  const h = Math.floor(mins / 60);
  const m = mins % 60;
  if (h > 0) return h + 'h' + (m > 0 ? m + 'm' : '');
  return m + 'm';
}

// fmtEtaText renders the remaining-time text with exactly ONE sign —
// "~" (approximate) or "<" (upper bound), never both, never a degenerate
// "2m–2m" range. highSecs null → point estimate.
//   point, ≥1m   → "~12m left"
//   point, <1m   → "<1m left"
//   range, low <1m → "<2m left"   (the range collapses to its upper bound)
//   range, low==high → point rules
//   range        → "~8m–12m left"
export function fmtEtaText(remaining, highSecs) {
  const low = fmtEtaDuration(remaining);
  if (highSecs !== null) {
    const high = fmtEtaDuration(highSecs);
    if (low !== high) {
      if (remaining < 60) return '<' + high + ' left';
      return '~' + low + '–' + high + ' left';
    }
  }
  if (remaining < 60) return '<1m left';
  return '~' + low + ' left';
}

// How old the last progress marker may get before the ETA chip dims rather
// than letting the projection drift. Mirrors the daemon's
// session.TaskEstimateGraceAge (core/domain/session/task_estimate.go) —
// restated rather than imported because this is the JS side of the same
// product decision.
const ETA_STALE_AGE_SEC = 180;

// etaChipHeader builds the parts every ETA-chip branch shares (#1223): the
// stale flag and the tooltip title, both derived from the marker's age.
// Each branch then contributes only its own `text` and any title suffix.
//
// `completed` is passed in rather than read off `est` on purpose: the
// zero-rounds branch is taken for any non-positive completed_rounds AND for
// a missing one (null/undefined — see taskEtaPresentation's guard), and that
// path must still label the tooltip "0/N rounds"; reading est.completed_rounds
// there would render "undefined/N rounds". Argument order mirrors
// SessionRowView.swift's etaChipHeader.
function etaChipHeader(est, sourceLabel, completed, nowSec) {
  const title = 'Task ETA — ' + sourceLabel + ' ' + completed + '/' + est.total_rounds + ' rounds';
  if (est.updated_at > 0) {
    const age = Math.max(0, Math.floor(nowSec - est.updated_at));
    return { stale: age > ETA_STALE_AGE_SEC, title: title + ', updated ' + fmtDuration(age) + ' ago' };
  }
  return { stale: false, title: title };
}

// taskEtaPresentation decides the task-completion ETA chip for a session
// (issue #558, agent-authored estimate). Returns null when the chip must
// be hidden: session not `working`, no estimate, no reported progress, or
// no projected eta. Otherwise { text, stale, title }: a range whose HIGH
// bound is pinned at the last marker — 1.5× the projected remaining time
// below half the rounds ("~8m–12m left"), the bare projected remaining
// at/above half (#616) — and stale=true when the last marker is older
// than 3min so the chip degrades instead of letting the ETA drift.
//
// The eta is anchored at the marker (daemon-side), so the LOW bound
// counts down in real time between marker updates while the HIGH bound
// stays pinned until the agent reports fresh progress: "~3m–5m left"
// becomes "~2m–5m left" a minute later, never the other way around.
// At/above half the rounds low == high right at a marker, so the range
// collapses to a point ("~5m left") and widens as wall clock passes
// without fresh progress — never a bare countdown (#616). Mirrored in
// SessionRowView.swift's taskEtaPresentation.
// Zero completed rounds: no MEASURED rate yet, but the daemon projects from
// a corpus prior (#753) so a real number appears at the very first marker
// instead of "estimating…" (the agent has committed to a plan, #604/#602).
// Widen the range generously (2×) to signal a population prior, not a
// measured rate; with no projection (e.g. a subagent aggregate) fall back
// to the progress-only "estimating…" chip.
function zeroRoundsEtaPresentation(est, eta, nowSec, sourceLabel) {
  // Same undefined-handling fix as taskEtaPresentation's completed_rounds
  // check above: `undefined <= 0` is false, so a missing total_rounds must
  // be checked explicitly or this falls through to render "0/undefined".
  if (est.total_rounds == null || est.total_rounds <= 0) return null;
  // Literal 0, not est.completed_rounds — this branch also takes a missing
  // completed_rounds, which must still read "0/N" (see etaChipHeader).
  const head = etaChipHeader(est, sourceLabel, 0, nowSec);
  if (!eta) return { text: 'estimating…', stale: head.stale, title: head.title };
  const rem0 = Math.max(0, Math.floor(eta - nowSec));
  const high0 = est.updated_at > 0
    ? Math.max(rem0, Math.floor((eta - est.updated_at) * 2))
    : Math.floor(rem0 * 2);
  return { text: fmtEtaText(rem0, high0), stale: head.stale, title: head.title + ' · rough prior' };
}

// Progress without a projection (e.g. a subagent aggregate whose children
// carry no etas yet, #626): show a rounds-only chip rather than hiding one
// that was visible moments ago.
function roundsOnlyEtaPresentation(est, nowSec, sourceLabel) {
  const head = etaChipHeader(est, sourceLabel, est.completed_rounds, nowSec);
  return {
    text: est.completed_rounds + '/' + est.total_rounds,
    stale: head.stale,
    title: head.title,
  };
}

// Every round reported done, but the session is still working (#977). The
// daemon projects the marker itself here — the measured post-completion tail
// is bimodal, so any padded number would be wrong for most sessions (see
// tools/eta-research's last-mile section). What was wrong was rendering that
// as a confident "<1m left" when the truth is "usually seconds, sometimes
// another hour": "wrapping up" is honest across the whole distribution.
// Mirrored in SessionRowView.swift.
function wrappingUpEtaPresentation(est, nowSec, sourceLabel) {
  const age = est.updated_at > 0 ? Math.max(0, Math.floor(nowSec - est.updated_at)) : 0;
  let title = 'Task ETA — ' + sourceLabel + ' ' + est.completed_rounds + '/' + est.total_rounds
    + ' rounds, all reported done';
  if (est.updated_at > 0) title += ', updated ' + fmtDuration(age) + ' ago';
  return {
    text: 'wrapping up',
    stale: est.updated_at > 0 && age > 180,
    title: title + ' · verification and wrap-up may still be running',
  };
}

// Progress with a projected eta: range whose HIGH bound is pinned at the
// last marker — see taskEtaPresentation's doc comment for the full rationale.
function projectedEtaPresentation(est, eta, nowSec, sourceLabel) {
  const remaining = Math.max(0, Math.floor(eta - nowSec));
  const frac = est.total_rounds > 0 ? est.completed_rounds / est.total_rounds : 0;
  // 1.5× padding while the rate is barely measurable, bare projected
  // remaining once it's trusted; no marker timestamp at/above half →
  // nothing to pin to, keep the point estimate.
  const factor = frac < 0.5 ? 1.5 : 1;
  let highSecs = null;
  if (est.updated_at > 0) {
    highSecs = Math.max(remaining, Math.floor((eta - est.updated_at) * factor));
  } else if (frac < 0.5) {
    highSecs = Math.floor(remaining * 1.5);
  }
  const text = fmtEtaText(remaining, highSecs);
  const head = etaChipHeader(est, sourceLabel, est.completed_rounds, nowSec);
  return { text: text, stale: head.stale, title: head.title };
}

export function taskEtaPresentation(metrics, state, nowSec) {
  const est = metrics?.task_estimate;
  const eta = metrics?.task_completion_eta;
  if (state !== 'working' || !est) return null;
  let sourceLabel = 'agent-reported';
  if (est.source === 'tasks') sourceLabel = 'from task list';
  else if (est.source === 'subagents') sourceLabel = 'from subagents';
  // Explicit null/undefined check before the <= comparison (SonarQube
  // javascript:S1940 wants <= over !(... > ...), but `undefined <= 0` is
  // false while `!(undefined > 0)` is true — a missing completed_rounds
  // must still take the zero-rounds fallback, not fall through to a path
  // that renders "undefined/N rounds").
  if (est.completed_rounds == null || est.completed_rounds <= 0) return zeroRoundsEtaPresentation(est, eta, nowSec, sourceLabel);
  // All rounds reported done but still working: a countdown would claim a
  // precision the data doesn't support (#977). Checked before the !eta guard
  // so it also covers an aggregate with no projection.
  //
  // The eta test is not redundant with the round counts. A subagent aggregate
  // SUMS rounds across children and takes the LATEST child eta, so one child
  // overshooting its own plan (5/2) can push the sum to "done" while a sibling
  // still has real work and a real future eta. Deferring to the daemon's
  // projection keeps that countdown instead of discarding it: for a genuine
  // completion the eta is the marker itself, so `eta <= updated_at` holds.
  const allRoundsDone = est.total_rounds > 0 && est.completed_rounds >= est.total_rounds;
  if (allRoundsDone && (!eta || (est.updated_at > 0 && eta <= est.updated_at))) {
    return wrappingUpEtaPresentation(est, nowSec, sourceLabel);
  }
  if (!eta) return roundsOnlyEtaPresentation(est, nowSec, sourceLabel);
  return projectedEtaPresentation(est, eta, nowSec, sourceLabel);
}

export function shortID(id) { return id ? displaySessionId(id).slice(0, 6) : ''; }

// sessionTitle is the agent's own name for a session (#2210), when it
// reports one.
function sessionTitle(s) {
  return s.metrics?.session_title;
}

// sessionLabel names a session the way its row does (#2210): the agent's own
// session title when it reports one, else the git branch. '' when neither.
export function sessionLabel(s) {
  return sessionTitle(s) || s.git_branch || '';
}

// sessionLabelTooltip is the row label's hover text (#2210): the full title,
// the branch and the session id, so rows on one branch can be told apart. A
// numbers-only session says so, and why.
export function sessionLabelTooltip(s) {
  return [sessionTitle(s), s.git_branch, displaySessionId(s.session_id), numbersOnlyNote(s.numbers_only)].filter(Boolean).join(' · ');
}

// Why a session keeps numbers only (#2372), by the daemon's reason code. The
// tests hold the three clients to snapshots/numbersOnlyNotes.json.
const NUMBERS_ONLY_REASONS = {
  folder: 'its folder is on your numbers-only list',
  parent: 'the session that started it is numbers-only',
  unknown: 'Irrlicht does not know its folder yet',
  settings: 'Irrlicht could not read your numbers-only list',
};

// numbersOnlyNote explains a session without text; '' for an ordinary one. A
// reason this page does not know still says that the session has no text.
export function numbersOnlyNote(reason) {
  if (!reason) return '';
  return Object.hasOwn(NUMBERS_ONLY_REASONS, reason) ? 'Numbers only: ' + NUMBERS_ONLY_REASONS[reason] : 'Numbers only';
}

export function pressureClass(level) {
  if (level === 'critical') return 'critical';
  if (level === 'warning' || level === 'high') return 'high';
  if (level === 'caution' || level === 'medium') return 'medium';
  return '';
}

export function pressureColor(level) {
  if (level === 'critical') return 'var(--pressure-critical)';
  if (level === 'warning' || level === 'high') return 'var(--pressure-high)';
  if (level === 'caution' || level === 'medium') return 'var(--pressure-medium)';
  return 'var(--pressure-low)';
}

export function formatTokens(n) {
  if (n < 1000) return n + '';
  if (n < 1000000) return (n / 1000).toFixed(1) + 'K';
  return (n / 1000000).toFixed(1) + 'M';
}

export function esc(s) {
  if (s == null) return '';
  return String(s).replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replaceAll('"', '&quot;');
}

export function activeSubagentCount(a) {
  if (!a.children) return 0;
  return a.children.filter(c => c.state === 'working' || c.state === 'waiting').length;
}

// Cache-creation regression badge (#813) — short visible text. `tooltip` is
// the daemon's cache_bloat_tooltip: the version-attribution string when it
// could name the regressing upstream version, else '' (no attribution).
// `percent` is cache_bloat_percent — how far the session's median
// cache-creation per turn sits above the project baseline, appended so the
// badge carries a magnitude, not just an up-arrow (issue #946). The longer
// hover explanation is composed daemon-side (cache_bloat_explanation, issue
// #827) and rendered verbatim — see updateCacheBloatRow in irrlicht.js.
export function cacheBloatBadgeText(tooltip, percent) {
  const base = tooltip || 'cache ↑';
  return percent > 0 ? `${base} +${percent}%` : base;
}


// Execution-confidence chip (#737) — what the session row shows, or null when
// it shows nothing. The daemon owns every judgement here: `execution_confidence_low`
// is its verdict against its own threshold (session.ExecutionConfidenceLowThreshold),
// and `execution_confidence_tooltip` is its composed hover text, rendered
// verbatim the way cache_bloat_explanation is (#827). The client deliberately
// compares no number to a threshold, so the two UIs cannot disagree about which
// sessions are low.
//
// Gated on the flag alone, never on the score's truthiness: 0 is the lowest
// score there is, and a `!metrics.execution_confidence` check would hide exactly
// that session. The daemon omits `execution_confidence_low` when it is false, so
// an absent flag and an explicit false both read as "not low".
export function executionConfidenceChip(metrics) {
  if (metrics?.execution_confidence_low !== true) return null;
  const score = metrics.execution_confidence;
  return {
    text: '? ' + (typeof score === 'number' ? String(score) : '—'),
    title: metrics.execution_confidence_tooltip || '',
  };
}
