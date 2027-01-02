// @vitest-environment jsdom
//
// Parity: lib/quota.js must bucket sessions exactly as the dashboard's shipped
// bucketChips does (platforms/web/quotaChips.js), so the panel, the dashboard
// and the menu bar (which the dashboard mirrors) show the same quota for the
// same /api/v1/sessions answer.
//
// The dashboard's module is imported as it ships. Its import graph
// (quotaChips.js → irrlicht.js) wires the dashboard's DOM at load, so this one
// file runs under jsdom and loads the dashboard's own test scaffold first —
// the same file platforms/web's suite uses, imported rather than copied so it
// cannot go stale beside it. ES modules evaluate in import order, so the
// scaffold is in place before quotaChips.js loads.
//
// irrlicht.js is imported before quotaChips.js on purpose: the two import
// each other, and the page loads irrlicht.js as its entry. Entered from
// quotaChips.js instead, irrlicht.js's first render runs while quotaChips.js
// is still uninitialised and logs "quota chip render failed: ReferenceError:
// Cannot access 'QUOTA_FORECAST_KEY' before initialization" (seen on a run
// entered that way). Production's order makes the load quiet and the same
// every run.
import '../../web/vitest.setup.js';
import '../../web/irrlicht.js';
import {
  accountRows as webAccountRows, bucketChips as webBucketChips, buildQuotaRowDOM, productLabel as webProductLabel,
  quotaTooltip as webTooltip,
} from '../../web/quotaChips.js';
import balanceTable from '../../web/snapshots/quotaBalanceCases.json';

import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { isDeepStrictEqual } from 'node:util';
import { describe, expect, test } from 'vitest';
import { bucketChips, bucketKeyFor, bucketTitle, makeBucketChips, providerKeyFor, quotaView, selectBucket } from './quota.js';

const NOW_MS = 1_900_000_000_000;
const NOW_S = NOW_MS / 1000;
const FRESH = NOW_S + 3600; // resets in an hour
const PAST = NOW_S - 60; // reset a minute ago: stale

let seq = 0;
function session({ adapter = 'claude-code', binding, cost, ...rl }) {
  seq += 1;
  const s = {
    session_id: 'sess-parity-' + String(seq).padStart(4, '0'),
    state: 'ready',
    adapter,
    metrics: { rate_limit: rl },
  };
  if (cost !== undefined) s.metrics.estimated_cost_usd = cost;
  if (binding !== undefined) s.account_binding = { decided: true, ref: binding };
  return s;
}
const windows = (used, resetsAt) => [
  { used_percent: used, window_minutes: 300, resets_at: resetsAt },
  { used_percent: used / 2, window_minutes: 10080, resets_at: resetsAt + 86400 },
];

