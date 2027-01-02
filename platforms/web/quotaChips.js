import {
  agentRegistry, resolvedTheme, cycleUsageTimeframe, usageSpendForChip,
  COST_TIMEFRAMES, currentUsageTimeframe, collectFlatSessions,
} from './irrlicht.js';

// --- Provider quota chips ---
// Port of the macOS overlay's SessionListView.quotaChipView and
// ProviderModePreference (SessionState.swift). Bucketing, mode resolution,
// bar coloring, and tooltip text are meant to mirror the Swift sources so
// opening the popover and the dashboard side-by-side shows identical state
// for the same `/api/v1/sessions` response — but this is a design INTENT,
// not a static guarantee. Two parts are checked, by the cases in
// snapshots/quotaBalanceCases.json that both suites run: an API key's prepaid
// balance, and the note and dimming of a failed retrieval (#2009). Nothing
// else here or in Swift asserts the two agree, so a change to one side's rule
// (chipModeFor's auto-detection here, resolveChipMode's there) can silently diverge from the other, as #1995
// did briefly before both sides were re-aligned on the same windows/credits
// rule. Treat a change to either as a change to both, and grep the other
// side before assuming a rule here has no Swift counterpart.

// localStorage keys are unprefixed to match macOS @AppStorage names —
// not because the storages are shared (UserDefaults and localStorage
// are not), but so the same documentation, screenshots, and mental
// model apply to both surfaces.
const QUOTA_FORECAST_KEY = 'showQuotaForecast';
// Hidden quota accounts (#2163); see hiddenQuotaAccounts below.
const HIDDEN_ACCOUNTS_KEY = 'hiddenQuotaAccounts';

export function showQuotaForecast() {
  // Default ON, mirroring macOS @AppStorage("showQuotaForecast") default.
  const v = localStorage.getItem(QUOTA_FORECAST_KEY);
  return v !== '0' && v !== 'false';
}
export function setShowQuotaForecast(on) {
  // Safari Private mode and storage-disabled contexts throw on
  // setItem — swallow per the project pattern (see persistCollapsedGroups
  // at line ~1099 and the settings save loop).
  try { localStorage.setItem(QUOTA_FORECAST_KEY, on ? '1' : '0'); } catch (e) {
    console.debug('quotaChips: failed to persist showQuotaForecast', e);
  }
}

// Provider-icon registry. Path data is copied from
// ProviderIconRegistry.anthropicSVG / openaiSVG / metaSVG in Swift so both
// surfaces ship the same mark (the Swift strings are multi-line, so the
// match is the path data, not every byte). The meta mark is Simple Icons'
// "meta" path (simple-icons 16.32.0), used for Muse Code's Meta
// subscription (issue #2057). The deepseek and openrouter marks are plain
// initials drawn for Irrlicht (#2009), not those companies' logos; without
// them a prepaid key's chip would carry the agent's icon (Claude Code's, say)
// as if the agent's vendor billed it.
const PROVIDER_ICON_SVG = {
  anthropic: '<svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24"><path d="M14.83 4.5h-3.49l5.83 15h3.5l-5.84-15zM6.49 4.5l-5.83 15h3.57l1.19-3.13h6.09l1.2 3.13h3.57l-5.83-15H6.49zm-.05 8.98l1.99-5.2 1.99 5.2H6.44z" fill="currentColor"/></svg>',
  openai: '<svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24"><path d="M22.28 9.821a5.985 5.985 0 0 0-.515-4.91 6.046 6.046 0 0 0-6.51-2.9A6.065 6.065 0 0 0 4.981 4.18a5.985 5.985 0 0 0-3.998 2.9 6.046 6.046 0 0 0 .743 7.097 5.98 5.98 0 0 0 .51 4.911 6.051 6.051 0 0 0 6.515 2.9A5.985 5.985 0 0 0 13.26 24a6.056 6.056 0 0 0 5.772-4.206 5.99 5.99 0 0 0 3.997-2.9 6.056 6.056 0 0 0-.747-7.073zM13.26 22.43a4.476 4.476 0 0 1-2.876-1.04l.142-.08 4.774-2.758a.795.795 0 0 0 .392-.681v-6.737l2.018 1.168a.071.071 0 0 1 .038.052v5.583a4.504 4.504 0 0 1-4.488 4.493zM3.6 18.304a4.47 4.47 0 0 1-.535-3.014l.142.085 4.778 2.758a.795.795 0 0 0 .787 0l5.832-3.367v2.332a.08.08 0 0 1-.033.062L9.74 19.95a4.5 4.5 0 0 1-6.14-1.646zM2.34 7.896a4.485 4.485 0 0 1 2.366-1.973V11.6a.766.766 0 0 0 .388.676l5.815 3.355-2.02 1.168a.077.077 0 0 1-.062 0l-4.83-2.79A4.504 4.504 0 0 1 2.34 7.872zm16.597 3.855l-5.833-3.387L15.119 7.2a.077.077 0 0 1 .062 0l4.83 2.79a4.5 4.5 0 0 1-.676 8.05v-5.678a.79.79 0 0 0-.398-.66zm2.01-3.023l-.142-.085-4.774-2.782a.776.776 0 0 0-.787 0L9.409 9.23V6.897a.066.066 0 0 1 .028-.061l4.83-2.787a4.5 4.5 0 0 1 6.68 4.66zm-12.64 4.135l-2.02-1.164a.08.08 0 0 1-.038-.057V6.075a4.504 4.504 0 0 1 7.375-3.453l-.142.08L8.704 5.46a.795.795 0 0 0-.392.681v6.737zm1.097-2.365l2.602-1.5 2.607 1.5v2.999l-2.597 1.5-2.607-1.5z" fill="currentColor"/></svg>',
  meta: '<svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24"><path d="M6.915 4.03c-1.968 0-3.683 1.28-4.871 3.113C.704 9.208 0 11.883 0 14.449c0 .706.07 1.369.21 1.973a6.624 6.624 0 0 0 .265.86 5.297 5.297 0 0 0 .371.761c.696 1.159 1.818 1.927 3.593 1.927 1.497 0 2.633-.671 3.965-2.444.76-1.012 1.144-1.626 2.663-4.32l.756-1.339.186-.325c.061.1.121.196.183.3l2.152 3.595c.724 1.21 1.665 2.556 2.47 3.314 1.046.987 1.992 1.22 3.06 1.22 1.075 0 1.876-.355 2.455-.843a3.743 3.743 0 0 0 .81-.973c.542-.939.861-2.127.861-3.745 0-2.72-.681-5.357-2.084-7.45-1.282-1.912-2.957-2.93-4.716-2.93-1.047 0-2.088.467-3.053 1.308-.652.57-1.257 1.29-1.82 2.05-.69-.875-1.335-1.547-1.958-2.056-1.182-.966-2.315-1.303-3.454-1.303zm10.16 2.053c1.147 0 2.188.758 2.992 1.999 1.132 1.748 1.647 4.195 1.647 6.4 0 1.548-.368 2.9-1.839 2.9-.58 0-1.027-.23-1.664-1.004-.496-.601-1.343-1.878-2.832-4.358l-.617-1.028a44.908 44.908 0 0 0-1.255-1.98c.07-.109.141-.224.211-.327 1.12-1.667 2.118-2.602 3.358-2.602zm-10.201.553c1.265 0 2.058.791 2.675 1.446.307.327.737.871 1.234 1.579l-1.02 1.566c-.757 1.163-1.882 3.017-2.837 4.338-1.191 1.649-1.81 1.817-2.486 1.817-.524 0-1.038-.237-1.383-.794-.263-.426-.464-1.13-.464-2.046 0-2.221.63-4.535 1.66-6.088.454-.687.964-1.226 1.533-1.533a2.264 2.264 0 0 1 1.088-.285z" fill="currentColor"/></svg>',
  deepseek: '<svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24"><path d="M2.5 6v12h2.7a6 6 0 0 0 0-12zM21.3 8.2c-.7-1.4-2-2.2-3.7-2.2-2.1 0-3.6 1.2-3.6 3 0 4.2 7.6 2 7.6 6.1 0 1.8-1.6 2.9-3.8 2.9-1.9 0-3.3-.8-4-2.3" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"/></svg>',
  openrouter: '<svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24"><path d="M6.6 6a4.6 6 0 0 0 0 12a4.6 6 0 0 0 0-12zM14.8 18v-12h3.6a3.3 3.3 0 0 1 0 6.6h-3.6m3.3 0 3.5 5.4" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"/></svg>',
};
// Exported for quotaChips.test.js.
export function providerIconHTML(key) { return PROVIDER_ICON_SVG[key] || ''; }

