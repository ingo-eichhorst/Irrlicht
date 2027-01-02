// Quota buckets: a port of the web dashboard's shipped rule
// (platforms/web/quotaChips.js: providerKeyFor, chipModeFor, imminentWindow,
// mergeChipIntoBucket, bucketChips), which itself mirrors the macOS app's
// RateLimitInfo.accountBucketKey / mergeIntoBuckets (SessionState.swift). The
// menu bar, the dashboard and this panel must put the same sessions in the
// same bucket, so this file is held to the web's by quota.parity.test.js,
// which feeds both the same sessions and requires identical buckets.
//
// The web module cannot be imported here: it imports irrlicht.js, which wires
// the DOM at import time, and a hooks module has no DOM. Hence a port.
//
// The one thing deliberately not ported: the per-provider mode preference the
// dashboard keeps in localStorage. The panel has no settings, so it always
// takes the dashboard's `auto` branch, which is also what the dashboard does
// until someone changes that setting.
//
// The rule, as shipped since #2136 and #2009:
//   key = <provider>|<confirmed_account_ref>   when attribution is confirmed
//         <provider>|api_key:<quota_id>        a reading of one API key (#2009)
//         <provider>|unconfirmed               confirmed provider, neither
//         unknown:<adapter>|unconfirmed        no confirmed provider
// and whole snapshots merge into a bucket: subscription beats usage, fresh
// beats stale, then the newest sampled_at wins. `account_binding.ref` is NOT
// the key: neither shipped client reads it, and a panel that did would
// disagree with both (the parity test carries that mutant).

// Mirrors session.AttributionQualityConfirmed
// (core/domain/session/billing_provider.go).
const ATTRIBUTION_QUALITY_CONFIRMED = 'confirmed';

// providerKeyFor mirrors quotaChips.js providerKeyFor: only the daemon's
// confirmed identity names a provider.
export function providerKeyFor(snap) {
  if (!snap) return null;
  if (snap.attribution_quality === ATTRIBUTION_QUALITY_CONFIRMED && snap.provider) {
    return snap.provider;
  }
  return null;
}

// Mirrors session.BalanceScopeAPIKey
// (core/domain/session/balance_coverage.go).
const QUOTA_SCOPE_API_KEY = 'api_key';

// keyQuotaIdFor mirrors quotaChips.js keyQuotaIdFor: the quota id of a snapshot
// that reports on one API key, or ''.
function keyQuotaIdFor(snap) {
  if (snap.quota_scope !== QUOTA_SCOPE_API_KEY || !providerKeyFor(snap)) return '';
  return snap.quota_id || '';
}

// modelGroupRefFor mirrors quotaChips.js modelGroupRefFor: the ref half of the key
// of a snapshot that reports on one model group of a plan
// (session.QuotaScopeModelGroup, core/domain/session/rate_limit.go), or ''.
function modelGroupRefFor(snap) {
  if (snap.quota_scope !== 'model_group' || !snap.quota_id || !providerKeyFor(snap)) return '';
  return 'model_group:' + snap.quota_id;
}

// bucketKeyFor is the key half of bucketChips, split out so the panel can
// find the current session's own bucket with exactly the rule that built it.
export function bucketKeyFor(session, snap) {
  const confirmedProvider = providerKeyFor(snap);
  const providerKey = confirmedProvider || ('unknown:' + (session.adapter || ''));
  const keyQuotaId = keyQuotaIdFor(snap);
  if (keyQuotaId) return { providerKey, accountRef: '', keyQuotaId, key: providerKey + '|api_key:' + keyQuotaId };
  const accountRef = (confirmedProvider && snap.confirmed_account_ref) || '';
  return { providerKey, accountRef, keyQuotaId, key: providerKey + '|' + (modelGroupRefFor(snap) || accountRef || 'unconfirmed') };
}

// hasWindows is the "this snapshot carries quota windows" test that
// quotaChips.js spells out in chipModeFor and bucketChips
// (`Array.isArray(windows) && windows.length > 0`); imminentWindow's first
// guard is its negation.
function hasWindows(snap) {
  return Array.isArray(snap?.windows) && snap.windows.length > 0;
}

// chipModeFor mirrors quotaChips.js chipModeFor's `auto` branch.
function chipModeFor(snap) {
  if (hasWindows(snap)) return 'subscription';
  return snap?.credits || snap?.quota_scope === QUOTA_SCOPE_API_KEY ? 'usage' : 'subscription';
}

