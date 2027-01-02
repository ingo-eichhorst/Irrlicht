// A prepaid balance on the dashboard (#2009): the chip shows it in its own
// unit, one chip per API key, and observed / zero / unknown / unlimited /
// missing stay apart.
//
// The cases are snapshots/quotaBalanceCases.json, which
// platforms/macos/Tests/QuotaBalanceTests.swift and the Claude Code panel's
// quota.parity.test.js read too, so no client can be changed alone. The
// mutations at the end run the same table against committed mutants of
// quotaChips.js.
import { describe, expect, test } from 'vitest';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
// irrlicht.js first: it is the page's entry, and the two modules import each
// other (see platforms/claude-code/lib/quota.parity.test.js).
import * as dashboard from './irrlicht.js';
import * as planLabels from './planLabels.js';
import * as shipped from './quotaChips.js';
import { WEB_DIR } from './shippedFiles.testutil.js';
import table from './snapshots/quotaBalanceCases.json';

const NOW_MS = 1_900_000_100_000;
const CASES = table.cases;

const sessionsOf = (c) => c.readings.map((r) => ({
  session_id: r.session, state: 'ready', adapter: r.adapter || 'claude-code',
  metrics: { estimated_cost_usd: r.cost, rate_limit: r.rate_limit },
}));
const caseNamed = (name) => {
  const c = CASES.find((x) => x.name === name);
  if (!c) throw new Error(`fail-loud: quotaBalanceCases.json has no case "${name}"`);
  return c;
};
const chipsOf = (name) => shipped.bucketChips(sessionsOf(caseNamed(name)), NOW_MS);

const LOCK_WINDOWS = {
  provider: 'openai', attribution_quality: 'confirmed', confirmed_account_ref: 'acct-1234abcd', plan_type: 'plus',
  sampled_at: 1_900_000_000, credits: { has_credits: true, balance: 42.5 },
  windows: [
    { used_percent: 40, window_minutes: 300, resets_at: 1_900_003_700 },
    { used_percent: 72, window_minutes: 10080, resets_at: 1_900_300_000 },
  ],
};
const LOCK_CREDITS = {
  provider: 'openai', attribution_quality: 'confirmed', sampled_at: 1_900_000_000, windows: [],
  credits: { has_credits: true, balance: 42.5 },
};
const LOCKED = {
  windows: {
    regular: [
      '<span class="quota-chip-body">',
      '<span class="quota-row"><span class="quota-row-label">5h</span><span class="quota-bar"><span class="quota-bar-fill quota-bar-fill--green" style="width: 40%;"></span><span class="quota-bar-pace" style="left: calc(80% - 0.5px);"></span></span><span class="quota-row-percent">40%</span><span class="quota-row-reset">resets *</span></span>',
      '<span class="quota-row"><span class="quota-row-label">7d</span><span class="quota-bar"><span class="quota-bar-fill quota-bar-fill--orange" style="width: 72%;"></span><span class="quota-bar-pace" style="left: calc(50.41% - 0.5px);"></span></span><span class="quota-row-percent">72%</span><span class="quota-row-reset">resets *</span></span></span>',
    ].join(''),
    dense: [
      '<span class="quota-chip-body">',
      '<span class="quota-row"><span class="quota-bar"><span class="quota-bar-fill quota-bar-fill--green" style="width: 40%;"></span><span class="quota-bar-pace" style="left: calc(80% - 0.5px);"></span></span><span class="quota-row-percent">40%</span></span>',
      '<span class="quota-row"><span class="quota-bar"><span class="quota-bar-fill quota-bar-fill--orange" style="width: 72%;"></span><span class="quota-bar-pace" style="left: calc(50.41% - 0.5px);"></span></span><span class="quota-row-percent">72%</span></span></span>',
    ].join(''),
    tooltip: [
      'ChatGPT Plus',
      'Account …abcd',
      '5h: 40% used · 40pt under pace · resets in *',
      '7d: 72% used · 22pt over pace · resets in *',
      "Forecast: won't hit cap this window",
    ].join('\n'),
  },
  credits: {
    regular: [
      '<span class="quota-chip-body" style="cursor: pointer;" title="Click to cycle time frame (day → week → month → year)">',
      '<span class="quota-usage-headline">$0/d</span>',
      '<span class="quota-usage-sublabel">spend</span></span>',
    ].join(''),
    dense: [
      '<span class="quota-chip-body" style="cursor: pointer;" title="Click to cycle time frame (day → week → month → year)">',
      '<span class="quota-usage-headline">$0/d</span></span>',
    ].join(''),
    tooltip: [
      'Account unconfirmed',
      '$3.00 · cumulative spend across active sessions',
      'Credits balance: $42.50',
    ].join('\n'),
  },
};