// Every fixture is synthetic. The account_binding refs deliberately DISAGREE
// with confirmed_account_ref: a rule keyed on the binding must land these
// sessions in different buckets than the shipped rule does, or the mutant
// below could pass for the real thing.
const FIXTURES = {
  'two confirmed accounts on one provider': [
    session({ provider: 'anthropic', attribution_quality: 'confirmed', confirmed_account_ref: 'acct-test-aaaa', windows: windows(10, FRESH), sampled_at: NOW_S - 100, binding: 'bind-shared', cost: 1 }),
    session({ provider: 'anthropic', attribution_quality: 'confirmed', confirmed_account_ref: 'acct-test-bbbb', windows: windows(60, FRESH), sampled_at: NOW_S - 50, binding: 'bind-shared', cost: 2 }),
    session({ provider: 'anthropic', attribution_quality: 'confirmed', confirmed_account_ref: 'acct-test-aaaa', windows: windows(12, FRESH), sampled_at: NOW_S - 10, binding: 'bind-shared', cost: 4 }),
  ],
  'several unconfirmed sessions on one provider': [
    session({ provider: 'anthropic', attribution_quality: 'inferred', windows: windows(20, FRESH), sampled_at: NOW_S - 300, binding: 'bind-one' }),
    session({ provider: 'anthropic', attribution_quality: 'inferred', windows: windows(25, FRESH), sampled_at: NOW_S - 200, binding: 'bind-two' }),
    session({ provider: 'anthropic', windows: windows(30, FRESH), sampled_at: NOW_S - 100, binding: 'bind-three' }),
  ],
  'an unconfirmed provider': [
    session({ adapter: 'pi', windows: windows(5, FRESH), sampled_at: NOW_S - 30, binding: 'bind-pi-1' }),
    session({ adapter: 'pi', windows: windows(7, FRESH), sampled_at: NOW_S - 20, binding: 'bind-pi-2' }),
    session({ adapter: '', windows: windows(9, FRESH), sampled_at: NOW_S - 10 }),
  ],
  'stale versus fresh': [
    session({ provider: 'openai', attribution_quality: 'confirmed', confirmed_account_ref: 'acct-test-cccc', windows: windows(90, PAST), sampled_at: NOW_S - 5, binding: 'bind-c1' }),
    session({ provider: 'openai', attribution_quality: 'confirmed', confirmed_account_ref: 'acct-test-cccc', windows: windows(30, FRESH), sampled_at: NOW_S - 500, binding: 'bind-c2' }),
    session({ provider: 'openai', attribution_quality: 'confirmed', confirmed_account_ref: 'acct-test-dddd', windows: [{ used_percent: 1, window_minutes: 300, resets_at: 0 }], sampled_at: NOW_S - 1, binding: 'bind-d' }),
  ],
  'subscription beats usage': [
    session({ provider: 'deepseek', attribution_quality: 'confirmed', confirmed_account_ref: 'acct-test-eeee', windows: [], credits: { has_credits: true, balance: 3, currency: 'CNY' }, sampled_at: NOW_S - 1, binding: 'bind-e' }),
    session({ provider: 'deepseek', attribution_quality: 'confirmed', confirmed_account_ref: 'acct-test-eeee', windows: windows(40, FRESH), sampled_at: NOW_S - 400, binding: 'bind-e' }),
  ],
  'snapshots with nothing to show, and a retrieval failure': [
    session({ provider: 'anthropic', attribution_quality: 'confirmed', confirmed_account_ref: 'acct-test-ffff', windows: [], sampled_at: NOW_S - 1 }),
    session({ provider: 'anthropic', attribution_quality: 'confirmed', confirmed_account_ref: 'acct-test-gggg', windows: [], retrieval_failure: 'http 429', sampled_at: NOW_S - 1 }),
    session({ provider: 'anthropic', attribution_quality: 'confirmed', windows: windows(3, FRESH), sampled_at: NOW_S - 2 }),
  ],
};
// The prepaid balance cases the dashboard's and the macOS app's suites read
// too (#2009).
const balanceSessions = c => c.readings.map(r => session({ adapter: r.adapter, cost: r.cost, ...r.rate_limit }));
for (const c of balanceTable.cases) FIXTURES['balance: ' + c.name] = balanceSessions(c);
FIXTURES['everything at once'] = Object.values(FIXTURES).flat();

// parityDiff names every fixture where `impl` buckets differently from the
// dashboard: deep, strict equality over the whole bucket list (keys, chosen
// snapshot and session, mode, staleness, summed cost, order).
function parityDiff(impl) {
  return Object.entries(FIXTURES)
    .filter(([, sessions]) => !isDeepStrictEqual(impl(sessions, NOW_MS), webBucketChips(sessions, NOW_MS)))
    .map(([name]) => name);
}