// usedPercentOf is a window's used_percent as quotaChips.js reads it,
// `w.used_percent || 0`.
function usedPercentOf(w) {
  return w.used_percent || 0;
}

// imminentWindow mirrors quotaChips.js imminentWindow: the window used the
// most (the first of equals), or null when none is used above 0.
function imminentWindow(snap) {
  if (!hasWindows(snap)) return null;
  let best = null;
  for (const w of snap.windows) best = moreUsedWindow(best, w);
  if (!best || usedPercentOf(best) <= 0) return null;
  return best;
}

// moreUsedWindow is one turn of imminentWindow's loop: `w` takes over from
// `best` only when it is used strictly more; a missing window is passed over.
function moreUsedWindow(best, w) {
  if (!w) return best;
  if (!best || usedPercentOf(w) > usedPercentOf(best)) return w;
  return best;
}

// sampledAtOf is a snapshot's sampled_at as quotaChips.js compares it,
// `snap.sampled_at || 0`.
function sampledAtOf(snap) {
  return snap.sampled_at || 0;
}

// mergeChipIntoBucket mirrors quotaChips.js mergeChipIntoBucket's rule, its
// three branches in the web's order: subscription beats usage, fresh beats
// stale, then the newest sampled_at wins. The web's (snap, s, mode, imm,
// stale) arguments arrive here as one `chip` (chipFor's).
function mergeChipIntoBucket(existing, chip) {
  if (subscriptionBeatsUsage(existing, chip)) {
    existing.mode = 'subscription';
    adoptChip(existing, chip);
    existing.isStale = chip.isStale;
  } else if (freshBeatsStale(existing, chip)) {
    adoptChip(existing, chip);
    existing.isStale = false;
  } else if (newerSampleWins(existing, chip)) {
    adoptChip(existing, chip);
  }
}

// subscriptionBeatsUsage is the web's first branch: a subscription sample
// replaces a usage bucket's, unless it is stale and the bucket's is not.
function subscriptionBeatsUsage(existing, chip) {
  if (existing.mode !== 'usage' || chip.mode !== 'subscription') return false;
  return !chip.isStale || existing.isStale;
}

// freshBeatsStale is the web's second branch: a fresh sample replaces a
// stale one, whatever either was sampled at.
function freshBeatsStale(existing, chip) {
  return existing.isStale && !chip.isStale;
}

// newerSampleWins is the web's third branch: between two equally stale
// samples, the later sampled_at.
function newerSampleWins(existing, chip) {
  return existing.isStale === chip.isStale && sampledAtOf(chip.snapshot) > sampledAtOf(existing.snapshot);
}

// adoptChip is what every branch of mergeChipIntoBucket takes from the chip.
function adoptChip(existing, chip) {
  existing.snapshot = chip.snapshot;
  existing.session = chip.session;
  existing.imminent = chip.imminent;
}

// makeBucketChips builds bucketChips over a key rule. Production uses
// bucketKeyFor; the parity test builds a mutant over a wrong rule and checks
// the parity comparison catches it.
export function makeBucketChips(keyFor) {
  return function bucketChips(sessions, nowMs) {
    const buckets = new Map();
    for (const s of sessions) {
      const chip = chipFor(s, nowMs, keyFor);
      if (chip) addChip(buckets, chip);
    }
    return Array.from(buckets.values()).sort((a, b) => a.key.localeCompare(b.key));
  };
}

export const bucketChips = makeBucketChips(bucketKeyFor);

// chipFor is what one session brings to bucketChips: its rate-limit snapshot
// with that snapshot's bucket key (by `keyFor`), mode, staleness, imminent
// window and the session's cost; or null when it brings nothing (no
// snapshot, or a subscription snapshot with nothing to show).
function chipFor(s, nowMs, keyFor) {
  const snap = s?.metrics?.rate_limit;
  if (!snap) return null;
  const isStale = isStaleSnapshot(snap, nowMs);
  const { providerKey, accountRef, keyQuotaId, key } = keyFor(s, snap);
  const mode = chipModeFor(snap);
  if (isBlankSubscription(snap, mode)) return null;
  return {
    key,
    providerKey,
    accountRef,
    keyQuotaId,
    snapshot: snap,
    session: s,
    imminent: imminentWindow(snap),
    cost: sessionCostOf(s),
    mode,
    isStale,
  };
}

// isStaleSnapshot: any window whose reset is in the past (or zero) makes the
// snapshot stale — Swift's mergeIntoBuckets rule, as the web ports it.
function isStaleSnapshot(snap, nowMs) {
  return Array.isArray(snap.windows) && snap.windows.some(w => w && w.resets_at * 1000 <= nowMs);
}