describe('the shared table (#2009)', () => {
  test('it holds the cases the clients owe an answer for', () => {
    // Vacuity guard: a truncated table would make every loop below pass.
    expect(CASES.map((c) => c.name)).toEqual(expect.arrayContaining([
      'CNY with components', 'USD', 'a credit unit that is not a currency', 'zero', 'unknown',
      'unlimited', 'missing', 'two keys of one provider', 'OpenRouter key limit', 'OpenRouter budget',
      'OpenRouter credits', 'OpenRouter credits below zero', 'a failed refresh keeps the last amount',
      'a fresh OpenRouter key limit whose second request failed',
    ]));
    expect(table.failures.length).toBeGreaterThanOrEqual(6);
  });

  test.each(CASES.map((c) => [c.name, c]))('%s: one chip per key', (_, c) => {
    expect(shipped.bucketChips(sessionsOf(c), NOW_MS).map((chip) => chip.key)).toEqual(c.chips.map((w) => w.key));
  });

  test.each(CASES.map((c) => [c.name, c]))('%s: the tooltip', (_, c) => {
    const got = shipped.bucketChips(sessionsOf(c), NOW_MS).map((chip) => shipped.quotaTooltip(chip, NOW_MS).split('\n'));
    expect(got).toEqual(c.chips.map((w) => w.tooltip.map((l) => l.replace('{frame}', '/d'))));
  });
});

// Red-first for the client render gap PR #2070 left open: a credits object
// with no figure rendered exactly like no credits object at all.
describe('unknown is not missing', () => {
  test('a balance the provider did not report says so', () => {
    expect(shipped.usageCreditsLine({ has_credits: false })).toBe('Credits balance: not reported');
    expect(shipped.usageCreditsLine(undefined)).toBeNull();
  });
});

describe('the chip body (#2009)', () => {
  const DENSITIES = ['regular', 'compact', 'tight', 'dense'];
  const bodyOf = (chip, density) => {
    const el = shipped.buildQuotaChipDOM(chip, density, NOW_MS);
    return [...el.querySelectorAll('.quota-chip-body > span')].map((n) => n.textContent);
  };

  test.each(CASES.map((c) => [c.name, c]))('%s: every density', (_, c) => {
    const got = shipped.bucketChips(sessionsOf(c), NOW_MS).map((chip) => DENSITIES.map((d) => bodyOf(chip, d)));
    // null: the spend body from before #2009, headline-only in the dense tier.
    const spend = DENSITIES.map((d) => (d === 'dense' ? ['$0/d'] : ['$0/d', 'spend']));
    expect(got).toEqual(c.chips.map((w) => (w.body ? DENSITIES.map((d) => w.body[d]) : spend)));
  });

  test('a balance is not a button for the spend time frame; the spend body still is', () => {
    const [balance] = chipsOf('CNY with components');
    const [unknown] = chipsOf('unknown');
    const body = (chip) => shipped.buildQuotaChipDOM(chip, 'regular', NOW_MS).querySelector('.quota-chip-body');
    expect(body(balance).style.cursor).toBe('');
    expect(body(unknown).style.cursor).toBe('pointer');
  });

  test('a shortened amount never shows more money than there is', () => {
    const line = (balance) => {
      const [chip] = chipsOf('CNY with components');
      chip.snapshot = { ...chip.snapshot, credits: { balance_observed: true, balance, currency: 'CNY' } };
      return shipped.balanceBodyLines(chip, 'dense')[0];
    };
    expect([0.004, 9.99, 99.99, 199.99, 99999.99, 999999.99, 1999999, 2.5e9, -0.5, -12.5, -45678].map(line))
      .toEqual(['0.00', '9.99', '99.99', '199', '99999', '999K', '1.9M', '2.5B', '-0.50', '-13', '-46K']);
  });

  test('the layout never cuts a balance off', () => {
    const css = readFileSync(join(WEB_DIR, 'irrlicht.css'), 'utf8');
    expect(css).toMatch(/\.quota-chips--flex \.quota-chip--balance \{ flex-shrink: 0; \}/);
    expect(css).toMatch(/\.quota-chip--balance \.quota-chip-body \{ white-space: nowrap; \}/);
    const [chip] = chipsOf('CNY with components');
    expect(shipped.buildQuotaChipDOM(chip, 'dense', NOW_MS).classList.contains('quota-chip--balance')).toBe(true);
  });
});