// The only value attribution_quality treats as resolvable evidence —
// mirrors session.AttributionQualityConfirmed
// (core/domain/session/billing_provider.go).
const ATTRIBUTION_QUALITY_CONFIRMED = 'confirmed';

// `adapter` is accepted but unused: kept so the one call site (bucketChips)
// and any external caller (this is exported for testing) don't need to
// change shape. Only the daemon's confirmed identity brands a chip — no
// inference from plan_type or the adapter name (#1977 §9 / #1995).
// `pro`/`max`/`plus` are generic tier names several providers reuse (a
// GitHub Copilot Pro session used to brand as Anthropic because of this),
// and one adapter can run against more than one billing relationship
// (Bedrock/Vertex vs. a Claude Pro OAuth account) that only the daemon can
// tell apart.
export function providerKeyFor(snap, adapter) {
  if (!snap) return null;
  if (snap.attribution_quality === ATTRIBUTION_QUALITY_CONFIRMED && snap.provider) {
    return snap.provider;
  }
  return null;
}

// Tier words that are a brand name at the provider that sells the plan. The
// same words are plan names elsewhere (Copilot Pro and Max, Z.ai's levels), so
// a word is looked up under the CONFIRMED provider only (#2011). Maps, so a
// provider or tier called "constructor" finds nothing.
const BRANDED_TIERS = new Map([
  ['anthropic', new Map([['max', 'Claude Max'], ['pro', 'Claude Pro']])],
  ['openai', new Map([['plus', 'ChatGPT Plus'], ['pro', 'ChatGPT Pro']])],
]);
function brandedTierLabel(snap) {
  return BRANDED_TIERS.get(providerKeyFor(snap))?.get(snap.plan_type) || null;
}

// The tier word itself, for a plan with no brand name and no product.
function plainTierLabel(planType) {
  return planType ? planType.charAt(0).toUpperCase() + planType.slice(1) : null;
}

const PRODUCT_LABELS = {
  claude_team: 'Claude Team',
  claude_max: 'Claude Max',
  claude_pro: 'Claude Pro',
  claude_enterprise: 'Claude Enterprise',
};
// Exported for quotaChips.test.js.
export function productLabel(product) {
  if (!product) return null;
  if (PRODUCT_LABELS[product]) return PRODUCT_LABELS[product];
  return product.split('_').filter(Boolean)
    .map(w => w.charAt(0).toUpperCase() + w.slice(1)).join(' ');
}

// Tier label for a chip: the provider's own name for the plan, then the
// product, then the plain tier word, then the provider's name (the overflow
// and settings fallback). Callers that had no fallback before pass
// `fallback = false`.
function chipTierLabel(chip, fallback) {
  return brandedTierLabel(chip.snapshot)
      || productLabel(chip.snapshot.product)
      || plainTierLabel(chip.snapshot.plan_type)
      || (fallback ? providerFallbackLabel(chip.providerKey) : null);
}
// Providers whose name is not their capitalised key. Mirrors
// RateLimitInfo.providerDisplayName in Swift. A Map, so a key such as
// "constructor" finds nothing.
const PROVIDER_NAMES = new Map([
  ['deepseek', 'DeepSeek'],
  ['kimi', 'Kimi Code'],
  ['minimax', 'MiniMax'],
  ['openrouter', 'OpenRouter'],
]);
// The provider's name, for a chip or row with no tier label: its own spelling
// where PROVIDER_NAMES has one, else the capitalised key.
function providerFallbackLabel(providerKey) {
  return PROVIDER_NAMES.get(providerKey) || providerKey.charAt(0).toUpperCase() + providerKey.slice(1);
}
// "Account …<last 4 of ref>", or "Account unconfirmed" (#2095 D2). A chip for
// one API key names no account: the daemon knows the key, not who owns it
// (#2009).
function accountSuffix(chip) {
  if (chip.keyQuotaId) return keyQuotaLabel(chip.keyQuotaId);
  return chip.accountRef ? 'Account …' + chip.accountRef.slice(-4) : 'Account unconfirmed';
}

// An account in the plan price list (#2369): provider, plan, account. Mirrors
// PlanCost.accountLabel in Swift.
export function planAccountLabel(account) {
  const provider = account.provider === 'openai' ? 'OpenAI' : providerFallbackLabel(account.provider);
  return [provider, productLabel(account.product), accountSuffix({ accountRef: account.account_ref })]
    .filter(Boolean).join(' · ');
}

// --- One bucket per API key (#2009) ---
// Mirrors session.BalanceScopeAPIKey (core/domain/session/balance_coverage.go).
const QUOTA_SCOPE_API_KEY = 'api_key';
// The ref half of such a bucket's key, before the quota id. The hide control
// reads it back: an API key's bucket key does not outlive the daemon.
const KEY_QUOTA_PREFIX = 'api_key:';

// The quota id of a snapshot that reports on one API key, or '' for any other
// snapshot. Only counts under a confirmed provider, like an account ref.
function keyQuotaIdFor(snap) {
  if (snap.quota_scope !== QUOTA_SCOPE_API_KEY || !providerKeyFor(snap)) return '';
  return snap.quota_id || '';
}

// --- One bucket per model group (#2366) ---
// Mirrors session.QuotaScopeModelGroup (core/domain/session/rate_limit.go): a plan
// with separate limits for separate groups of models, such as Antigravity's.
const QUOTA_SCOPE_MODEL_GROUP = 'model_group';
const MODEL_GROUP_PREFIX = 'model_group:';