describe('lib/quota.js buckets exactly as the dashboard does', () => {
  test('the dashboard module loaded and buckets the fixtures (positive control)', () => {
    // An import that silently resolved to something else, or a fixture the
    // dashboard drops entirely, would make "equal" vacuous: both empty.
    expect(typeof webBucketChips).toBe('function');
    for (const sessions of Object.values(FIXTURES)) {
      expect(webBucketChips(sessions, NOW_MS).length).toBeGreaterThan(0);
    }
    // The dashboard reads a per-provider mode preference from localStorage;
    // the panel always takes `auto`. Parity holds only while nothing is set.
    expect(localStorage.length).toBe(0);
  });

  test('every fixture: identical buckets', () => {
    expect(parityDiff(bucketChips)).toEqual([]);
  });

  test('the rule the fixtures exercise is the #2136 one', () => {
    const keys = sessions => bucketChips(sessions, NOW_MS).map(b => b.key);
    expect(keys(FIXTURES['two confirmed accounts on one provider']))
      .toEqual(['anthropic|acct-test-aaaa', 'anthropic|acct-test-bbbb']);
    expect(keys(FIXTURES['several unconfirmed sessions on one provider']))
      .toEqual(['unknown:claude-code|unconfirmed']);
    expect(keys(FIXTURES['an unconfirmed provider']))
      .toEqual(['unknown:|unconfirmed', 'unknown:pi|unconfirmed']);
  });

  // The committed mutation, in the in-language idiom of
  // platforms/web/irrlicht.history.autonomy.backfill.test.js: the rule the
  // issue first proposed, keying a bucket on account_binding.ref. The parity
  // check above must catch it, or its green says nothing about the key.
  test('a port keyed on account_binding.ref fails the parity check', () => {
    const keyOnBindingRef = (s, snap) => {
      const providerKey = providerKeyFor(snap) || ('unknown:' + (s.adapter || ''));
      const accountRef = s.account_binding?.ref || '';
      return { providerKey, accountRef, keyQuotaId: '', key: providerKey + '|' + (accountRef || 'unconfirmed') };
    };
    const diff = parityDiff(makeBucketChips(keyOnBindingRef));
    expect(diff).toContain('two confirmed accounts on one provider');
    expect(diff).toContain('several unconfirmed sessions on one provider');
    expect(diff).toContain('everything at once');
  });

  // The rule before #2009: two API keys of one provider in one bucket.
  test('a port that leaves the quota id out of the key fails the parity check', () => {
    const withoutQuotaId = (s, snap) => bucketKeyFor(s, { ...snap, quota_id: undefined });
    const diff = parityDiff(makeBucketChips(withoutQuotaId));
    expect(diff).toContain('balance: two keys of one provider');
    expect(diff).not.toContain('two confirmed accounts on one provider');
  });
});

