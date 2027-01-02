import { describe, expect, test } from 'vitest';
import { bucketChips, buildQuotaChipDOM, quotaTooltip, withModelLimits } from './quotaChips.js';

// Issue #2410: a plan can have a weekly limit for one model. The daemon puts it on the
// sessions that run on that model (metrics.model_limits), and an account's chip shows
// those of its sessions.

const NOW_S = 1_900_000_000;
const NOW_MS = NOW_S * 1000;
const WEEK = 10080;

let seq = 0;
function session(account, limits, { used = 20, sampledAt = NOW_S - 10 } = {}) {
  seq += 1;
  const metrics = {
    rate_limit: {
      provider: 'anthropic', attribution_quality: 'confirmed', confirmed_account_ref: account, sampled_at: sampledAt,
      windows: [
        { used_percent: used, window_minutes: 300, resets_at: NOW_S + 3600 },
        { used_percent: used, window_minutes: WEEK, resets_at: NOW_S + 86400 },
      ],
    },
  };
  if (limits) metrics.model_limits = limits;
  return { session_id: 'limits-' + seq, state: 'ready', adapter: 'claude-code', metrics };
}
const limit = (name, used, { resetsAt = NOW_S + 86400, sampledAt = NOW_S - 60 } = {}) =>
  ({ name, used_percent: used, window_minutes: WEEK, resets_at: resetsAt, sampled_at: sampledAt });

const chipsOf = (...sessions) => withModelLimits(bucketChips(sessions, NOW_MS), sessions, NOW_MS);
const shown = (chip) => chip.modelLimits.map((l) => l.name + ' ' + l.used_percent);
const rowsOf = (chip, density) => [...buildQuotaChipDOM(chip, density, NOW_MS).querySelectorAll('.quota-row')]
  .map((r) => [r.querySelector('.quota-row-label')?.textContent ?? '', r.querySelector('.quota-row-percent').textContent]);

describe('weekly limits per model (#2410)', () => {
  test('a chip shows the limits of its own account, each once, by name', () => {
    const [a, b] = chipsOf(
      session('acct-a', [limit('Opus', 90)]),
      session('acct-a', [limit('Fable', 0)]),
      session('acct-a'),
      session('acct-a', [limit('Fable', 0)]),
      session('acct-b', [limit('Fable', 55)]),
    );
    expect(shown(a)).toEqual(['Fable 0', 'Opus 90']);
    expect(shown(b)).toEqual(['Fable 55']);
  });

  test('of two answers about one model the newer counts, and one that was reset not at all', () => {
    const [chip] = chipsOf(
      session('acct-a', [limit('Fable', 40, { sampledAt: NOW_S - 300 })]),
      session('acct-a', [limit('Fable', 41, { sampledAt: NOW_S - 5 })]),
      session('acct-a', [limit('Opus', 99, { resetsAt: NOW_S })]),
    );
    expect(shown(chip)).toEqual(['Fable 41']);
  });

  test('a session without its own account or limit adds nothing', () => {
    const noReading = session('acct-a', [limit('Fable', 7)]);
    delete noReading.metrics.rate_limit;
    const [chip] = chipsOf(session('acct-a'), noReading, { session_id: 'bare' }, null);
    expect(shown(chip)).toEqual([]);
  });

  test('the limit is a row under the windows, with the name for a label', () => {
    const [chip] = chipsOf(session('acct-a', [limit('Fable', 42)]));
    for (const density of ['regular', 'compact', 'tight']) {
      expect(rowsOf(chip, density)).toEqual([['5h', '20%'], ['7d', '20%'], ['Fable', '42%']]);
    }
  });

  // The dense tier has no labels, and a bar that says no model would be taken for the
  // plan's own.
  test('the dense tier leaves the row out and the tooltip keeps it', () => {
    const [chip] = chipsOf(session('acct-a', [limit('Fable', 42)]));
    expect(rowsOf(chip, 'dense')).toEqual([['', '20%'], ['', '20%']]);
    expect(quotaTooltip(chip, NOW_MS)).toContain('Fable (7d): 42% used · ');
  });

  test('a name from the server is text, never markup', () => {
    const [chip] = chipsOf(session('acct-a', [limit('<img src=x onerror=alert(1)>', 1)]));
    const dom = buildQuotaChipDOM(chip, 'regular', NOW_MS);
    expect(dom.querySelector('.quota-chip-body img')).toBeNull();
    expect(dom.querySelectorAll('.quota-row-label')[2].textContent).toBe('<img src=x onerror=alert(1)>');
  });

  test('lock: a chip without such a limit is drawn as before', () => {
    const sessions = [session('acct-a')];
    const [before] = bucketChips(sessions, NOW_MS);
    const [after] = withModelLimits(bucketChips(sessions, NOW_MS), sessions, NOW_MS);
    const html = (chip) => buildQuotaChipDOM(chip, 'regular', NOW_MS).outerHTML;
    expect(html(after)).toBe(html(before));
    expect(rowsOf(after, 'regular')).toEqual([['5h', '20%'], ['7d', '20%']]);
  });
});