// isBlankSubscription is the snapshot bucketChips skips (#1995): a
// subscription one with nothing to show, no windows, no credits and no
// retrieval failure.
function isBlankSubscription(snap, mode) {
  if (mode !== 'subscription' || hasWindows(snap)) return false;
  return !snap.credits && !snap.retrieval_failure;
}

// sessionCostOf is the cost a session adds to its bucket's total.
function sessionCostOf(s) {
  return s.metrics?.estimated_cost_usd || 0;
}

// addChip opens the chip's bucket, or merges the chip into the bucket its key
// already has; either way the session's cost counts toward that bucket.
function addChip(buckets, chip) {
  const existing = buckets.get(chip.key);
  if (existing) {
    mergeChipIntoBucket(existing, chip);
    existing.totalCostUSD += chip.cost;
    return;
  }
  buckets.set(chip.key, {
    key: chip.key,
    providerKey: chip.providerKey,
    accountRef: chip.accountRef,
    keyQuotaId: chip.keyQuotaId,
    snapshot: chip.snapshot,
    session: chip.session,
    imminent: chip.imminent,
    totalCostUSD: chip.cost,
    mode: chip.mode,
    isStale: chip.isStale,
  });
}

// selectBucket picks the one bucket the panel shows: the bucket the current
// session's own snapshot lands in, else the most recently sampled bucket.
// `current` is the API session whose session_id equals this Claude Code
// session's id, or undefined when the daemon lists none.
export function selectBucket(buckets, current) {
  if (buckets.length === 0) return null;
  return ownBucket(buckets, current) || newestBucket(buckets);
}

// ownBucket is the bucket the current session's own snapshot lands in, found
// by the rule that built the buckets; undefined when it has no snapshot or
// that bucket is not among them.
function ownBucket(buckets, current) {
  const snap = current?.metrics?.rate_limit;
  if (!snap) return undefined;
  const { key } = bucketKeyFor(current, snap);
  return buckets.find(b => b.key === key);
}

// newestBucket is the bucket sampled last, the first of equals.
function newestBucket(buckets) {
  let newest = buckets[0];
  for (const b of buckets) {
    if (sampledAtOf(b.snapshot) > sampledAtOf(newest.snapshot)) newest = b;
  }
  return newest;
}

// --- presentation, ported from quotaChips.js where the dashboard has one ---

// The window lengths quotaWindowLabel names outright, Codex v1's off-by-one
// 299 and 10079 included.
const NAMED_WINDOW_LABELS = new Map([[299, '5h'], [300, '5h'], [10079, '7d'], [10080, '7d']]);

// quotaWindowLabel mirrors quotaChips.js quotaWindowLabel.
export function quotaWindowLabel(minutes) {
  if (NAMED_WINDOW_LABELS.has(minutes)) return NAMED_WINDOW_LABELS.get(minutes);
  if (minutes >= 1440) return Math.floor(minutes / 1440) + 'd';
  if (minutes >= 60) return Math.floor(minutes / 60) + 'h';
  return minutes + 'm';
}

// paceFor mirrors quotaChips.js paceFor: where usage would sit if paced
// evenly through the window, anchored to now.
function paceFor(w, nowMs) {
  if (!w?.window_minutes || w.window_minutes <= 0) return null;
  if (!w.resets_at || w.resets_at <= 0) return null;
  const windowMs = w.window_minutes * 60 * 1000;
  const startMs = w.resets_at * 1000 - windowMs;
  const pct = ((nowMs - startMs) / windowMs) * 100;
  return Math.min(100, Math.max(0, pct));
}

// barTone mirrors quotaChips.js barColorClass (QuotaBarThreshold in
// SessionListView.swift), answering a tone instead of a CSS class: orange
// from 85 % used whatever the pace; with no pace, by the percent used
// (70 / 50); else by how far usage runs ahead of pace (15 / 5).
export function barTone(used, pace) {
  if (used >= 85) return 'orange';
  if (pace == null) return thresholdTone(used, 70, 50);
  return thresholdTone(used - pace, 15, 5);
}

// thresholdTone is orange from `orangeAt` up, yellow from `yellowAt` up, else
// green.
function thresholdTone(value, orangeAt, yellowAt) {
  if (value >= orangeAt) return 'orange';
  if (value >= yellowAt) return 'yellow';
  return 'green';
}