// The panel draws an API key's bucket as a title and one line, so those are
// held to the dashboard's Settings label and to the credits line in its
// tooltip, for every case of the shared table.
describe("an API key's bucket reads as the dashboard's (#2009)", () => {
  // The lines of the dashboard's tooltip the panel has a line for.
  const webLine = (chip, wanted) => webTooltip(chip, NOW_MS).split('\n').find(l => wanted.test(l)) ?? '';
  const webCreditsLine = chip => webLine(chip, /^(Credits|Left to spend)/);

  test('the table reached this suite', () => {
    expect(balanceTable.cases.length).toBeGreaterThanOrEqual(8);
  });

  for (const c of balanceTable.cases.filter(c => c.chips.every(w => w.label))) {
    test(c.name, () => {
      const sessions = balanceSessions(c);
      const web = webBucketChips(sessions, NOW_MS);
      const views = bucketChips(sessions, NOW_MS).map(b => quotaView(b, NOW_MS));
      expect(views.map(v => v.title)).toEqual(webAccountRows(web, {}).map(r => r.label));
      expect(views.map(v => v.creditsLine)).toEqual(web.map(webCreditsLine));
      expect(views.map(v => v.failureNote)).toEqual(web.map(chip => webLine(chip, /^⚠️/)));
      expect(views.map(v => v.windows)).toEqual(web.map(() => []));
    });
  }

  for (const { retrieval_failure, key_line } of balanceTable.failures) {
    test('a failed retrieval: ' + retrieval_failure, () => {
      const [reading] = balanceSessions(balanceTable.cases.find(c => c.name === 'CNY with components'));
      reading.metrics.rate_limit.retrieval_failure = retrieval_failure;
      const view = quotaView(bucketChips([reading], NOW_MS)[0], NOW_MS);
      expect(view.failureNote).toBe(key_line);
      expect(view.creditsLine).toBe('Left to spend: 110.00 CNY');
    });
  }

  // The committed mutation: lib/quota.js with the dashboard's older words put
  // back for a key. The table has to notice, in a fresh reading as in an old one.
  test('a note that calls the amount old again is not the table\'s', () => {
    const source = readFileSync(join(import.meta.dirname, 'quota.js'), 'utf8');
    const now = "'⚠️ last refresh failed (' + failure + ') — this may be out of date or incomplete'";
    const before = "'⚠️ retrieval failed (' + failure + ') — showing the last known reading'";
    if (source.split(now).length !== 2 || /^import\b/m.test(source)) throw new Error('stale mutation: lib/quota.js changed shape');
    const notes = text => {
      const load = new Function(text.replace(/^export /gm, '') + '\nreturn { bucketChips, quotaView };');
      const impl = load();
      return balanceTable.cases.filter(c => c.readings[0].rate_limit.retrieval_failure === 'http_status')
        .map(c => impl.quotaView(impl.bucketChips(balanceSessions(c), NOW_MS)[0], NOW_MS).failureNote);
    };
    const { key_line, line } = balanceTable.failures.find(f => f.retrieval_failure === 'http_status');
    expect(notes(source)).toEqual([key_line, key_line]); // positive control
    expect(notes(source.replace(now, () => before))).toEqual([line, line]);
    expect(line).not.toBe(key_line);
  });

  test('LOCK: every other bucket keeps its note, and has none beside its bars', () => {
    const note = rate_limit => quotaView(bucketChips([session(rate_limit)], NOW_MS)[0], NOW_MS).failureNote;
    const reading = { provider: 'anthropic', attribution_quality: 'confirmed', sampled_at: NOW_S, retrieval_failure: 'http 429' };
    expect(note({ ...reading, windows: [] })).toBe('quota unavailable: http 429');
    expect(note({ ...reading, windows: windows(3, FRESH) })).toBe('');
    expect(note({ ...reading, windows: windows(3, FRESH), retrieval_failure: undefined })).toBe('');
  });

  test('LOCK: Codex credits draw nothing in the panel, as before', () => {
    const c = balanceTable.cases.find(x => x.name.startsWith('lock: Codex credits'));
    expect(bucketChips(balanceSessions(c), NOW_MS).map(b => quotaView(b, NOW_MS).creditsLine)).toEqual(['']);
  });
});

// The open limit resets (#2380), held to the same cases as the dashboard and macOS.
describe('the open limit resets are the ones every client shows', () => {
  const { now, cases } = balanceTable.resets;
  const viewOf = resets => quotaView(bucketChips([session({
    adapter: 'codex', provider: 'openai', attribution_quality: 'confirmed', confirmed_account_ref: 'acct-1234abcd',
    sampled_at: now, windows: windows(3, FRESH), ...(resets ? { resets } : {}),
  })], now * 1000)[0], now * 1000);
  // The panel's "in 3d 4h" where the table has a date.
  const until = (_, at) => {
    const s = Math.max(0, at - now);
    const [d, h, m] = [Math.floor(s / 86400), Math.floor(s / 3600) % 24, Math.floor(s / 60) % 60];
    return 'in ' + (d ? `${d}d ${h}h` : h ? `${h}h ${m}m` : `${m}m`);
  };

  test('the table is not empty', () => expect(cases.length).toBeGreaterThanOrEqual(10));

  for (const c of cases) {
    test(c.name, () => {
      const { resetLines, resetsSoon } = viewOf(c.resets);
      expect(resetLines).toEqual(c.lines.map(l => l.replace(/\{(?:at|first):(\d+)\}/g, until)));
      expect(resetsSoon).toBe(c.left !== null);
    });
  }

  test('LOCK: the bars and notes are the same with and without them', () => {
    const { resetLines, resetsSoon, ...rest } = viewOf(cases.find(c => c.name === '48 hours').resets);
    const { resetLines: none, resetsSoon: never, ...before } = viewOf(undefined);
    expect([resetLines.length, resetsSoon, none, never]).toEqual([2, true, [], false]);
    expect(rest).toEqual(before);
  });
});