// The ref half of a bucket key for a snapshot that reports on one model group, or
// '' for any other snapshot. The one plan that has such groups names no account, so
// neither does the key.
function modelGroupRefFor(snap) {
  if (snap.quota_scope !== QUOTA_SCOPE_MODEL_GROUP || !snap.quota_id || !providerKeyFor(snap)) return '';
  return MODEL_GROUP_PREFIX + snap.quota_id;
}

// "API key #<last 6 of the quota id>". The id is the daemon's own salted
// fingerprint, so it is written with a '#' and never as "…abcd": that is how
// a provider's own dashboard masks a key, and these are not its characters.
function keyQuotaLabel(keyQuotaId) {
  return 'API key #' + keyQuotaId.slice(-6);
}

function providerModeStorageKey(providerKey) {
  // Mirrors ProviderModePreference.storageKey(providerKey:) in Swift.
  return 'providerMode_' + providerKey;
}
function providerModePreference(providerKey) {
  const raw = localStorage.getItem(providerModeStorageKey(providerKey)) || '';
  if (raw === 'subscription' || raw === 'usage' || raw === 'auto') return raw;
  return 'auto';
}
function setProviderModePreference(providerKey, mode) {
  try {
    if (mode === 'auto') localStorage.removeItem(providerModeStorageKey(providerKey));
    else localStorage.setItem(providerModeStorageKey(providerKey), mode);
  } catch (e) {
    console.debug('quotaChips: failed to persist provider mode preference', e);
  }
}

// --- Hidden quota accounts (#2163) ---
// Which account buckets the user hid in Settings: their chips are dropped
// from the strip. Only the display is filtered; their sessions keep their
// state and cost. Mirrors HiddenQuotaAccounts in
// platforms/macos/Irrlicht/Models/HiddenQuotaAccounts.swift: the same key
// name and the same JSON shape, `{"<bucket key>": "<tier label when hidden>"}`.
// What is stored is what is HIDDEN, so nothing stored means everything is
// shown. The stores are not shared, so hiding an account here does not hide
// it in the macOS app.

// Bucket key → stored tier label. Missing, unreadable, or not a JSON object
// reads as "nothing hidden". Read-only: nothing on the read path writes
// back, and quota.parity.test.js, which loads the dashboard and so runs this
// read, requires localStorage to stay empty.
// Exported for quotaChips.test.js.
export function hiddenQuotaAccounts() {
  let parsed = null;
  try {
    parsed = JSON.parse(localStorage.getItem(HIDDEN_ACCOUNTS_KEY) || 'null');
  } catch (e) {
    console.debug('quotaChips: unreadable hidden quota accounts', e);
    return {};
  }
  // One test for "a plain object": null, arrays and scalars all fail it.
  if (Object.prototype.toString.call(parsed) !== '[object Object]') return {};
  const hidden = {};
  for (const [key, label] of Object.entries(parsed)) {
    if (key) hidden[key] = typeof label === 'string' ? label : '';
  }
  return hidden;
}
function setHiddenQuotaAccounts(hidden) {
  try {
    // For an API key's bucket the stored id is the snapshot's quota_id: a
    // salted fingerprint the daemon makes at each start (Credential.Ref in
    // core/adapters/outbound/routedkey), never the key or a part of it.
    if (Object.keys(hidden).length === 0) localStorage.removeItem(HIDDEN_ACCOUNTS_KEY);
    else localStorage.setItem(HIDDEN_ACCOUNTS_KEY, JSON.stringify(hidden));
  } catch (e) {
    console.debug('quotaChips: failed to persist hidden quota accounts', e);
  }
}

// The one filter the chip strip applies, AFTER bucketChips. bucketChips
// itself stays the full bucket list: the Settings rows need hidden accounts
// too, and quota.parity.test.js compares it with the Claude Code panel's
// bucketing. Exported for quotaChips.test.js.
export function visibleChips(chips, hidden) {
  return chips.filter((c) => !Object.hasOwn(hidden, c.key));
}

// One Settings row per account: every bucket reporting now, plus every
// hidden account, so a hidden account stays listed (and can be shown again)
// after it stops reporting. Sorted by bucket key so one provider's accounts
// sit together. `chips` must be the unfiltered bucketChips output.
//
// An API key gets no such idle row (#2009): its id changes with every daemon
// start, so after a restart the row could never match a chip again and would
// say "no data" forever.
// Exported for quotaChips.test.js.
export function accountRows(chips, hidden) {
  const rows = new Map();
  for (const c of chips) rows.set(c.key, liveAccountRow(c, hidden));
  for (const [key, stored] of Object.entries(hidden)) {
    if (!rows.has(key) && !isKeyQuotaBucket(key)) rows.set(key, idleHiddenAccountRow(key, stored));
  }
  return Array.from(rows.values()).sort((a, b) => a.key.localeCompare(b.key));
}

function isKeyQuotaBucket(key) {
  return key.slice(key.indexOf('|') + 1).startsWith(KEY_QUOTA_PREFIX);
}

// The hidden map to store after a toggle: an API key's bucket that is not in
// `live` is dropped, because nothing else would ever remove it. So a hidden
// bucket that is idle during a toggle shows its chip again when it next
// reports. `live` holds the chips at the moment of the toggle, not when Settings was drawn, plus the
// row toggled. Exported for quotaBalance.test.js.
export function hiddenBucketsToStore(hidden, live) {
  const keep = new Set(live.map((c) => c.key));
  return Object.fromEntries(Object.entries(hidden).filter(([key]) => keep.has(key) || !isKeyQuotaBucket(key)));
}

function liveAccountRow(chip, hidden) {
  return {
    key: chip.key,
    label: chipTierLabel(chip, true) + ' · ' + accountSuffix(chip),
    tierLabel: chipTierLabel(chip, false) || '',
    hidden: Object.hasOwn(hidden, chip.key),
  };
}

// A hidden account with no live chip, labelled from the tier stored when it
// was hidden, else chipTierLabel's provider fallback.
function idleHiddenAccountRow(key, stored) {
  const parts = bucketKeyParts(key);
  return {
    key,
    label: (stored || providerFallbackLabel(parts.providerKey)) + ' · ' + accountSuffix(parts) + ' — no data',
    tierLabel: stored,
    hidden: true,
  };
}

// The provider key and account ref a bucket key was built from. Split at the
// FIRST '|': the provider half is a provider name or `unknown:<adapter>`, the
// ref half is provider-issued. `unconfirmed` and a model group read back as the
// empty ref, because neither names an account.
// Mirrors HiddenQuotaAccounts.parts(ofBucketKey:) in Swift.
function bucketKeyParts(key) {
  const bar = key.indexOf('|');
  if (bar < 0) return { providerKey: key, accountRef: '' };
  const ref = key.slice(bar + 1);
  return { providerKey: key.slice(0, bar), accountRef: ref === 'unconfirmed' || ref.startsWith(MODEL_GROUP_PREFIX) ? '' : ref };
}