// formatTimeUntil is adapted from quotaChips.js formatTimeUntil: the clock is
// passed in, and a days branch is added ("3d 4h"), since the panel shows a
// 7d window's reset on one short line where the dashboard's tooltip prints
// "76h 12m". Relative on purpose: the hooks runtime's time zone is not the
// person's to rely on, and "2h 14m" reads the same everywhere.
export function formatTimeUntil(unixSec, nowMs) {
  let s = unixSec - nowMs / 1000;
  if (s < 0) s = 0;
  const d = Math.floor(s / 86400);
  const h = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  if (d > 0) return d + 'd ' + h + 'h';
  if (h > 0) return h + 'h ' + m + 'm';
  return m + 'm';
}

// capitalize upper-cases a word's first character, as quotaChips.js does
// inline for a plan type, a product word and a provider key.
function capitalize(word) {
  return word.charAt(0).toUpperCase() + word.slice(1);
}

// Tier words that are a brand name at the provider that sells the plan, as in
// quotaChips.js: looked up under the CONFIRMED provider only (#2011). Maps, so
// a provider or tier called "constructor" finds nothing.
const BRANDED_TIERS = new Map([
  ['anthropic', new Map([['max', 'Claude Max'], ['pro', 'Claude Pro']])],
  ['openai', new Map([['plus', 'ChatGPT Plus'], ['pro', 'ChatGPT Pro']])],
]);

function brandedTierLabel(snap) {
  return BRANDED_TIERS.get(providerKeyFor(snap))?.get(snap.plan_type) ?? null;
}

// The tier word itself, for a plan with no brand name and no product.
function plainTierLabel(planType) {
  return planType ? capitalize(planType) : null;
}

const PRODUCT_LABELS = {
  claude_team: 'Claude Team',
  claude_max: 'Claude Max',
  claude_pro: 'Claude Pro',
  claude_enterprise: 'Claude Enterprise',
};

function productLabel(product) {
  if (!product) return null;
  if (PRODUCT_LABELS[product]) return PRODUCT_LABELS[product];
  return product.split('_').filter(Boolean).map(capitalize).join(' ');
}

// Providers whose name is not their capitalised key, as in quotaChips.js.
const PROVIDER_NAMES = new Map([
  ['deepseek', 'DeepSeek'], ['kimi', 'Kimi Code'], ['minimax', 'MiniMax'], ['openrouter', 'OpenRouter'],
]);

// bucketTitle mirrors the dashboard's chip heading: tier (the provider's own
// name for the plan, then the product, then the plain tier word, then the
// provider's name) and "…<last 4 of the account>",
// "unconfirmed" (#2095 D2) or "API key #<last 6 of the quota id>" (#2009).
export function bucketTitle(bucket) {
  const tier = brandedTierLabel(bucket.snapshot) ||
    productLabel(bucket.snapshot.product) ||
    plainTierLabel(bucket.snapshot.plan_type) ||
    PROVIDER_NAMES.get(bucket.providerKey) ||
    capitalize(bucket.providerKey);
  return tier + ' · ' + bucketOwner(bucket);
}

function bucketOwner(bucket) {
  if (bucket.keyQuotaId) return 'API key #' + bucket.keyQuotaId.slice(-6);
  return bucket.accountRef ? '…' + bucket.accountRef.slice(-4) : 'unconfirmed';
}

// creditsLine is what an API key has left to spend, worded as quotaChips.js
// usageCreditsLine words it, or '' for a key with no credits object. Every other bucket answers '': the panel has never drawn credits for
// those (#2009 leaves that as it was).
function creditsLine(bucket) {
  const c = bucket.snapshot.credits;
  if (!bucket.keyQuotaId || !c) return '';
  if (c.unlimited === true) return 'Credits: unlimited';
  if (typeof c.balance === 'number' || c.balance_observed === true) {
    return 'Left to spend: ' + withUnit((c.balance || 0).toFixed(2), c.currency);
  }
  return c.has_credits ? 'Credits: available' : 'Credits balance: not reported';
}

// failureNote is the line under a bucket whose last refresh failed, or ''. An
// API key's bucket gets the dashboard's note, because it can show an amount
// next to it. Any other bucket has a note only when it has no bars to draw, as
// before #2009.
function failureNote(bucket) {
  const failure = bucket.snapshot.retrieval_failure;
  if (!failure) return '';
  if (bucket.keyQuotaId) return keyFailureLine(failure);
  return hasWindows(bucket.snapshot) ? '' : 'quota unavailable: ' + failure;
}

