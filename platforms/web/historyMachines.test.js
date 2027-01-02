// History over several machines (#2385). The cases are
// snapshots/historyMachinesCases.json, which
// platforms/macos/Tests/HistoryMachinesTests.swift reads too, so neither client can
// be changed alone. core/cmd/irrlichd/history_machines_cases_test.go holds the
// figures in it to the daemon's rules.
import { beforeEach, describe, expect, test, vi } from 'vitest';
import {
  MACHINES_TEXT, TRAILING_DAYS, combineMachines, loadUsage, machineList, machineQuery, machineReason, machinesNote, machinesTotal,
  newMachineMemory,
} from './historyMachines.js';
import table from './snapshots/historyMachinesCases.json';

describe('the shared cases', () => {
  test.each(table.cases)('$name', (c) => {
    const list = machineList(c);
    const deselected = new Set(c.deselected);
    expect(list.map((m) => ({ id: m.id, name: m.name, own: m.own, reason: machineReason(m, 'UTC') }))).toEqual(c.want.machines);
    const problem = c.problem || c.relay.problem;
    const note = machinesNote(list, deselected, { chart: c.head.chart, problem, timeZone: 'UTC' });
    expect(note).toEqual(c.want.note);
    expect(machinesTotal('$1.00', note)).toBe(c.want.total);
    const { start, end, bucket_seconds, bucket_starts } = c.head;
    expect(combineMachines(c.head, list.filter((m) => !deselected.has(m.id)), { range: 'week', forecast: c.forecast }))
      .toEqual({ ...c.want.data, start, end, bucket_seconds, bucket_starts });
  });

  test('the words and the ranges', () => {
    expect(MACHINES_TEXT).toEqual(table.texts);
    expect(TRAILING_DAYS).toEqual(table.trailing_days);
  });
});

describe('machineQuery', () => {
  const now = new Date(2027, 0, 20, 12, 0, 0);
  const end = String(now.getTime() / 1000);

  test('names the window, and leaves out what only the daemon can answer', () => {
    const p = new URLSearchParams(machineQuery('chart=cost&range=week&group=project&forecast=true&cost_basis=plan&provider=a%2Cb&scope=project%3Ax', now));
    expect(Object.fromEntries(p)).toEqual({
      chart: 'cost', group: 'project', provider: 'a,b', scope: 'project:x', by_machine: '1', start: String(Number(end) - 7 * 86400), end,
    });
  });

  test('this month starts on its first day, in local time', () => {
    const p = new URLSearchParams(machineQuery('chart=cost&range=this-month', now));
    expect(p.get('start')).toBe(String(new Date(2027, 0, 1).getTime() / 1000));
    expect(p.get('end')).toBe(end);
  });

  test('a custom range keeps its own window', () => {
    const p = new URLSearchParams(machineQuery('chart=cost&start=5&end=9', now));
    expect([p.get('start'), p.get('end')]).toEqual(['5', '9']);
  });
});