function chipModeFor(snap, providerKey) {
  const pref = providerModePreference(providerKey);
  if (pref === 'subscription') return 'subscription';
  if (pref === 'usage')        return 'usage';
  // Auto: windowed quota data means subscription; a credits balance with
  // no windows means the API-key / usage path. Previously keyed off
  // plan_type — a generic tier-name field with no bearing on which shape
  // a snapshot actually carries — dropped for the same reason
  // providerKeyFor no longer reads it (#1995).
  if (Array.isArray(snap?.windows) && snap.windows.length > 0) return 'subscription';
  if (snap?.credits) return 'usage';
  // An API key is billed by use whether or not its balance is known (#2009).
  if (snap?.quota_scope === QUOTA_SCOPE_API_KEY) return 'usage';
  return 'subscription';
}

function imminentWindow(snap) {
  if (!snap || !Array.isArray(snap.windows) || snap.windows.length === 0) return null;
  let best = null;
  for (const w of snap.windows) {
    if (!w) continue;
    if (!best || (w.used_percent || 0) > (best.used_percent || 0)) best = w;
  }
  if (!best || (best.used_percent || 0) <= 0) return null;
  return best;
}

// Returns where the user *should be* in the window if pacing evenly,
// anchored to now (not sampled_at) — matches macOS quotaPacePercent.
function paceFor(w, nowMs) {
  if (!w?.window_minutes || w.window_minutes <= 0) return null;
  if (!w.resets_at || w.resets_at <= 0) return null;
  const windowMs = w.window_minutes * 60 * 1000;
  const startMs = w.resets_at * 1000 - windowMs;
  const pct = ((nowMs - startMs) / windowMs) * 100;
  return Math.min(100, Math.max(0, pct));
}

// Pace-aware bar color. Thresholds match QuotaBarThreshold in
// SessionListView.swift so the two surfaces flip color in lockstep.
const QUOTA_BAR_THRESHOLDS = {
  absoluteOrange:  85,
  paceDeltaOrange: 15,
  paceDeltaYellow: 5,
  fallbackOrange:  70,
  fallbackYellow:  50,
};
function barColorClass(used, pace) {
  if (used >= QUOTA_BAR_THRESHOLDS.absoluteOrange) return 'quota-bar-fill--orange';
  if (pace == null) {
    if (used >= QUOTA_BAR_THRESHOLDS.fallbackOrange) return 'quota-bar-fill--orange';
    if (used >= QUOTA_BAR_THRESHOLDS.fallbackYellow) return 'quota-bar-fill--yellow';
    return 'quota-bar-fill--green';
  }
  const delta = used - pace;
  if (delta >= QUOTA_BAR_THRESHOLDS.paceDeltaOrange) return 'quota-bar-fill--orange';
  if (delta >= QUOTA_BAR_THRESHOLDS.paceDeltaYellow) return 'quota-bar-fill--yellow';
  return 'quota-bar-fill--green';
}

export function quotaWindowLabel(minutes) {
  // Tolerate Codex v1's 299 / 10079 off-by-one quirk. Codex may report a
  // single weekly window, so derive every label from its supplied duration.
  if (minutes === 299 || minutes === 300) return '5h';
  if (minutes === 10079 || minutes === 10080) return '7d';
  if (minutes >= 1440) return Math.floor(minutes / 1440) + 'd';
  if (minutes >= 60)   return Math.floor(minutes / 60) + 'h';
  return minutes + 'm';
}

export function formatUsageCost(cost) {
  if (!cost || cost <= 0) return '$0';
  if (cost < 0.01) return '<$0.01';
  if (cost >= 100) return '$' + Math.round(cost);
  return '$' + cost.toFixed(2);
}
function formatTimeUntil(unixSec) {
  let s = unixSec - Date.now() / 1000;
  if (s < 0) s = 0;
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  if (h > 0) return h + 'h ' + m + 'm';
  return m + 'm';
}
function formatClockTime(unixSec) {
  return new Date(unixSec * 1000).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
}

// mergeChipIntoBucket folds one more session's snapshot into an existing
// account bucket, applying the subscription-beats-usage / fresh-beats-
// stale / newest-sampled_at-wins precedence (mirrors Swift's mergeIntoBuckets).
function mergeChipIntoBucket(existing, snap, s, mode, imm, stale) {
  // Subscription wins over usage when both are seen (rare — one OAuth
  // account on both paths). Bars are the richer signal, but only when
  // the subscription snap is at least as fresh as the usage snap.
  if (existing.mode === 'usage' && mode === 'subscription' && (!stale || existing.isStale)) {
    existing.mode = 'subscription';
    existing.snapshot = snap;
    existing.session = s;
    existing.imminent = imm;
    existing.isStale = stale;
  } else if (existing.isStale && !stale) {
    // Always prefer fresh over stale, regardless of sampled_at.
    existing.snapshot = snap;
    existing.session = s;
    existing.imminent = imm;
    existing.isStale = false;
  } else if (existing.isStale === stale && (snap.sampled_at || 0) > (existing.snapshot.sampled_at || 0)) {
    existing.snapshot = snap;
    existing.session = s;
    existing.imminent = imm;
  }
}

// Fold session snapshots into one bucket per confirmed account, one per API
// key (#2009) and one per model group of a plan (#2366), plus one
// "Account unconfirmed" bucket per provider for every
// other snapshot whose account is not confirmed (#2136). Rules mirror macOS
// mergeIntoBuckets: subscription beats usage; fresh beats stale; among
// same-staleness snapshots, the highest sampled_at wins. Exported for quotaChips.test.js.
export function bucketChips(sessions, nowMs) {
  const buckets = new Map();
  for (const s of sessions) {
    const snap = s?.metrics?.rate_limit;
    if (!snap) continue;
    // Match Swift's mergeIntoBuckets stale rule exactly: any window
    // whose resets_at is in the past (or zero — Date(0) is 1970, well
    // before now) makes the snapshot stale. An earlier truthy guard
    // on resets_at let resets_at=0 windows slip through as "fresh"
    // here while macOS marked them stale.
    const stale = Array.isArray(snap.windows) && snap.windows.some(w => w && w.resets_at * 1000 <= nowMs);
    const confirmedProvider = providerKeyFor(snap, s.adapter);
    const providerKey = confirmedProvider || ('unknown:' + (s.adapter || ''));
    // An account ref only counts when the provider is confirmed (the ref is
    // meaningless against an inferred provider). Every unconfirmed snapshot of
    // one provider shares that provider's one unconfirmed bucket, so N
    // sessions on one subscription show one chip, not N (#2136, revising
    // #2095's D3, which gave each unconfirmed session a bucket of its own). A
    // confirmed account keeps its own bucket and never merges with it.
    // A reading scoped to one API key is that key's alone: two keys of one
    // provider are two buckets, so one key's balance never stands for a
    // session on another (#2009).
    const keyQuotaId = keyQuotaIdFor(snap);
    const accountRef = (!keyQuotaId && confirmedProvider && snap.confirmed_account_ref) || '';
    const key = providerKey + '|'
      + ((keyQuotaId && KEY_QUOTA_PREFIX + keyQuotaId) || modelGroupRefFor(snap) || accountRef || 'unconfirmed');
    const mode = chipModeFor(snap, providerKey);
    const hasWindows = Array.isArray(snap.windows) && snap.windows.length > 0;
    // A subscription-mode snapshot with nothing to show — no windows, no
    // credits, and no retrieval failure to report — would render as an
    // empty body (icon only, no bars) while hiding the app title. Skip
    // only that case (#1995): a retrieval failure or a credits balance
    // still has something worth saying even with no windows, and hiding
    // either would render the observation-quality signal as one blank
    // chip instead of a distinguishable result (issue #1995 §1.3).
    if (mode === 'subscription' && !hasWindows && !snap.credits && !snap.retrieval_failure) continue;
    const imm = imminentWindow(snap);
    const cost = s.metrics?.estimated_cost_usd || 0;
    const existing = buckets.get(key);
    if (!existing) {
      buckets.set(key, {
        key: key,
        providerKey: providerKey,
        accountRef: accountRef,
        keyQuotaId: keyQuotaId,
        snapshot: snap,
        session: s,
        imminent: imm,
        totalCostUSD: cost,
        mode: mode,
        isStale: stale,
      });
      continue;
    }
    mergeChipIntoBucket(existing, snap, s, mode, imm, stale);
    existing.totalCostUSD += cost;
  }
  return Array.from(buckets.values()).sort((a, b) => a.key.localeCompare(b.key));
}