// keyFailureLine mirrors what quotaChips.js retrievalFailureLine says for an API
// key: the daemon's failure word sorted into unsupported, denied and failed, in
// that order. "Failed" does not call the amount old, because one of OpenRouter's
// two requests can fail while the other has just answered.
function keyFailureLine(failure) {
  if (/unsupported|not_supported|no_quota/i.test(failure)) {
    return "⚠️ this provider doesn't expose a quota irrlicht can read";
  }
  if (/auth|denied|permission|expired/i.test(failure)) {
    return '⚠️ permission denied (' + failure + ') — reconnect this provider account';
  }
  return '⚠️ last refresh failed (' + failure + ') — this may be out of date or incomplete';
}

// withUnit mirrors quotaChips.js withUnit: the snapshot's own unit, and "$"
// only for USD or a balance with no unit.
function withUnit(amount, currency) {
  if (currency && currency !== 'USD') return amount + ' ' + currency;
  return amount.startsWith('-') ? '-$' + amount.slice(1) : '$' + amount;
}

// How long before the next reset expires its line gets a mark, as in quotaChips.js.
const RESETS_SOON_SECONDS = 48 * 3600;

// resetsView mirrors quotaChips.js resetsView: what there is to say about the
// account's open limit resets (#2380),
// or null when the daemon sent none: that says "unknown", never 0. Which resets are
// still open is the daemon's to decide; it sends the next one to expire first.
// The wording is checked by the `resets` cases of snapshots/quotaBalanceCases.json,
// which the dashboard, macOS's QuotaResets and the Claude Code panel all run.
function resetsView(snap, nowMs) {
  const resets = snap.resets;
  if (!resets || typeof resets.available !== 'number') return null;
  const list = resets.list || [];
  const first = list[0]?.expires_at || 0;
  return { count: resets.available, list, first, soon: first > 0 && first - nowMs / 1000 <= RESETS_SOON_SECONDS };
}

function countedResets(count) {
  return count + (count === 1 ? ' reset' : ' resets');
}

// resetLines are quotaChips.js resetsTooltipLines, which the panel draws as they are:
// it has no chip to hover. A date would need the person's time zone, which the hooks
// runtime does not know (formatTimeUntil), so each says how long it is until then.
function resetLines(view, nowMs) {
  if (!view) return [];
  if (view.count <= 0) return ['No resets open'];
  let head = (view.soon ? '⚠️ ' : '') + countedResets(view.count) + ' open';
  if (view.first > 0) head += (view.count === 1 ? ' · expires in ' : ' · first expires in ') + formatTimeUntil(view.first, nowMs);
  const lines = view.list.map(r => (r.title || 'Reset') +
    (r.expires_at > 0 ? ' · expires in ' + formatTimeUntil(r.expires_at, nowMs) : ' · does not expire'));
  const unlisted = view.count - view.list.length;
  return [head, ...lines, ...(unlisted > 0 ? [unlisted + ' without details'] : [])];
}

// quotaView is what the panel draws for one bucket: a title, one line per
// window (label, percent used, tone, time to reset), what an API key has left,
// the note of a failed refresh, the open limit resets and whether one of them expires
// soon, and whether the sample is stale.
export function quotaView(bucket, nowMs) {
  if (!bucket) return null;
  const windows = (bucket.snapshot.windows || []).filter(Boolean).map(w => windowView(w, nowMs));
  const resets = resetsView(bucket.snapshot, nowMs);
  return {
    title: bucketTitle(bucket),
    windows,
    isStale: bucket.isStale,
    creditsLine: creditsLine(bucket),
    failureNote: failureNote(bucket),
    resetLines: resetLines(resets, nowMs),
    resetsSoon: resets !== null && resets.soon,
  };
}

// windowView is one window's line in quotaView.
function windowView(w, nowMs) {
  // The tone is decided on the raw figure, as the dashboard decides it
  // (buildQuotaRowDOM: barColorClass(w.used_percent || 0, pace)); only the
  // printed percent is rounded. Rounding first would turn 84.6 % at pace 80
  // orange here while the dashboard shows it green.
  const used = usedPercentOf(w);
  return {
    label: quotaWindowLabel(w.window_minutes || 0),
    usedPercent: Math.round(used),
    tone: barTone(used, paceFor(w, nowMs)),
    resetsIn: w.resets_at > 0 ? formatTimeUntil(w.resets_at, nowMs) : '',
  };
}