describe('selectBucket', () => {
  const sessions = FIXTURES['two confirmed accounts on one provider'];
  const buckets = bucketChips(sessions, NOW_MS);

  test("shows the current session's own account bucket, even when another is newer", () => {
    expect(selectBucket(buckets, sessions[0]).key).toBe('anthropic|acct-test-aaaa');
    expect(selectBucket(buckets, sessions[1]).key).toBe('anthropic|acct-test-bbbb');
  });

  test('falls back to the most recently sampled bucket without a current session', () => {
    // acct-test-aaaa's newest snapshot (NOW-10) is newer than bbbb's (NOW-50).
    expect(selectBucket(buckets, undefined).key).toBe('anthropic|acct-test-aaaa');
  });

  test('falls back too when the current session has no sample of its own', () => {
    expect(selectBucket(buckets, { session_id: 'x', adapter: 'pi', metrics: {} }).key).toBe('anthropic|acct-test-aaaa');
  });

  test('nothing to show', () => {
    expect(selectBucket([], undefined)).toBe(null);
  });
});

// Red-first for the review finding that the panel coloured a bar from the
// ROUNDED percent while the dashboard colours it from the raw one
// (buildQuotaRowDOM: `barColorClass(w.used_percent || 0, pace)`): 84.6 % used
// an hour before a 5h reset (pace 80) is green on the dashboard and was orange
// here. The dashboard's own row builder is the reference, read off the class
// it puts on the bar's fill.
describe("a window's bar tone is the dashboard's", () => {
  const webTone = w => {
    const fill = buildQuotaRowDOM(w, 'normal', NOW_MS).querySelector('.quota-bar-fill');
    const m = /quota-bar-fill--(\w+)/.exec(fill?.className || '');
    if (!m) throw new Error('no tone class on the dashboard bar: ' + (fill?.className ?? 'no fill'));
    return m[1];
  };
  const panelTone = w => quotaView({ snapshot: { windows: [w] }, providerKey: 'anthropic', accountRef: '', isStale: false }, NOW_MS).windows[0].tone;
  const cases = {
    '84.6 % an hour before a 5h reset (pace 80)': { used_percent: 84.6, window_minutes: 300, resets_at: NOW_S + 3600 },
    '69.5 % with no pace (no reset time)': { used_percent: 69.5, window_minutes: 300, resets_at: 0 },
    '49.5 % with no pace (no window length)': { used_percent: 49.5, window_minutes: 0, resets_at: NOW_S + 3600 },
    '90 % (absolute orange)': { used_percent: 90, window_minutes: 300, resets_at: NOW_S + 3600 },
    '40 % just after a 7d reset (pace near 0)': { used_percent: 40, window_minutes: 10080, resets_at: NOW_S + 10080 * 60 - 60 },
    '10 % an hour before a 5h reset': { used_percent: 10, window_minutes: 300, resets_at: NOW_S + 3600 },
  };
  for (const [name, w] of Object.entries(cases)) {
    test(name, () => {
      expect(panelTone(w)).toBe(webTone(w));
    });
  }
  test('the displayed figure is still the rounded one', () => {
    expect(quotaView({ snapshot: { windows: [cases['84.6 % an hour before a 5h reset (pace 80)']] }, providerKey: 'anthropic', accountRef: '', isStale: false }, NOW_MS)
      .windows[0].usedPercent).toBe(85);
  });
});