describe('telling two keys apart (#2009)', () => {
  const chips = chipsOf('two keys of one provider');

  test('the Settings rows and the overflow lines name the key, not an account', () => {
    const labels = caseNamed('two keys of one provider').chips.map((w) => w.label);
    expect(shipped.accountRows(chips, {}).map((r) => r.label)).toEqual(labels);
    expect(new Set(labels).size).toBe(2);
  });

  // The "+N more" tooltip has room for the whole amount, so it always carries
  // the unit, also where the chip body has to put it on a second line.
  test.each(CASES.filter((c) => c.chips.every((w) => w.body)).map((c) => [c.name, c]))('%s: the overflow line', (_, c) => {
    const balance = (w) => w.tooltip.find((l) => l.startsWith('Left to spend: ')).slice('Left to spend: '.length);
    expect(shipped.buildOverflowChipDOM(shipped.bucketChips(sessionsOf(c), NOW_MS)).title.split('\n'))
      .toEqual(c.chips.map((w) => w.label + ': ' + balance(w)));
  });

  test('a provider spelled unlike its key gets its own name; the others keep theirs', () => {
    const name = (provider) => {
      const [chip] = chipsOf('USD');
      return shipped.accountRows([{ ...chip, providerKey: provider }], {})[0].label.split(' · ')[0];
    };
    expect(['deepseek', 'kimi', 'minimax', 'openrouter', 'anthropic', 'zai', 'constructor'].map(name))
      .toEqual(['DeepSeek', 'Kimi Code', 'MiniMax', 'OpenRouter', 'Anthropic', 'Zai', 'Constructor']);
  });

  test("a key's chip carries the provider's mark, not the agent's icon", () => {
    const mark = (caseName) => shipped.buildQuotaChipDOM(chipsOf(caseName)[0], 'dense', NOW_MS)
      .querySelector('.quota-chip-icon svg path').getAttribute('d');
    expect(mark('CNY with components')).toMatch(/^M2\.5 6v12/);
    expect(mark('USD')).toMatch(/^M6\.6 6a/);
  });
});

// Red-first (#2011): "pro" and "max" named Claude's plans, and "plus" ChatGPT's,
// on every provider's chip. The rows with a `was` are the ones that were wrong.
describe('the plan a chip names (#2011)', () => {
  const tierOf = (impl, rate_limit) => impl.accountRows(
    [{ snapshot: { windows: [], ...rate_limit }, providerKey: shipped.providerKeyFor(rate_limit) || 'unknown:x', key: 'k', accountRef: '' }],
    {})[0].tierLabel || null;

  test.each(table.tier_labels.map((c) => [c.name, c]))('%s', (_, c) => {
    expect(tierOf(shipped, c.rate_limit)).toBe(c.label);
  });

  test('the table still holds rows of both kinds', () => {
    expect(table.tier_labels.filter((c) => c.was).length).toBeGreaterThanOrEqual(8);
    expect(table.tier_labels.filter((c) => !c.was).length).toBeGreaterThanOrEqual(6);
  });
});

describe('hiding a key (#2163, #2009)', () => {
  const chips = chipsOf('two keys of one provider');
  const [a, b] = chips.map((c) => c.key);
  const DEAD = 'deepseek|api_key:000000dead';
  const IDLE_ACCOUNT = 'anthropic|acct-1234';

  test('a hidden key that no longer reports gets no "no data" row; an account still does', () => {
    const rows = shipped.accountRows(chips, { [a]: 'DeepSeek', [DEAD]: 'DeepSeek', [IDLE_ACCOUNT]: 'Max' });
    expect(rows.map((r) => [r.key, r.hidden])).toEqual([[IDLE_ACCOUNT, true], [a, true], [b, false]]);
  });

  test('a toggle drops the keys with no live chip, and nothing else', () => {
    const hidden = { [a]: 'DeepSeek', [DEAD]: 'DeepSeek', [IDLE_ACCOUNT]: 'Max' };
    expect(shipped.hiddenBucketsToStore(hidden, chips)).toEqual({ [a]: 'DeepSeek', [IDLE_ACCOUNT]: 'Max' });
  });
});

