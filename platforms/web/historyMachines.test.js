// History over several machines (#2385). The cases are
// snapshots/historyMachinesCases.json, which
// platforms/macos/Tests/HistoryMachinesTests.swift reads too, so neither client can
// be changed alone. core/cmd/irrlichd/history_machines_cases_test.go holds the
// figures in it to the daemon's rules.
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { pathToFileURL } from 'node:url';
import { beforeEach, describe, expect, test, vi } from 'vitest';
import {
  MACHINES_TEXT, TRAILING_DAYS, combineMachines, loadUsage, machineList, machineQuery, machineReason, machinesNote, machinesTotal,
  newMachineMemory,
} from './historyMachines.js';
import table from './snapshots/historyMachinesCases.json';

const rules = { combineMachines, machineList, machineReason, machinesNote, machinesTotal };

function checkCase(c, r = rules) {
  const list = r.machineList(c);
  const deselected = new Set(c.deselected);
  expect(list.map((m) => ({ id: m.id, name: m.name, own: m.own, reason: r.machineReason(m, 'UTC') }))).toEqual(c.want.machines);
  const problem = c.problem || c.relay.problem;
  const note = r.machinesNote(list, deselected, { chart: c.head.chart, problem, timeZone: 'UTC' });
  expect(note).toEqual(c.want.note);
  expect(r.machinesTotal('$1.00', note)).toBe(c.want.total);
  const selected = list.filter((m) => !deselected.has(m.id));
  expect(r.combineMachines(c.head, selected, { range: 'week', forecast: c.forecast })).toEqual(c.want.data);
}