describe('loadUsage', () => {
  const head = { range: 'custom', chart: 'cost', group: 'project', start: 0, end: 7200, bucket_seconds: 3600, bucket_starts: [0, 3600] };
  const machine = (id, label, value, extra) => ({
    daemon_id: id, daemon_label: label, state: 'included', series: [{ ts: 0, project: 'app', value }], totals: { app: value }, ...extra,
  });
  const own = machine('me', 'studio', 2, { self: true });
  const box = machine('box', 'build-box', 3);
  const plain = { ...head, total: 1, series: [], top_contributors: [] }; // at another cost than `own`
  const relay = { url: 'http://relay:1', token: 'secret', connected: true, daemons: [] };
  const query = 'chart=cost&group=project&range=day&forecast=false&cost_basis=plan';

  let asked;
  let answers; // what each of the three requests gets: a value, a status, or an error
  beforeEach(() => {
    asked = [];
    answers = { plain, own: { ...head, machines: [own] }, relay: { ...head, machines: [machine('me', 'studio', 2), box] } };
    vi.stubGlobal('fetch', async (url, options) => {
      const kind = url.startsWith('/') ? (url.includes('by_machine=1') ? 'own' : 'plain') : 'relay';
      asked.push({ kind, url, options });
      const answer = answers[kind];
      if (answer instanceof Error) throw answer;
      const status = typeof answer === 'number' ? answer : 200;
      return { ok: status === 200, status, json: async () => answer };
    });
  });
  const load = (o = {}) => loadUsage({
    query, range: 'day', forecast: false, relay, deselected: new Set(), memory: newMachineMemory(), ...o,
  });
  const kinds = () => asked.map((a) => a.kind).sort();

  test('without a relay it is the one request and the one answer of before', async () => {
    const r = await load({ relay: null });
    expect(asked).toEqual([{ kind: 'plain', url: '/api/v1/history?' + query, options: undefined }]);
    expect(r).toEqual({ data: plain, list: [], problem: '' });
  });

  test('both are asked for the same window, and only the relay gets the token', async () => {
    const r = await load();
    expect(r.data.total).toBe(5);
    expect(kinds()).toEqual(['own', 'relay']);
    const [mine, theirs] = ['own', 'relay'].map((k) => asked.find((a) => a.kind === k));
    expect(theirs.url).toBe('http://relay:1' + mine.url);
    expect(theirs.options.headers).toEqual({ Authorization: 'Bearer secret' });
    expect(mine.options?.headers).toBeUndefined();
    expect(mine.url).not.toContain('secret');
    expect(theirs.url).not.toContain('secret');
  });

  test('with only this machine selected it is the plain answer, at the cost setting', async () => {
    const r = await load({ deselected: new Set(['box']) });
    expect(r.data).toEqual(plain);
    expect(asked.find((a) => a.kind === 'plain').url).toContain('cost_basis=plan');
    expect(r.list.map((m) => m.id)).toEqual(['me', 'box']);
  });

  test('a selected machine without figures still sets the API token price', async () => {
    answers.relay = { ...head, machines: [{ daemon_id: 'box', daemon_label: 'build-box', state: 'offline' }] };
    const r = await load();
    expect(kinds()).toEqual(['own', 'relay']);
    expect(r.data.total).toBe(2);
  });

  test('a relay without a connection is not asked', async () => {
    const r = await load({ relay: { ...relay, connected: false } });
    expect(kinds()).toEqual(['own', 'plain']);
    expect(r).toMatchObject({ data: plain, problem: 'not_connected' });
  });

  test.each([[401, 'refused'], [403, 'refused'], [404, 'no_history'], [503, 'no_history'], [500, 'no_answer'], [400, 'no_answer'], [new Error('down'), 'no_answer'], [{ total: 1 }, 'no_history']])(
    'relay answers %s: %s', async (answer, problem) => {
      answers.relay = answer;
      expect(await load()).toMatchObject({ data: plain, problem });
    });

  test('the machines of the last answer, and those of the live list, stay known when the relay does not answer', async () => {
    const memory = newMachineMemory();
    await load({ memory });
    answers.relay = new Error('down');
    const r = await load({ memory, relay: { ...relay, daemons: [{ daemon_id: 'new', daemon_label: 'new-box' }, { daemon_id: 'me', daemon_label: 'studio' }] } });
    expect(r.list.map((m) => [m.id, m.state])).toEqual([['me', 'included'], ['box', 'no_answer'], ['new', 'no_answer']]);
    expect(r.data.total).toBe(2); // at the API token price: two others are selected
    const other = await load({ memory, relay: { ...relay, url: 'http://other:1' } });
    expect(other.list.map((m) => m.id), 'the machines of another relay').toEqual(['me']);
  });

  test('a daemon from before by_machine shows its own figures only', async () => {
    answers.own = { ...plain, total: 9 };
    const r = await load();
    expect(r).toMatchObject({ data: plain, problem: 'own_too_old' });
    expect(r.list).toHaveLength(1);
  });

  test('a daemon that does not answer is missing, the others count', async () => {
    const memory = newMachineMemory();
    await load({ memory });
    answers.own = new Error('down');
    const r = await load({ memory });
    expect(r.list.map((m) => [m.name, m.state])).toEqual([['studio (this machine)', 'own_no_answer'], ['build-box', 'included']]);
    expect(r.data.total).toBe(3);
  });

  test('nothing answers: there is no data, and not an empty chart', async () => {
    Object.assign(answers, { own: new Error('down'), relay: new Error('down'), plain: new Error('down') });
    expect((await load()).data).toBeNull();
    expect((await load({ relay: null })).data).toBeNull();
  });

  describe('a page that a relay serves', () => {
    beforeEach(() => { answers.plain = 400; answers.own = answers.relay; });

    test('without a relay in the settings, it shows the machines of its own address', async () => {
      const memory = newMachineMemory();
      const r = await load({ relay: null, memory });
      expect(kinds()).toEqual(['own', 'plain']);
      expect(r.data.total).toBe(5);
      expect(r.list.map((m) => [m.name, m.own])).toEqual([['build-box', false], ['studio', false]]);
      asked.length = 0;
      await load({ relay: null, memory });
      expect(kinds(), 'it is known from then on').toEqual(['own']);
    });

    test('with that relay in the settings, no machine counts twice', async () => {
      expect((await load()).data.total).toBe(5);
    });

    test('its own address wants a token that only the settings have', async () => {
      answers.own = 401;
      const memory = newMachineMemory();
      const r = await load({ memory });
      expect(r.data.total).toBe(5);
      expect(r.list.some((m) => m.own)).toBe(false);
      expect(memory.originIsRelay, 'so the other charts can say why they are not there').toBe(true);
    });
  });
});