// subscriptionWindowLine renders one quota window's tooltip line: percent
// used, pace verdict (if computable), and reset countdown.
function subscriptionWindowLine(w, nowMs) {
  const used = Math.round(w.used_percent || 0);
  const label = quotaWindowLabel(w.window_minutes || 0);
  const pace = paceFor(w, nowMs);
  let line = label + ': ' + used + '% used';
  if (pace != null) {
    const delta = used - Math.round(pace);
    let verdict = 'on pace';
    if (delta > 0) verdict = delta + 'pt over pace';
    else if (delta < 0) verdict = (-delta) + 'pt under pace';
    line += ' · ' + verdict;
  }
  if (w.resets_at) line += ' · resets in ' + formatTimeUntil(w.resets_at);
  return line;
}

// subscriptionForecastLine returns the cap-forecast tooltip line, or null
// when there's neither a projected ETA nor any observed usage to reason
// about.
function subscriptionForecastLine(chip) {
  const eta = chip.session?.metrics?.rate_limit_forecast_eta;
  if (eta) return 'Projected cap: ' + formatClockTime(eta);
  if ((chip.snapshot.windows || []).some(w => (w.used_percent || 0) > 0)) {
    return "Forecast: won't hit cap this window";
  }
  return null;
}

// usageCreditsLine returns the credits sub-line for usage-mode chips, or
// null when there's nothing worth reporting. What one API key has left is not
// always a balance: an OpenRouter reading is the tightest of a key limit, a
// budget and the credits. So under that `scope` the line says only that it is
// left to spend, and the chip's product names which of them it is (#2009).
export function usageCreditsLine(c, scope) {
  if (!c) return null;
  if (c.unlimited === true) return 'Credits: unlimited';
  const balance = observedBalance(c);
  if (balance !== null) {
    const name = scope === QUOTA_SCOPE_API_KEY ? 'Left to spend: ' : 'Credits balance: ';
    return name + withUnit(balance.toFixed(2), c.currency);
  }
  if (c.has_credits) return 'Credits: available';
  // A credits object with no figure in it: whoever filled it in named no
  // balance. Only an absent object (null above) has nothing to report (#2009).
  return 'Credits balance: not reported';
}

// The balance a credits object reports, or null when it reports none.
// `balance`'s own `omitempty` on the wire drops a genuine zero exactly like an
// absent value (core/domain/session/rate_limit.go); `balance_observed` is the
// only field that survives the round trip to tell "observed zero" from "never
// observed" (#1995).
function observedBalance(c) {
  if (typeof c.balance === 'number') return c.balance;
  return c.balance_observed === true ? 0 : null;
}

// An amount in the snapshot's own currency or credit unit rather than an
// assumed USD (#1995) — DeepSeek's balance API reports CNY, for example. Only
// USD and an unlabeled/legacy balance (no currency) take the "$".
function withUnit(amount, currency) {
  if (currency && currency !== 'USD') return amount + ' ' + currency;
  return amount.startsWith('-') ? '-$' + amount.slice(1) : '$' + amount;
}

// What the balance is made of, where the provider breaks it down (DeepSeek
// does), or null.
function balanceComponentsLine(c) {
  const parts = [];
  if (typeof c?.granted === 'number') parts.push('granted: ' + withUnit(c.granted.toFixed(2), c.currency));
  if (typeof c?.topped_up === 'number') parts.push('topped up: ' + withUnit(c.topped_up.toFixed(2), c.currency));
  if (parts.length === 0) return null;
  const line = parts.join(' · ');
  return line.charAt(0).toUpperCase() + line.slice(1);
}

// --- The balance as a chip's body (#2009) ---
// Mirrors QuotaBalance in platforms/macos/Irrlicht/Models/QuotaBalance.swift.

// The balance of one API key's chip, or null when the chip keeps the spend
// body: any other scope, and a key whose balance is unlimited or was not
// observed.
function chipBalance(chip) {
  const c = chip.snapshot.credits;
  if (chip.mode !== 'usage' || !chip.keyQuotaId || !c || c.unlimited === true) return null;
  return observedBalance(c);
}

// How many characters one line of the body holds per density. The numbers are
// the macOS header's (QuotaChipDensity.balanceCharacters); the dashboard
// shares them so the two show the same text.
const BALANCE_CHARS = { regular: 18, compact: 18, tight: 11, dense: 5 };

// The two lines of a balance chip: "110.00 CNY" over "left", or, where that
// is too wide (always in the dense tier), the amount over its unit. The amount
// is shortened before it would be cut off, and the unit always has a place.
// null when the chip shows no balance. Exported for quotaBalance.test.js.
export function balanceBodyLines(chip, density) {
  const balance = chipBalance(chip);
  if (balance === null) return null;
  const max = BALANCE_CHARS[density];
  const amount = shortAmount(balance, max);
  const currency = chip.snapshot.credits.currency;
  const headline = withUnit(amount, currency);
  if (density !== 'dense' && headline.length <= max) return [headline, 'left'];
  return [amount, currency || '$'];
}

// `value` in at most `max` characters where one of these forms allows it: to
// the cent, as in the tooltip, then whole units, thousands, millions or
// billions. The shortened forms round down, so they never show more money than
// the cent form does: 199.99 is 199, and a debt of 12.50 is -13.
function shortAmount(value, max) {
  const down = (size) => String(Math.floor(value / size));
  const forms = [value.toFixed(2), down(1)];
  const scale = [[1e9, 'B'], [1e6, 'M'], [1e3, 'K']].find(([size]) => Math.abs(value) >= size);
  if (scale) forms.push((Math.floor(value / (scale[0] / 10)) / 10).toFixed(1) + scale[1], down(scale[0]) + scale[1]);
  return forms.find((f) => f.length <= max) || forms.at(-1);
}

// The selected time frame's "/d" suffix, for a spend figure.
function usageFrameSuffix() {
  return (COST_TIMEFRAMES.find(t => t.key === currentUsageTimeframe) || COST_TIMEFRAMES[0]).suffix;
}