describe('the shared cases', () => {
  test.each(table.cases)('$name', (c) => checkCase(c));

  // Each rule broken on purpose, in a copy of the module. The cases have to notice,
  // or they would hold neither client to it.
  describe('notice when', () => {
    const source = readFileSync(resolve(__dirname, 'historyMachines.js'), 'utf8')
      .replaceAll("from './", "from '" + pathToFileURL(__dirname) + '/'); // the copy has no folder
    const mutant = async (from, to) => {
      expect(source.split(from), 'the text to change is there once').toHaveLength(2);
      return import(/* @vite-ignore */ 'data:text/javascript;base64,' + Buffer.from(source.replace(from, () => to)).toString('base64'));
    };
    const failing = (r) => table.cases.filter((c) => { try { checkCase(c, r); return false; } catch { return true; } }).length;

    test('nothing is changed: no case fails', async () => {
      expect(failing(await mutant('// The text of a total', '// the text of a total'))).toBe(0);
    });

    test.each([
      ['this machine counts twice', "others.filter((m) => m.daemon_id !== own?.daemon_id)", 'others.filter(() => true)'],
      ['a missing machine is not named', 'const missing = selected.filter((m) => !m.values);', 'const missing = [];'],
      ['a missing machine is named without its reason', "m.name + ' (' + machineReason(m, timeZone) + ')'", 'm.name'],
      ['the relay that does not answer is not named', "left = MACHINES_TEXT.othersMissing + REASONS[problem];", ''],
      ['an incomplete total looks complete', "(note?.incomplete ? '≥ ' : '')", "''"],
      ['a total of nothing looks like a figure', "if (note?.empty) return '—';", ''],
      ['the chart does not name the price', "else if (COST_CHARTS.has(chart)) included", 'else if (false) included'],
      ['a state from a newer relay has no reason', 'REASONS[m.state] || MACHINES_TEXT.unknown', "REASONS[m.state] || ''"],
      ['two machines of one name look the same', "if (count.get(m.name) > 1)", 'if (false)'],
      ['a machine that is not selected is asked for', 'const selected = list.filter((m) => !deselected.has(m.id));\n  const others', 'const selected = list;\n  const others'],
    ])('%s', async (_, from, to) => {
      expect(failing(await mutant(from, to))).toBeGreaterThan(0);
    });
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
      if (answer instanceof Error || answer instanceof DOMException) throw answer;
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

  test.each([[401, 'refused'], [403, 'refused'], [404, 'no_history'], [503, 'no_history'], [500, 'no_answer'], [400, 'no_answer'], [new DOMException('', 'TimeoutError'), 'no_answer'], [{ total: 1 }, 'no_history']])(
    'relay answers %s: %s', async (answer, problem) => {
      answers.relay = answer;
      expect(await load()).toMatchObject({ data: plain, problem });
    });

  // A relay from before the history sends no header that lets a page on another
  // address read its 404, so the browser gives the page a TypeError instead.
  test('a relay that is connected and whose answer the browser holds back sends no history', async () => {
    answers.relay = new TypeError('Failed to fetch');
    expect(await load()).toMatchObject({ data: plain, problem: 'no_history' });
  });

  test('a relay that does not finish its answer is given up after 15 seconds', async () => {
    const timeout = vi.spyOn(AbortSignal, 'timeout');
    await load();
    expect(timeout.mock.calls).toEqual([[15000]]);
    expect(asked.find((a) => a.kind === 'relay').options.signal).toBe(timeout.mock.results[0].value);
    timeout.mockRestore();
  });

  const with1 = (o) => ({ ...head, machines: [{ ...box, ...o }] });
  test.each([
    ['null', null], ['a text', 'x'], ['a machine that is null', { ...head, machines: [null] }], ['machines that are no list', { ...head, machines: {} }],
    ['a label that is a number', with1({ daemon_label: 5 })], ['no id', with1({ daemon_id: undefined })], ['no state', with1({ state: undefined })],
    ['a total that is a text', with1({ totals: { app: '3' } })], ['a negative total', with1({ totals: { app: -1e300 } })],
    ['a total without end', with1({ totals: { app: 1e300 } })], ['a series that is no list', with1({ series: {} })],
    ['a value that is null', with1({ series: [{ ts: 0, project: 'app', value: null }] })], ['a name that is a number', with1({ series: [{ ts: 0, project: 7, value: 1 }] })],
    ['a time out of reach', with1({ series: [{ ts: 9e18, project: 'app', value: 1 }] })], ['a split without numbers', with1({ token_split: {} })],
    ['no buckets', { ...head, bucket_starts: undefined, machines: [box] }], ['a bucket of no length', { ...head, bucket_seconds: 0, machines: [box] }],
    ['a start out of reach', { ...head, start: -9e18, machines: [box] }],
  ])('a broken relay does not take the figures of this machine with it: %s', async (_, answer) => {
    answers.relay = answer;
    expect(await load()).toMatchObject({ data: plain, problem: 'no_answer' });
    answers.own = new Error('down');
    expect((await load()).data, 'nor is it drawn without them').toBeNull();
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

    test.each([location.origin, location.origin.replace('localhost', '127.0.0.1')])('its own address wants a token that only the settings have, for %s', async (url) => {
      answers.own = 401;
      const memory = newMachineMemory();
      const r = await load({ memory, relay: { ...relay, url } });
      expect(r.list.map((m) => m.id)).toEqual(['box', 'me']);
      expect(r.data.total).toBe(5);
      expect(r.list.some((m) => m.own)).toBe(false);
      expect(memory.originIsRelay, 'so the other charts can say why they are not there').toBe(true);
    });

    describe('with another relay in the settings', () => {
      const laptop = machine('lap', 'laptop', 7);
      const reasons = (r) => r.list.map((m) => [m.name, machineReason(m)]);
      beforeEach(() => {
        answers.own = { ...head, machines: [box] };
        answers.relay = { ...head, machines: [laptop] };
      });

      test('the machines of both count, each once', async () => {
        answers.relay = { ...head, machines: [laptop, { ...box, state: 'offline', series: null, totals: null }] };
        const r = await load();
        expect(r.data.total).toBe(10);
        expect(reasons(r)).toEqual([['build-box', ''], ['laptop', '']]);
      });

      test.each([['its own relay', 'own', 'build-box', 7], ['the other relay', 'relay', 'laptop', 3]])('%s goes away: its machines are named', async (_, kind, name, total) => {
        const memory = newMachineMemory();
        await load({ memory });
        answers[kind] = 500;
        const r = await load({ memory });
        expect(r.data.total).toBe(total);
        expect(reasons(r).find(([n]) => n === name)).toEqual([name, 'the relay does not answer']);
        expect(machinesNote(r.list, new Set(), { chart: 'cost', problem: r.problem }).incomplete).toBe(true);
      });

      test.each([
        ['own', 401, 'the machines of localhost:3000', 'the relay refused the token', 7], ['relay', 401, 'the machines of relay:1', 'the relay refused the token', 3],
      ])('%s answers %s from the start: its machines are missing, whatever their names are', async (kind, status, name, reason, total) => {
        answers[kind] = status;
        const r = await load();
        expect(r.data.total).toBe(total);
        expect(reasons(r)).toContainEqual([name, reason]);
      });

      test.each([['http://relay:1', 'relay:1'], ['http://not an address', 'not an address'], ['https://name:secret@relay/x', 'relay']])('the other relay is not connected: %s', async (url, name) => {
        const r = await load({ relay: { ...relay, url, connected: false } });
        expect(reasons(r)).toEqual([['build-box', ''], ['the machines of ' + name, 'the relay is not connected']]);
      });
    });
  });
});