// A failed retrieval is a note and a dimmer chip, whatever the reading holds.
// The dashboard had both before #2009, so every reading but an API key's is a
// lock here: it keeps the words it had. They are the reference
// QuotaBalanceTests.swift holds the macOS app to.
describe('a failed retrieval (#1995, #2009)', () => {
  const chipFor = (rateLimit) => shipped.bucketChips([{
    session_id: 's1', adapter: 'codex', state: 'ready', metrics: { estimated_cost_usd: 3, rate_limit: rateLimit },
  }], NOW_MS)[0];
  const balance = caseNamed('CNY with components').readings[0].rate_limit;
  // A quota whose window has reset while its refresh kept failing: stale too.
  const stale = { ...LOCK_WINDOWS, windows: LOCK_WINDOWS.windows.map((w) => ({ ...w, resets_at: NOW_MS / 1000 - 60 })) };

  test.each(table.failures.map((f) => [f.retrieval_failure, f]))('%s', (failure, want) => {
    for (const reading of [balance, { ...balance, quota_scope: 'account' }, LOCK_WINDOWS, LOCK_CREDITS, stale]) {
      const line = reading.quota_scope === 'api_key' ? want.key_line : want.line;
      const without = shipped.quotaTooltip(chipFor(reading), NOW_MS).split('\n');
      const lines = shipped.quotaTooltip(chipFor({ ...reading, retrieval_failure: failure }), NOW_MS).split('\n');
      expect(lines.filter((l) => !without.includes(l))).toEqual([line]);
      expect(lines.filter((l) => l !== line)).toEqual(without);
    }
  });

  test('the chip is dimmed, and only then', () => {
    const css = readFileSync(join(WEB_DIR, 'irrlicht.css'), 'utf8');
    expect(css).toContain(`.quota-chip--attention { opacity: ${table.failed_opacity}; }`);
    const dimmed = (reading) => shipped.buildQuotaChipDOM(chipFor(reading), 'regular', NOW_MS)
      .classList.contains('quota-chip--attention');
    for (const reading of [balance, LOCK_WINDOWS, stale]) {
      expect(dimmed(reading)).toBe(false);
      expect(dimmed({ ...reading, retrieval_failure: 'http_status' })).toBe(true);
    }
    // A chip that is both has both classes, so the later rule decides.
    expect(chipFor(stale).isStale).toBe(true);
    expect(css.indexOf('.quota-stale {')).toBeGreaterThan(-1);
    expect(css.indexOf('.quota-chip--attention {')).toBeGreaterThan(css.indexOf('.quota-stale {'));
  });
});

// LOCKS: these two chips must not change with #2009. The markup is what
// origin/main 915fd513d renders for them, taken by running that version of
// quotaChips.js through a loader like loadQuotaChips below.
describe('locks: the chips that were there before', () => {
  const lockChip = (name, rateLimit) => {
    const [chip] = shipped.bucketChips([{
      session_id: 's1', adapter: 'codex', state: 'ready',
      metrics: { estimated_cost_usd: 3, rate_limit: rateLimit },
    }], NOW_MS);
    if (!chip) throw new Error('fail-loud: no chip for ' + name);
    return chip;
  };
  // Reset times are printed in the host's zone and against the real clock.
  const steady = (text) => text.replace(/resets in [\dhm ]+/g, 'resets in *').replace(/resets \d[^<]*/g, 'resets *');
  const body = (chip, density) => steady(shipped.buildQuotaChipDOM(chip, density, NOW_MS).querySelector('.quota-chip-body').outerHTML);
  const classOf = (chip) => shipped.buildQuotaChipDOM(chip, 'regular', NOW_MS).className;

  test('the subscription-window chip', () => {
    const chip = lockChip('windows', LOCK_WINDOWS);
    expect(classOf(chip)).toBe('quota-chip');
    expect({ regular: body(chip, 'regular'), dense: body(chip, 'dense'), tooltip: steady(shipped.quotaTooltip(chip, NOW_MS)) })
      .toEqual(LOCKED.windows);
  });

  test('the Codex credits chip', () => {
    const chip = lockChip('credits', LOCK_CREDITS);
    expect(classOf(chip)).toBe('quota-chip');
    expect({ regular: body(chip, 'regular'), dense: body(chip, 'dense'), tooltip: steady(shipped.quotaTooltip(chip, NOW_MS)) })
      .toEqual(LOCKED.credits);
  });
});

