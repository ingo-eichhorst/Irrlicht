// The open limit resets of a Codex account on the dashboard (#2380): a line under the
// bars, and the tooltip. The cases are the `resets` of snapshots/quotaBalanceCases.json,
// which platforms/macos/Tests/QuotaResetsTests.swift and the Claude Code panel's
// quota.parity.test.js read too, so no client can be changed alone. The mutations at
// the end run the same table against committed mutants of quotaChips.js.
import { describe, expect, test } from 'vitest';
// irrlicht.js first: it is the page's entry, and the two modules import each other.
import './irrlicht.js';
import * as shipped from './quotaChips.js';
import { loadQuotaChips, mutate, quotaChipsSource } from './quotaChipsMutant.testutil.js';
import { resets as table } from './snapshots/quotaBalanceCases.json';

const NOW_MS = table.now * 1000;
const DENSITIES = ['regular', 'compact', 'tight', 'dense'];
const reading = {
  provider: 'openai', attribution_quality: 'confirmed', confirmed_account_ref: 'acct-1234abcd', plan_type: 'plus',
  sampled_at: table.now, windows: [{ used_percent: 40, window_minutes: 300, resets_at: table.now + 3600 }],
};
const chipOf = (impl, resets, more = {}) => impl.bucketChips([{
  session_id: 's', state: 'ready', adapter: 'codex',
  metrics: { rate_limit: { ...reading, ...more, ...(resets ? { resets } : {}) } },
}], NOW_MS)[0];

// A date as the page writes it, and as the table's {at:…} and {first:…} stand for it.
const date = (s) => new Date(s * 1000).toLocaleString([], { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' });
const written = (line, left) => line
  .replace(/\{at:(\d+)\}/g, (_, s) => date(+s))
  .replace(/\{first:(\d+)\}/g, (_, s) => date(+s) + (left ? ' (' + left + ' left)' : ''));

// What a chip says about resets: its line at every density with the mark, and what
// they add to the tooltip of the shipped chip without them.
function said(impl, resets) {
  const without = shipped.quotaTooltip(chipOf(shipped), NOW_MS);
  const tooltip = impl.quotaTooltip(chipOf(impl, resets), NOW_MS);
  if (!tooltip.startsWith(without)) throw new Error('the rest of the tooltip changed: ' + tooltip);
  const lines = DENSITIES.map((d) => impl.buildQuotaChipDOM(chipOf(impl, resets), d, NOW_MS).querySelector('.quota-resets'));
  return {
    chip: lines[0] && Object.fromEntries(DENSITIES.map((d, i) => [d, lines[i]?.textContent])),
    soon: lines.some((l) => l?.classList.contains('quota-resets--soon')),
    lines: tooltip.slice(without.length).split('\n').slice(1),
  };
}
const wanted = (c) => ({ chip: c.chip, soon: c.left !== null, lines: c.lines.map((l) => written(l, c.left)) });

describe('the shared cases (#2380)', () => {
  test('they hold what the clients owe an answer for', () => {
    // Vacuity guard: a shortened table would make the loop below pass.
    expect(table.cases.map((c) => c.name.split(':')[0])).toEqual(expect.arrayContaining([
      'unknown', 'none open, and the provider said so', 'one', 'several', 'only the count is known',
      'a second more than 48 hours', '48 hours', 'the first of two within 48 hours',
    ]));
  });

  test.each(table.cases.map((c) => [c.name, c]))('%s', (_, c) => {
    expect(said(shipped, c.resets)).toEqual(wanted(c));
  });
});

describe('where the resets show', () => {
  const two = { available: 2, sampled_at: table.now };

  test('LOCK: without an answer, and with none open, the chip is the one it was', () => {
    const html = (resets, d) => shipped.buildQuotaChipDOM(chipOf(shipped, resets), d, NOW_MS).querySelector('.quota-chip-body').outerHTML;
    for (const d of DENSITIES) expect(html({ available: 0, sampled_at: table.now }, d)).toBe(html(undefined, d));
    for (const nonsense of [null, {}, { available: null }, { available: '2' }]) {
      expect(shipped.quotaTooltip(chipOf(shipped, nonsense), NOW_MS)).toBe(shipped.quotaTooltip(chipOf(shipped), NOW_MS));
    }
  });

  test('a chip that shows spend has the line too', () => {
    const chip = chipOf(shipped, two, { windows: [], credits: { has_credits: true, balance: 3 } });
    expect(chip.mode).toBe('usage');
    expect(shipped.buildQuotaChipDOM(chip, 'regular', NOW_MS).querySelector('.quota-chip-body').lastChild.textContent).toBe('2 resets');
  });

  test('a chip in the "+N more" pill is named with its resets', () => {
    const soon = { available: 1, list: [{ expires_at: table.now + 7200 }], sampled_at: table.now };
    const title = (resets) => shipped.buildOverflowChipDOM([chipOf(shipped, resets)], NOW_MS).title;
    expect(title(soon)).toBe(title() + ' · 1 reset · 2h left');
    expect(title({ available: 0, sampled_at: table.now })).toBe(title());
  });

  test("a provider's title is text, not markup", () => {
    const chip = chipOf(shipped, { available: 1, list: [{ title: '<img src=x>' }], sampled_at: table.now });
    const el = shipped.buildQuotaChipDOM(chip, 'regular', NOW_MS);
    expect(el.title).toContain('<img src=x> · does not expire');
    expect(el.querySelector('img')).toBeNull();
  });
});

describe('mutations of quotaChips.js the cases must catch', () => {
  const source = quotaChipsSource();
  const wrongCases = (impl) => table.cases
    .filter((c) => JSON.stringify(said(impl, c.resets)) !== JSON.stringify(wanted(c))).map((c) => c.name);

  test('the loader runs the shipped rules (positive control)', () => {
    expect(wrongCases(loadQuotaChips(source))).toEqual([]);
  });

  test.each([
    ['unknown shown as none', "  if (!view) return [];\n  if (view.count <= 0)", '  if (!view || view.count <= 0)',
      'unknown: no answer, or none that may be shown'],
    ['none not said', "return ['No resets open'];", 'return [];', 'none open, and the provider said so'],
    ['the mark an hour late', 'const RESETS_SOON_SECONDS = 48 * 3600;', 'const RESETS_SOON_SECONDS = 47 * 3600;', '48 hours'],
    ['the mark an hour early', 'const RESETS_SOON_SECONDS = 48 * 3600;', 'const RESETS_SOON_SECONDS = 49 * 3600;', 'a second more than 48 hours'],
    ['one that does not expire marked', 'const soon = first > 0 && ', 'const soon = ', 'one that does not expire'],
    ['the ones without details hidden', "...(unlisted > 0 ? [unlisted + ' without details'] : [])", '', 'only the count is known'],
    ['the chip naming no time left', "(density === 'tight' ? ' ' + view.left : ' · ' + view.left + ' left')", "''", '48 hours'],
  ])('%s', (_, from, to, caught) => {
    expect(wrongCases(loadQuotaChips(mutate(source, from, to)))).toContain(caught);
  });
});