// Classifies a provider-defined retrieval_failure string into the three
// failure-shaped observation-quality results (issue #1995 §1.3): a
// provider auth problem reads as "denied", a provider that has nothing to
// report at all reads as "unsupported", and everything else (network
// blips, a rate-limited retrieval call, etc.) reads as "failed". The
// field is a provider-defined string, not an enum
// (core/domain/session/rate_limit.go), so this is pattern matching rather
// than an exhaustive switch — an unrecognized value still renders as
// "failed" rather than being silently dropped.
//
// An API key's "failed" line does not call the reading old (#2009). OpenRouter
// answers for a key in two requests, so the amount can be fresh while the
// request that might have shown a tighter bound failed.
function retrievalFailureLine(snapshot) {
  const failure = snapshot.retrieval_failure;
  if (!failure) return null;
  if (/unsupported|not_supported|no_quota/i.test(failure)) {
    return "⚠️ this provider doesn't expose a quota irrlicht can read";
  }
  if (/auth|denied|permission|expired/i.test(failure)) {
    return '⚠️ permission denied (' + failure + ') — reconnect this provider account';
  }
  if (snapshot.quota_scope === QUOTA_SCOPE_API_KEY) {
    return '⚠️ last refresh failed (' + failure + ') — this may be out of date or incomplete';
  }
  return '⚠️ retrieval failed (' + failure + ') — showing the last known reading';
}

// The tooltip lines of a usage-mode chip: the spend and the credits line. A
// chip whose body is a balance leads with the balance, and carries the
// windowed spend its body no longer shows. That figure is the daemon's
// per-provider rollup, so it covers every key of the provider.
function usageLines(chip) {
  const spend = formatUsageCost(chip.totalCostUSD) + ' · cumulative spend across active sessions';
  const credits = usageCreditsLine(chip.snapshot.credits, chip.snapshot.quota_scope);
  if (chipBalance(chip) === null) return credits ? [spend, credits] : [spend];
  const components = balanceComponentsLine(chip.snapshot.credits);
  return [
    credits,
    ...(components ? [components] : []),
    spend,
    formatUsageCost(usageSpendForChip(chip)) + usageFrameSuffix()
      + ' · estimated spend on ' + providerFallbackLabel(chip.providerKey) + ', all keys',
  ];
}

// A chip is marked from this long before the next reset expires.
const RESETS_SOON_SECONDS = 48 * 3600;

// resetsView is what there is to say about the account's open limit resets (#2380),
// or null when the daemon sent none: that says "unknown", never 0. Which resets are
// still open is the daemon's to decide; it sends the next one to expire first.
// The wording is checked by the `resets` cases of snapshots/quotaBalanceCases.json,
// which the dashboard, macOS's QuotaResets and the Claude Code panel all run.
function resetsView(snap, nowMs) {
  const resets = snap.resets;
  if (!resets || typeof resets.available !== 'number') return null;
  const list = resets.list || [];
  const first = list[0]?.expires_at || 0;
  const untilFirst = first - nowMs / 1000;
  const soon = first > 0 && untilFirst <= RESETS_SOON_SECONDS;
  // left is "" unless the next one expires soon.
  return { count: resets.available, list, first, left: soon ? formatTimeLeft(untilFirst) : '' };
}

// formatTimeLeft is a short "31h" or "25m": only times of at most 48 hours get here.
function formatTimeLeft(seconds) {
  const s = Math.max(0, seconds);
  return s >= 3600 ? Math.floor(s / 3600) + 'h' : Math.floor(s / 60) + 'm';
}

function countedResets(count) {
  return count + (count === 1 ? ' reset' : ' resets');
}

// The line under a chip's bars, "" for none. The narrow tiers shorten it, so that it
// stays within the narrowest row of bars (#2063).
function resetsChipText(view, density) {
  if (!view || view.count <= 0) return '';
  if (density === 'dense') return view.count + '↻' + (view.left ? ' ' + view.left : '');
  if (!view.left) return countedResets(view.count);
  return countedResets(view.count) + (density === 'tight' ? ' ' + view.left : ' · ' + view.left + ' left');
}