// COMMITTED MUTATIONS, in the idiom of sw.compose.test.js: each runs the
// shipped source with one line changed and must turn the shared table red.
// An anchor that is gone, or is no longer unique, throws.
describe('mutations of quotaChips.js the table must catch', () => {
  const source = readFileSync(join(WEB_DIR, 'quotaChips.js'), 'utf8');

  // What the table asserts, as a verdict: the names of the cases `impl` gets
  // wrong.
  const wrongCases = (impl) => CASES.filter((c) => {
    const chips = impl.bucketChips(sessionsOf(c), NOW_MS);
    const got = chips.map((chip) => ({
      key: chip.key,
      tooltip: impl.quotaTooltip(chip, NOW_MS).split('\n'),
      dense: impl.balanceBodyLines(chip, 'dense'),
    }));
    const want = c.chips.map((w) => ({
      key: w.key, tooltip: w.tooltip.map((l) => l.replace('{frame}', '/d')), dense: w.body ? w.body.dense : null,
    }));
    return JSON.stringify(got) !== JSON.stringify(want);
  }).map((c) => c.name);

  test('the loader runs the shipped rules (positive control)', () => {
    expect(wrongCases(loadQuotaChips(source))).toEqual([]);
  });

  test.each([
    ['the currency dropped',
      "  if (currency && currency !== 'USD') return amount + ' ' + currency;\n", '',
      ['CNY with components', 'a credit unit that is not a currency', 'zero']],
    ['zero folded into missing',
      '  return c.balance_observed === true ? 0 : null;', '  return null;',
      ['zero']],
    ['unknown folded into missing',
      "  return 'Credits balance: not reported';", '  return null;',
      ['unknown']],
    ['the quota id left out of the bucket key',
      "(keyQuotaId && KEY_QUOTA_PREFIX + keyQuotaId) || modelGroupRefFor(snap)", 'modelGroupRefFor(snap)',
      ['CNY with components', 'two keys of one provider']],
    ['the balance shown for every scope',
      "chip.mode !== 'usage' || !chip.keyQuotaId || !c", "chip.mode !== 'usage' || !c",
      ['lock: Codex credits keep the spend body and their tooltip']],
    ['the amount of a key called a balance',
      "scope === QUOTA_SCOPE_API_KEY ? 'Left to spend: ' : 'Credits balance: '", "'Credits balance: '",
      ['USD', 'OpenRouter key limit', 'OpenRouter budget']],
    ['the note of a failed retrieval removed',
      '  if (failureLine) lines.push(failureLine);\n', '',
      ['a failed refresh keeps the last amount', 'a rejected key with no earlier reading']],
    ["the note of a key's failed refresh calling the amount old again",
      "    return '⚠️ last refresh failed (' + failure + ') — this may be out of date or incomplete';\n",
      "    return '⚠️ retrieval failed (' + failure + ') — showing the last known reading';\n",
      ['a failed refresh keeps the last amount', 'a fresh OpenRouter key limit whose second request failed']],
  ])('%s', (_, from, to, caught) => {
    expect(wrongCases(loadQuotaChips(mutate(source, from, to)))).toEqual(expect.arrayContaining(caught));
  });
});

function mutate(source, from, to) {
  if (source.split(from).length !== 2) {
    throw new Error('stale mutation: quotaChips.js does not contain exactly once ' + JSON.stringify(from));
  }
  return source.replace(from, () => to);
}

// quotaChips.js evaluated from `source` rather than from disk. Its imports are
// replaced by arguments, so a mutant never touches the working tree.
function loadQuotaChips(source) {
  const imports = /^import \{([^}]*)\} from '\.\/irrlicht\.js';\nimport \{([^}]*)\} from '\.\/planLabels\.js';\n/.exec(source);
  if (!imports) throw new Error('fail-loud: quotaChips.js no longer starts with its imports from irrlicht.js and planLabels.js');
  const names = (imports[1] + ',' + imports[2]).split(',').map((n) => n.trim()).filter(Boolean);
  const body = source.slice(imports[0].length).replace(/^export /gm, '');
  if (/^\s*(import|export)\b/m.test(body)) throw new Error('fail-loud: quotaChips.js has an import or export this loader does not handle');
  const exported = '{ bucketChips, quotaTooltip, balanceBodyLines, buildQuotaChipDOM }';
  return new Function(...names, body + '\nreturn ' + exported + ';')(...names.map((n) => {
    const from = [dashboard, planLabels].find((module) => n in module);
    if (!from) throw new Error('fail-loud: neither irrlicht.js nor planLabels.js exports ' + n);
    return from[n];
  }));
}
