import { describe, expect, test } from 'vitest';
import { buildView, unreachableView, viewFromResponse } from './view.js';
import { HERE_ID, NOW_MS, SESSIONS_PAYLOAD } from './testdata/sessions.fixture.js';

const HOST = 'localhost:7837';
const ok = text => ({ status: 200, ok: true, headers: {}, text });

// LOCKS: every way a poll can fail ends in the one "not reachable" view, and
// none of them throws (a throw out of the poll would be a hook failure).
describe('every failure is the not-reachable view, never a throw', () => {
  const cases = [
    ['a rejected fetch (refused connection, policy refusal)', {}, 'no connection'],
    ['HTTP 500', { response: { status: 500, ok: false, headers: {}, text: 'internal error' } }, 'HTTP 500'],
    ['HTTP 403 (a refusal read as one)', { response: { status: 403, ok: false, headers: {}, text: '' } }, 'HTTP 403'],
    ['a body that is not JSON', { response: ok('<html>proxy login</html>') }, 'not a JSON answer'],
    ['an empty body', { response: ok('') }, 'not a JSON answer'],
    ['JSON that is not an object', { response: ok('42') }, 'not an Irrlicht sessions answer'],
    ['JSON null', { response: ok('null') }, 'not an Irrlicht sessions answer'],
    ['an object with no groups key', { response: ok('{"items":[]}') }, 'not an Irrlicht sessions answer'],
    ['groups of the wrong type', { response: ok('{"groups":{}}') }, 'not an Irrlicht sessions answer'],
  ];
  for (const [name, outcome, reason] of cases) {
    test(name, () => {
      let view;
      expect(() => { view = viewFromResponse({ ...outcome, hostPort: HOST, hereSessionId: HERE_ID, nowMs: NOW_MS }); })
        .not.toThrow();
      expect(view).toEqual(unreachableView(HOST, reason));
    });
  }

  test('the view names the address it asked', () => {
    expect(viewFromResponse({ hostPort: 'localhost:7838', nowMs: NOW_MS }).hostPort)
      .toBe('localhost:7838');
  });
});

describe('buildView over the synthetic payload', () => {
  const view = viewFromResponse({ response: ok(JSON.stringify(SESSIONS_PAYLOAD)), hostPort: HOST, hereSessionId: HERE_ID, nowMs: NOW_MS });

  test('reachable, with every session and the 24h cost', () => {
    expect(view.status).toBe('ok');
    expect(view.sections.flatMap(s => s.rows)).toHaveLength(5);
    expect(view.dayCost).toBe('$16.50');
    expect(view.sections.map(s => s.name)).toEqual(['orchard', 'lighthouse', 'fleet / rig-a']);
  });

  test("the quota shown is the here session's account, not the newer sample", () => {
    // sess-other-0003 (acct-test-0002) sampled 115 s later than the here
    // session (acct-test-0001); the here session's own bucket still wins.
    expect(view.quota).toEqual({
      title: 'Claude Max · …0001',
      windows: [
        { label: '5h', usedPercent: 11, tone: 'green', resetsIn: '2h 14m' },
        { label: '7d', usedPercent: 83, tone: 'orange', resetsIn: '3d 4h' },
      ],
      isStale: false,
      creditsLine: '',
      failureNote: '',
    });
  });

  test('without a here session, the most recently sampled bucket', () => {
    const v = buildView(SESSIONS_PAYLOAD, { hostPort: HOST, hereSessionId: undefined, nowMs: NOW_MS });
    expect(v.quota.title).toBe('Claude Pro · …0002');
  });

  test('the view is plain data (it lives in $.state)', () => {
    expect(JSON.parse(JSON.stringify(view))).toEqual(view);
  });

  test('a daemon with no sessions', () => {
    expect(buildView({ groups: null }, { hostPort: HOST, hereSessionId: HERE_ID, nowMs: NOW_MS }))
      .toEqual({ status: 'ok', hostPort: HOST, quota: null, sections: [], dayCost: '$0' });
  });
});

// Red-first for the review finding that the panel bucketed quota over a
// different set of sessions than the dashboard: the dashboard feeds
// bucketChips every top-level group's agents and their children
// (collectFlatSessions, platforms/web/irrlicht.js:600-615) and never walks a
// nested group. A rate-limit sample that lives only in a nested group must not
// pick the bucket the panel shows, or the panel and the dashboard disagree.
describe('the quota is bucketed over the sessions the dashboard buckets', () => {
  const NOW_S = NOW_MS / 1000;
  const sample = (ref, sampledAt) => ({
    windows: [{ used_percent: 20, window_minutes: 300, resets_at: NOW_S + 3600 }],
    sampled_at: sampledAt, provider: 'anthropic', attribution_quality: 'confirmed', confirmed_account_ref: ref,
  });
  const payload = {
    groups: [
      { name: 'orchard', agents: [{ session_id: 'sess-top-0001', state: 'ready', metrics: { rate_limit: sample('acct-test-top1', NOW_S - 100) } }] },
      {
        name: 'fleet', type: 'gastown', agents: [],
        groups: [{ name: 'rig-a', agents: [{ session_id: 'sess-rig-0002', state: 'working', metrics: { rate_limit: sample('acct-test-rig2', NOW_S - 1) } }] }],
      },
    ],
  };

  test("a nested group's newer sample does not change the selected bucket", () => {
    const v = buildView(payload, { hostPort: HOST, hereSessionId: undefined, nowMs: NOW_MS });
    expect(v.quota.title).toBe('Anthropic · …top1');
  });

  test('the nested session is still listed', () => {
    const v = buildView(payload, { hostPort: HOST, hereSessionId: undefined, nowMs: NOW_MS });
    expect(v.sections.map(s => s.name)).toEqual(['orchard', 'fleet / rig-a']);
  });
});

// Issue #2410: a plan can have a weekly limit for one model, which the daemon puts on
// the sessions of that model. The panel is one session's, so it shows that one's.
describe('the weekly limit of the model this session runs on', () => {
  const NOW_S = NOW_MS / 1000;
  const limit = (name, used, resetsAt) => ({ name, used_percent: used, window_minutes: 10080, resets_at: resetsAt, sampled_at: NOW_S });
  const agent = (id, model_limits) => ({
    session_id: id, state: 'ready', adapter: 'claude-code', metrics: {
      model_limits,
      rate_limit: {
        windows: [{ used_percent: 20, window_minutes: 300, resets_at: NOW_S + 3600 }],
        sampled_at: NOW_S, provider: 'anthropic', attribution_quality: 'confirmed', confirmed_account_ref: 'acct-test-0001',
      },
    },
  });
  const payload = {
    groups: [{
      name: 'orchard', agents: [
        agent('sess-fable', [limit('Fable', 90.6, NOW_S + 86400), limit('Opus', 5, NOW_S)]),
        agent('sess-opus'),
      ],
    }],
  };
  const quotaOf = id => buildView(payload, { hostPort: HOST, hereSessionId: id, nowMs: NOW_MS }).quota;

  test('is a line under the windows, by name, until it is reset', () => {
    expect(quotaOf('sess-fable').windows).toEqual([
      { label: '5h', usedPercent: 20, tone: 'green', resetsIn: '1h 0m' },
      { label: 'Fable', usedPercent: 91, tone: 'orange', resetsIn: '1d 0h' },
    ]);
  });

  test('is not shown by a session of the same account on another model, nor without a session', () => {
    expect(quotaOf('sess-opus').windows.map(w => w.label)).toEqual(['5h']);
    expect(quotaOf(undefined).windows.map(w => w.label)).toEqual(['5h']);
  });
});