// The tooltip's lines: the count with the next expiry, then each reset.
function resetsTooltipLines(view) {
  if (!view) return [];
  if (view.count <= 0) return ['No resets open'];
  const format = new Intl.DateTimeFormat([], { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' });
  const date = unixSec => format.format(unixSec * 1000);
  let head = (view.left ? '⚠️ ' : '') + countedResets(view.count) + ' open';
  if (view.first > 0) {
    head += (view.count === 1 ? ' · expires ' : ' · first expires ') + date(view.first)
      + (view.left ? ' (' + view.left + ' left)' : '');
  }
  const lines = view.list.map(r => (r.title || 'Reset')
    + (r.expires_at > 0 ? ' · expires ' + date(r.expires_at) : ' · does not expire'));
  const unlisted = view.count - view.list.length;
  return [head, ...lines, ...(unlisted > 0 ? [unlisted + ' without details'] : [])];
}

// Exported for quotaChips.test.js.
export function quotaTooltip(chip, nowMs) {
  const lines = [];
  // An API key has no plan to lead with, so its chip leads with the provider.
  const tier = chipTierLabel(chip, !!chip.keyQuotaId);
  if (tier) lines.push(tier);
  lines.push(accountSuffix(chip) + (chip.keyQuotaId ? " (Irrlicht's own label, not part of the key)" : ''));
  // Same idiom as the stale line below (a one-line ⚠️ note rather than a
  // new visual language, per #1995's "extend the one idiom" design): an
  // unconfirmed identity is shown explicitly instead of silently branding
  // or silently going blank.
  if (chip.providerKey.startsWith('unknown:')) {
    lines.push('⚠️ billing identity not confirmed for this session');
  }
  if (chip.isStale) lines.push('⚠️ snapshot pre-dates current window — waiting for next statusline tick');
  const failureLine = retrievalFailureLine(chip.snapshot);
  if (failureLine) lines.push(failureLine);
  if (chip.mode === 'subscription') {
    for (const w of (chip.snapshot.windows || [])) {
      lines.push(subscriptionWindowLine(w, nowMs));
    }
    const forecast = subscriptionForecastLine(chip);
    if (forecast) lines.push(forecast);
  } else {
    lines.push(...usageLines(chip));
  }
  if (chip.snapshot.reached_type) lines.push('⚠️ rate limit reached: ' + chip.snapshot.reached_type);
  lines.push(...resetsTooltipLines(resetsView(chip.snapshot, nowMs)));
  return lines.join('\n');
}

// True when a chip carries anything worth calling out visually beyond its
// ordinary bars/spend — an unconfirmed identity or a retrieval failure.
// Reuses the exact dimming treatment `.quota-stale` already applies
// (irrlicht.css), rather than inventing a second visual language for the
// four additional observation-quality results (#1995 §1.3).
function needsAttention(chip) {
  return chip.providerKey.startsWith('unknown:') || !!chip.snapshot.retrieval_failure;
}

// Up to this many providers render inline with no overflow pill (#2063).
const MAX_INLINE_QUOTA_CHIPS = 5;
// Chips shown beside the "+N more" pill past MAX_INLINE_QUOTA_CHIPS — one
// fewer, because on macOS five dense chips plus the pill overrun the 380pt
// popover header (QuotaChipLayoutTests.testTheWorstCaseRowFitsTheHeaderBudget).
// The dashboard strip usually has more room. Keeping the same count-based rule
// anyway is a product choice for web/macOS parity (#2063 asks for it), not a
// width requirement; a width-driven tier here would be a separate decision.
const MAX_QUOTA_CHIPS_BESIDE_OVERFLOW = 4;

// The header's visible/overflow split plus the density tier every visible
// chip renders at — a pure function of the provider count, mirrored by
// QuotaChipLayout.forChipCount on macOS (#2063):
//   regular (1)  fixed wide bars + inline reset time
//   compact (2)  fixed bars, reset time only in the tooltip
//   tight   (3)  bars flex down to a floor so the chips share the width
//   dense   (4+) flexible bars, and the 5h/7d window labels drop too
export function quotaChipLayout(count) {
  const n = Math.max(0, Math.trunc(count));
  const visible = n > MAX_INLINE_QUOTA_CHIPS ? MAX_QUOTA_CHIPS_BESIDE_OVERFLOW : n;
  let density = 'dense';
  if (n <= 1) density = 'regular';
  else if (n === 2) density = 'compact';
  else if (n === 3) density = 'tight';
  return { visible, overflow: n - visible, density };
}

function adapterIconHTML(adapterKey) {
  // Adapter SVGs are bytes from the daemon's /api/v1/agents response —
  // not source code we control. Sandbox them through a base64 data-URL
  // <img>, the same pattern the row adapter icon uses (line ~2063), so
  // no inline event handler or <script> can escape into the page.
  // Hardcoded provider icons above are trusted and stay as raw inline
  // SVG (currentColor template-fill is load-bearing for them).
  const branding = adapterKey ? agentRegistry[adapterKey] : null;
  if (!branding) return '';
  const theme = resolvedTheme();
  const svg = (theme === 'dark' ? branding.icon_svg_dark : branding.icon_svg_light)
           || branding.icon_svg_light
           || branding.icon_svg_dark
           || '';
  if (!svg) return '';
  try { return '<img alt="" src="data:image/svg+xml;base64,' + btoa(svg) + '">'; }
  catch (e) { console.debug('quotaChips: failed to encode adapter icon svg', e); return ''; }
}

// `density` is one of quotaChipLayout's tiers. The widths each tier implies
// live in irrlicht.css under .quota-chips--<density>; this only decides which
// parts a row carries. Exported for quotaChips.test.js.
export function buildQuotaRowDOM(w, density, nowMs) {
  const row = document.createElement('span');
  row.className = 'quota-row';

  if (density !== 'dense') {
    const label = document.createElement('span');
    label.className = 'quota-row-label';
    label.textContent = quotaWindowLabel(w.window_minutes || 0);
    row.appendChild(label);
  }

  const used = w.used_percent || 0;
  const pace = paceFor(w, nowMs);
  const bar = document.createElement('span');
  bar.className = 'quota-bar';

  const fill = document.createElement('span');
  fill.className = 'quota-bar-fill ' + barColorClass(used, pace);
  fill.style.width = Math.max(0, Math.min(100, used)).toFixed(2) + '%';
  bar.appendChild(fill);

  if (pace != null) {
    const marker = document.createElement('span');
    marker.className = 'quota-bar-pace';
    marker.style.left = 'calc(' + Math.max(0, Math.min(100, pace)).toFixed(2) + '% - 0.5px)';
    bar.appendChild(marker);
  }
  row.appendChild(bar);

  const pct = document.createElement('span');
  pct.className = 'quota-row-percent';
  pct.textContent = Math.round(used) + '%';
  row.appendChild(pct);

  if (density === 'regular' && w.resets_at) {
    const reset = document.createElement('span');
    reset.className = 'quota-row-reset';
    reset.textContent = 'resets ' + formatClockTime(w.resets_at);
    row.appendChild(reset);
  }
  return row;
}

// Generic fallback glyph for a provider with no bundled icon and an
// adapter with no icon of its own (issue #1995 §1.4) — a plain circle
// rather than leaving the chip's icon slot empty.
const GENERIC_PROVIDER_ICON_SVG =
  '<svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24">'
  + '<circle cx="12" cy="12" r="9" fill="none" stroke="currentColor" stroke-width="2"/>'
  + '</svg>';

// Fills a usage-mode chip's body: a headline and, unless there is none, a
// quieter second line.
function appendUsageLines(body, headline, sublabel) {
  const head = document.createElement('span');
  head.className = 'quota-usage-headline';
  head.textContent = headline;
  body.appendChild(head);
  if (!sublabel) return;
  const sub = document.createElement('span');
  sub.className = 'quota-usage-sublabel';
  sub.textContent = sublabel;
  body.appendChild(sub);
}

// Adds the open limit resets to a chip's body (#2380), marked when the next one
// expires soon.
function appendResetsLine(body, view, density) {
  const text = resetsChipText(view, density);
  if (!text) return;
  const line = document.createElement('span');
  line.className = 'quota-resets' + (view.left ? ' quota-resets--soon' : '');
  line.textContent = text;
  body.appendChild(line);
}

// Exported for quotaBalance.test.js.
export function buildQuotaChipDOM(chip, density, nowMs) {
  const balance = balanceBodyLines(chip, density);
  const root = document.createElement('div');
  root.className = 'quota-chip'
    + (balance ? ' quota-chip--balance' : '')
    + (chip.isStale ? ' quota-stale' : '')
    + (needsAttention(chip) ? ' quota-chip--attention' : '');
  root.title = quotaTooltip(chip, nowMs);

  const icon = document.createElement('span');
  icon.className = 'quota-chip-icon';
  const svg = providerIconHTML(chip.providerKey)
            || adapterIconHTML(chip.session?.adapter)
            || GENERIC_PROVIDER_ICON_SVG;
  icon.innerHTML = svg;
  root.appendChild(icon);

  const body = document.createElement('span');
  body.className = 'quota-chip-body';
  if (chip.mode === 'subscription') {
    for (const w of (chip.snapshot.windows || [])) {
      body.appendChild(buildQuotaRowDOM(w, density, nowMs));
    }
  } else if (balance) {
    // One key's prepaid balance, in its own unit (#2009). No click: the time
    // frame has nothing to do with what is left.
    appendUsageLines(body, ...balance);
  } else {
    // Windowed per-provider spend for the selected timeframe, click-to-
    // cycle — mirrors the project-group cost text and the macOS usage
    // chip (#386). $0/<frame> is honest for a windowed zero, so there's
    // no separate em-dash zero-state.
    // The dense tier shows the headline only (#2063), like macOS.
    appendUsageLines(body, formatUsageCost(usageSpendForChip(chip)) + usageFrameSuffix(),
      density === 'dense' ? '' : 'spend');
    body.style.cursor = 'pointer';
    body.title = 'Click to cycle time frame (day → week → month → year)';
    body.addEventListener('click', (e) => { e.stopPropagation(); cycleUsageTimeframe(); });
  }
  appendResetsLine(body, resetsView(chip.snapshot, nowMs), density);
  root.appendChild(body);
  return root;
}

// Exported for quotaChips.test.js.
export function buildOverflowChipDOM(hidden, nowMs) {
  const pill = document.createElement('span');
  pill.className = 'quota-overflow';
  pill.textContent = '+' + hidden.length + ' more';
  pill.title = hidden.map(h => {
    const resets = resetsChipText(resetsView(h.snapshot, nowMs), 'regular');
    return overflowLine(h) + (resets ? ' · ' + resets : '');
  }).join('\n');
  return pill;
}

// What the pill's tooltip says about one hidden chip.
function overflowLine(h) {
  const label = chipTierLabel(h, true) + ' · ' + accountSuffix(h);
  if (h.mode === 'subscription') {
    const imm = h.imminent;
    return imm ? (label + ': ' + Math.round(imm.used_percent || 0) + '%') : label;
  }
  const balance = chipBalance(h);
  if (balance !== null) return label + ': ' + withUnit(balance.toFixed(2), h.snapshot.credits.currency);
  return label + ': ' + formatUsageCost(usageSpendForChip(h)) + usageFrameSuffix();
}

// Puts `quota-chips--<density>` on #quota-chips, plus `quota-chips--flex` for
// the two tiers whose bars flex — the only thing that makes the per-tier CSS
// in irrlicht.css apply. `null` clears them. Exported for quotaChips.test.js.
export function applyStripDensity(host, density) {
  for (const c of Array.from(host.classList)) {
    if (c.startsWith('quota-chips--')) host.classList.remove(c);
  }
  if (!density) return;
  host.classList.add('quota-chips--' + density);
  if (density === 'tight' || density === 'dense') host.classList.add('quota-chips--flex');
}

export function renderHeaderTitle() {
  const host = document.getElementById('quota-chips');
  const header = document.querySelector('header');
  if (!host || !header) return;
  // Error-boundary: a malformed snapshot or a localStorage failure
  // inside any helper would otherwise unwind out of render() and skip
  // the rest of the surrounding render pass. Fail soft: clear the chip
  // strip, log to console, and leave the version line visible.
  try {
    host.innerHTML = '';
    applyStripDensity(host, null);
    if (!showQuotaForecast()) {
      header.classList.remove('has-quota-chips');
      return;
    }
    const nowMs = Date.now();
    // Filtered before the layout, so a hidden account takes no slot and
    // does not count toward the density tier or the overflow pill.
    const chips = visibleChips(bucketChips(collectFlatSessions(), nowMs), hiddenQuotaAccounts());
    if (chips.length === 0) {
      header.classList.remove('has-quota-chips');
      return;
    }
    const layout = quotaChipLayout(chips.length);
    const visible = chips.slice(0, layout.visible);
    const hidden = chips.slice(layout.visible);
    applyStripDensity(host, layout.density);
    for (const c of visible) host.appendChild(buildQuotaChipDOM(c, layout.density, nowMs));
    if (hidden.length > 0) host.appendChild(buildOverflowChipDOM(hidden, nowMs));
    header.classList.add('has-quota-chips');
  } catch (e) {
    console.error('quota chip render failed:', e);
    host.innerHTML = '';
    header.classList.remove('has-quota-chips');
  }
}

// One settings row per provider: the mode preference is keyed by the bare
// provider, so account buckets of one provider share a row. Chips arrive
// sorted by bucket key, so the first chip per provider is deterministic.
// Exported for quotaChips.test.js.
export function providerRowChips(chips) {
  const seen = new Set();
  return chips.filter(c => !seen.has(c.providerKey) && seen.add(c.providerKey));
}

// Per-provider mode selectors in the settings modal. Populated whenever
// settings opens with the providers we've actually observed in the
// current session list — same set the chip strip would render. If
// we've never seen a rate_limit snapshot, the section explains why.
export function refreshProviderSettings() {
  const host = document.getElementById('settings-providers');
  if (!host) return;
  host.innerHTML = '';
  const chips = bucketChips(collectFlatSessions(), Date.now());
  if (chips.length === 0) {
    const empty = document.createElement('div');
    empty.className = 'provider-empty';
    empty.textContent = 'No provider quota data observed yet.';
    host.appendChild(empty);
  }
  for (const c of providerRowChips(chips)) {
    const row = document.createElement('div');
    row.className = 'provider-row';

    const name = document.createElement('span');
    name.className = 'provider-name';
    const iconSvg = providerIconHTML(c.providerKey) || adapterIconHTML(c.session?.adapter) || GENERIC_PROVIDER_ICON_SVG;
    const iconSpan = document.createElement('span');
    iconSpan.innerHTML = iconSvg;
    name.appendChild(iconSpan);
    const labelText = document.createElement('span');
    labelText.textContent = chipTierLabel(c, true);
    name.appendChild(labelText);
    row.appendChild(name);

    const sel = document.createElement('select');
    for (const opt of [['auto','Auto'], ['subscription','Subscription'], ['usage','Usage']]) {
      const o = document.createElement('option');
      o.value = opt[0];
      o.textContent = opt[1];
      sel.appendChild(o);
    }
    sel.value = providerModePreference(c.providerKey);
    sel.addEventListener('change', function() {
      setProviderModePreference(c.providerKey, this.value);
      renderHeaderTitle();
    });
    row.appendChild(sel);
    host.appendChild(row);
  }
  // Rendered even with no live chip: a hidden account that stopped
  // reporting must stay listed, or it could never be shown again.
  appendAccountRows(host, accountRows(chips, hiddenQuotaAccounts()));
}

// The per-account show/hide toggles (#2163), below the provider rows. A
// `<label>` around the checkbox so the settings modal's switch styling
// applies. A toggle persists, then re-renders the chip strip and these rows,
// so the change shows without a reload.
function appendAccountRows(host, rows) {
  if (rows.length === 0) return;
  const heading = document.createElement('div');
  heading.className = 'provider-accounts-heading';
  heading.textContent = 'Quota accounts — turn one off to hide its chip; its sessions are still monitored.'
    + (rows.some(r => isKeyQuotaBucket(r.key)) ? ' A hidden API key shows again after the Irrlicht daemon restarts.' : '');
  host.appendChild(heading);
  for (const r of rows) {
    const label = document.createElement('label');
    const box = document.createElement('input');
    box.type = 'checkbox';
    box.checked = !r.hidden;
    box.dataset.quotaAccount = r.key;
    const text = document.createElement('span');
    text.className = 'settings-label-text';
    const title = document.createElement('span');
    title.className = 'settings-title';
    title.textContent = r.label;
    text.appendChild(title);
    label.appendChild(box);
    label.appendChild(text);
    box.addEventListener('change', function() {
      const hidden = hiddenQuotaAccounts();
      if (this.checked) delete hidden[r.key];
      else hidden[r.key] = r.tierLabel;
      setHiddenQuotaAccounts(hiddenBucketsToStore(hidden, [...bucketChips(collectFlatSessions(), Date.now()), r]));
      renderHeaderTitle();
      refreshProviderSettings();
    });
    host.appendChild(label);
  }
}
