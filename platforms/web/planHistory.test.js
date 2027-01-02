// The chart "Plans" (#2378): what it says and draws for an answer of the daemon.
// The cases are snapshots/planHistoryCases.json, which
// platforms/macos/Tests/PlanHistoryTests.swift reads too, so neither client can
// be changed alone.
import { beforeAll, beforeEach, describe, expect, test, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { WEB_DIR } from './shippedFiles.testutil.js';
import table from './snapshots/planHistoryCases.json';

const $ = (selector) => document.querySelector(selector);
const texts = (selector) => [...document.querySelectorAll(selector)].map((el) => el.textContent);
const titles = (selector) => [...document.querySelectorAll(selector)].map((el) => el.title);
const settle = async () => { for (let i = 0; i < 12; i++) await new Promise((r) => setTimeout(r, 0)); };
const click = async (selector) => { $(selector).click(); await settle(); };

let plans;
let history;
const requests = [];
let answer = null; // for chart=plans; null fails the request

beforeAll(async () => {
  const html = readFileSync(join(WEB_DIR, 'index.html'), 'utf8');
  document.body.innerHTML = new DOMParser().parseFromString(html, 'text/html').body.innerHTML;
  global.fetch = async (input) => {
    const url = String(input);
    requests.push(url);
    const body = url.includes('chart=plans') ? answer : url.includes('/api/v1/history')
      ? { range: 'day', chart: 'cost', group: 'project', start: 0, end: 7200, bucket_seconds: 3600, bucket_starts: [0, 3600], series: [], top_contributors: [], total: 1 }
      : null;
    return { ok: !!body, status: body ? 200 : 404, json: async () => structuredClone(body) };
  };
  // jsdom draws nothing: a context that takes every call the other charts make.
  const canvas = new Proxy({}, { get: (_, key) => (key === 'measureText' ? () => ({ width: 0 }) : () => ({ addColorStop() {} })), set: () => true });
  HTMLCanvasElement.prototype.getContext = () => canvas;
  await import('./irrlicht.js');
  plans = await import('./planHistory.js');
  history = await import('./historyTab.js');
  await settle();
  await click('#history-tab-toggle');
});

describe('the shared cases', () => {
  test.each(table.cases)('$name', (c) => {
    expect(plans.planHistoryEmptyText(c.response, 'UTC')).toBe(c.empty);
    expect(c.response.subscriptions.map((s) => plans.planBlock(s, 'UTC'))).toEqual(c.blocks);
    expect(plans.planHistoryCsvLines(c.response, String)).toEqual(c.csv);
  });

  test('the words', () => expect(plans.PLAN_HISTORY_TEXT).toEqual(table.texts));
});

describe('on the page', () => {
  const [full, nothingYet] = table.cases;
  beforeEach(async () => {
    answer = full.response;
    requests.length = 0;
    await click('button[data-chart="cost"]');
    await click('button[data-chart="plans"]');
  });

  test('asks for the range and nothing that does not apply', () => {
    expect(requests.at(-1)).toBe('/api/v1/history?chart=plans&range=day');
    const state = { chart: 'plans', range: 'custom', start: 5, end: 9, group: 'model', forecast: true, costBasis: 'plan',
      scope: { field: 'project', value: 'x' }, filters: { provider: ['openai'] } };
    expect(history.historyQuery(state)).toBe('chart=plans&start=5&end=9');
  });

  test('draws one block per subscription, and a gap is no bar of 0%', () => {
    expect(texts('.plan-name')).toEqual(full.blocks.map((b) => b.label));
    expect(texts('.plan-percent')).toEqual(full.blocks.flatMap((b) => b.windows.map((w) => w.label)));
    expect(titles('.plan-gap')).toHaveLength(4);
    expect($('.plan-gap .plan-fill, .plan-gap .plan-track')).toBeNull();
    const block = $('.plan-block');
    const shape = [...block.querySelectorAll('.plan-window')].map((el) =>
      [el.className, Math.round(parseFloat(el.style.left)), Math.round(parseFloat(el.style.width)), el.querySelector('.plan-fill').style.height]);
    expect(shape).toEqual([
      ['plan-window', 17, 23, '41%'],
      ['plan-window full', 40, 23, '100%'],
      ['plan-window', 63, 10, '29.9%'],
      ['plan-window running', 88, 12, '0%'], // cut off at the end of the range
    ]);
    expect(block.querySelector('.plan-plot').getAttribute('aria-label')).toMatch(/^Anthropic · Claude Max · Account …abcd: Average at least 63.4%/);
  });

  test('lists the averages and explains the marks', () => {
    expect($('#history-panel-title').textContent).toBe('Plans · Day');
    expect($('#history-total').textContent).toBe('3 plans');
    expect(texts('#history-contrib .plan-average .val')).toEqual(['≥63.4%', '—', '7%']);
    expect(texts('#history-contrib .plan-key')).toEqual([table.texts.running, table.texts.gap, table.texts.atLeast]);
  });

  test('hides the controls that do nothing for it, and gives them back', async () => {
    const hidden = () => [$('.history-forecast-toggle').hidden, $('#history-group-sel').closest('.history-ctl-row').hidden,
      $('#history-filter-row').hidden, $('#history-chart').hidden, !$('#history-plans').hidden, $('#history-range-row').hidden];
    expect(hidden()).toEqual([true, true, true, true, true, false]);
    await click('button[data-chart="cost"]');
    expect(hidden()).toEqual([false, false, false, false, false, false]);
  });

  test.each(['plans', 'state'])('%s: a new width does not draw another chart over it', async (chart) => {
    await click(`button[data-chart="${chart}"]`);
    const frame = vi.spyOn(globalThis, 'requestAnimationFrame');
    window.dispatchEvent(new Event('resize'));
    expect(frame).not.toHaveBeenCalled();
    frame.mockRestore();
  });

  test('without a reading it says since when it records', async () => {
    answer = nothingYet.response;
    await click('button[data-range="week"]');
    expect($('.plan-empty').textContent).toMatch(/^Recording since Dec 6, 2026\. No agent has reported yet/);
    expect($('#history-chart-wrap').classList.contains('empty')).toBe(false);
    expect($('#history-total').textContent).toBe('No plan');
    await click('button[data-range="day"]');
  });

  test('a failed request does not look like a plan without use', async () => {
    answer = null;
    await click('button[data-range="week"]');
    expect($('#history-plans').hidden).toBe(true);
    expect($('#history-chart-wrap').classList.contains('empty')).toBe(true);
    expect($('#history-chart-empty').textContent).toBe('the use of your plans could not be loaded');
    // No figure of the answer before stays beside it.
    expect([$('#history-panel-title').textContent, $('#history-total').textContent, $('#history-forecast-line').textContent,
      $('#history-contrib').textContent]).toEqual(['Plans · Week', '—', '', '']);
    await click('button[data-range="day"]');
  });
});