// LOCK: a product the panel has no label for is capitalised word by word, as
// the dashboard's productLabel does. No test reached that branch before the
// CodeScene refactor (#2144) moved its capitalisation into a shared helper;
// this one was seen red with productLabel's `.map(capitalize)` replaced by
// `.map(w => w)`.
describe("a bucket's product label is the dashboard's", () => {
  for (const product of ['claude_max', 'some_new_plan', 'two__words_']) {
    test(product, () => {
      expect(bucketTitle({ snapshot: { product }, providerKey: 'anthropic', accountRef: '' }))
        .toBe(webProductLabel(product) + ' · unconfirmed');
    });
  }
});

// Red-first (#2011): "pro" and "max" named Claude's plans, and "plus" ChatGPT's,
// on every provider's bucket. The rows are the dashboard's own table.
describe("a bucket's plan is named by the provider that sells it (#2011)", () => {
  test.each(balanceTable.tier_labels.map(c => [c.name, c]))('%s', (_, c) => {
    const bucket = { snapshot: c.rate_limit, providerKey: providerKeyFor(c.rate_limit) || 'nobody', accountRef: '' };
    const noPlan = bucketTitle({ ...bucket, snapshot: {} }).split(' · ')[0];
    expect(bucketTitle(bucket).split(' · ')[0]).toBe(c.label ?? noPlan);
  });
});

// The shape antigravityusage.BuildSnapshot writes (#2366): the week first, and no
// account. A plan has one limit per model group, so each group is a bucket, and the
// panel shows the one of its own session.
test('the two model groups of an Antigravity plan are two buckets, as on the dashboard', () => {
  const agy = (group, used, sampledAt) => session({
    adapter: 'antigravity', provider: 'google', attribution_quality: 'confirmed', sampled_at: sampledAt,
    product: `Antigravity (${group})`, quota_scope: 'model_group', quota_id: group,
    windows: [
      { used_percent: used, window_minutes: 10080, resets_at: FRESH + 86400, limit_kind: 'allowance' },
      { used_percent: 25, window_minutes: 300, resets_at: FRESH, limit_kind: 'allowance' },
    ],
  });
  const gemini = agy('Gemini', 2.98016, NOW_S - 5);
  const claude = agy('Claude and GPT', 100, NOW_S - 300);
  const buckets = bucketChips([gemini, claude], NOW_MS);
  expect(buckets.map(b => b.key)).toEqual(webBucketChips([gemini, claude], NOW_MS).map(b => b.key));
  const shown = [gemini, claude].map(own => quotaView(selectBucket(buckets, own), NOW_MS));
  expect(shown.map(v => [v.title, ...v.windows.map(w => [w.label, w.usedPercent, w.resetsIn])])).toEqual([
    ['Antigravity (Gemini) · unconfirmed', ['7d', 3, '1d 1h'], ['5h', 25, '1h 0m']],
    ['Antigravity (Claude and GPT) · unconfirmed', ['7d', 100, '1d 1h'], ['5h', 25, '1h 0m']],
  ]);
});

// A provider spelled unlike its key gets its own name where a reading has no
// product; the others are capitalised. The dashboard's half is
// quotaBalance.test.js.
describe('a bucket without a product is named by its provider', () => {
  test.each([
    ['deepseek', 'DeepSeek'], ['kimi', 'Kimi Code'], ['minimax', 'MiniMax'], ['openrouter', 'OpenRouter'], ['anthropic', 'Anthropic'],
  ])('%s', (providerKey, name) => {
    expect(bucketTitle({ snapshot: {}, providerKey, accountRef: '' })).toBe(name + ' · unconfirmed');
  });
});
