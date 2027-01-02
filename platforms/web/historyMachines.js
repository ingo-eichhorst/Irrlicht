// History over several machines (#2385): which machines there are, what the
// selected ones add up to, and which of them are missing.
//
// The daemon and the relay answer GET /api/v1/history?by_machine=1 machine by
// machine and add nothing up, because the choice of machines is the reader's.
// So the sum is made here. combineMachines returns the daemon's own answer form,
// finished by the daemon's rules (core/cmd/irrlichd/history_response.go), and the
// tab draws it like any other answer.
//
// platforms/macos/Irrlicht/Models/HistoryMachines.swift does the same in the app.
// Both are held to snapshots/historyMachinesCases.json, by historyMachines.test.js
// here and by HistoryMachinesTests.swift there. history_machines_cases_test.go
// holds the figures in that file to the daemon's rules.

// Why a machine has no figures. The first five are states of the relay's answer
// (core/adapters/inbound/history/by_machine.go). With the others there is no
// answer.
const REASONS = {
  loading: 'its history is still loading',
  offline: 'offline',
  not_shared: 'it does not share its history',
  too_old: 'its Irrlicht is too old to share history',
  too_much: 'too much history for the relay',
  not_connected: 'the relay is not connected',
  no_answer: 'the relay does not answer',
  no_history: 'the relay sends no history',
  refused: 'the relay refused the token',
  own_no_answer: 'no answer',
  own_too_old: 'the Irrlicht daemon of this machine is too old',
};

export const MACHINES_TEXT = {
  ...REASONS,
  unknown: 'no figures', // a state from a newer relay
  own: 'this machine',
  ownOnly: 'This machine only',
  none: 'No machine is selected',
  noFigures: 'No figures from the selected machines',
  price: 'at the API token price',
  missing: 'Not included: ',
  othersMissing: 'Other machines are not included: ',
};

const INCLUDED = 'included';
const RELAY_TIMEOUT_MS = 15000;
// The trailing ranges in days. They are the daemon's (TrailingSeconds in
// core/adapters/inbound/history/request.go): the daemon and the relay have to
// answer for the same window, so the request names it.
export const TRAILING_DAYS = { day: 1, week: 7, month: 30, year: 365 };
const NAMES_IN_A_LINE = 3;
const TOP_CONTRIBUTORS = 5;
const UNKNOWN_MIN_SHARE = 0.1;
const MAX_FORECAST_BUCKETS = 60;
// The charts that measure USD.
const USD_CHARTS = new Set(['cost', 'models', 'providers']);

// "Jan 2, 2027 09:00"
function timeText(ts, timeZone) {
  const at = new Date(ts * 1000);
  return at.toLocaleDateString('en-US', { month: 'short', day: 'numeric', year: 'numeric', timeZone }) + ' '
    + at.toLocaleTimeString('en-GB', { hour: '2-digit', minute: '2-digit', hourCycle: 'h23', timeZone });
}

// The order of Go's strings, which are bytes of UTF-8. JavaScript's own order
// differs for characters beyond U+FFFF.
function compareNames(a, b) {
  const x = [...a];
  const y = [...b];
  for (let i = 0; i < x.length && i < y.length; i++) {
    if (x[i] !== y[i]) return x[i].codePointAt(0) - y[i].codePointAt(0);
  }
  return x.length - y.length;
}

// machineList puts this machine first, then the others by name. Each machine is
// there once, also when it comes from its own daemon and from the relay.
//
// own is this machine in its daemon's answer, `{ state }` without such an answer,
// or null on a page that no daemon serves. relay is the relay's answer, or
// `{ problem }`. known are the machines to name while the relay has no answer.
export function machineList({ own, relay, known = [] }) {
  const others = relay.machines || known.map((k) => ({ ...k, state: relay.problem }));
  const list = others.filter((m) => m.daemon_id !== own?.daemon_id).map((m) => entry(m, false));
  list.sort((a, b) => compareNames(a.name, b.name) || compareNames(a.id, b.id));
  if (own) list.unshift(entry(own, true));
  const count = new Map();
  for (const m of list) count.set(m.name, (count.get(m.name) || 0) + 1);
  for (const m of list) if (count.get(m.name) > 1) m.name += ' ' + m.id.slice(0, 8);
  return list;
}

function entry(m, own) {
  const label = m.daemon_label || m.daemon_id;
  let name = label;
  if (own) name = label ? label + ' (' + MACHINES_TEXT.own + ')' : 'This machine';
  return { id: m.daemon_id || '', name, own, state: m.state, lastContact: m.last_contact || 0, values: m.state === INCLUDED ? m : null };
}

// Why the machine is missing, '' for one with figures.
export function machineReason(m, timeZone) {
  if (m.values) return '';
  const reason = REASONS[m.state] || MACHINES_TEXT.unknown;
  return m.lastContact ? reason + ', last contact ' + timeText(m.lastContact, timeZone) : reason;
}

function names(list) {
  const more = list.length - NAMES_IN_A_LINE;
  return list.slice(0, NAMES_IN_A_LINE).join(', ') + (more > 0 ? ' and ' + more + ' more' : '');
}

// What stands at the chart about its machines. `incomplete` marks a total that
// more machines belong to. `empty` says why there is nothing to add up. problem
// says why the relay gave no answer. It counts only while no other machine is
// known: a known one is named.
export function machinesNote(list, deselected, { chart, problem = '', timeZone } = {}) {
  const selected = list.filter((m) => !deselected.has(m.id));
  const others = list.some((m) => !m.own);
  const withFigures = selected.filter((m) => m.values);
  const missing = selected.filter((m) => !m.values);
  let included = 'Machines: ' + names(withFigures.map((m) => m.name));
  if (!selected.length) included = MACHINES_TEXT.none;
  else if (selected.every((m) => m.own)) included = MACHINES_TEXT.ownOnly;
  else if (!withFigures.length) included = MACHINES_TEXT.noFigures;
  else if (USD_CHARTS.has(chart)) included += ' · ' + MACHINES_TEXT.price;
  let left = '';
  if (missing.length) {
    left = MACHINES_TEXT.missing + names(missing.map((m) => m.name + ' (' + machineReason(m, timeZone) + ')'));
  } else if (problem && !others && selected.length) {
    left = MACHINES_TEXT.othersMissing + REASONS[problem];
  }
  return { included, missing: left, incomplete: left !== '', empty: withFigures.length ? '' : included };
}

// The text of a total, which has to show that it is not the whole.
export function machinesTotal(text, note) {
  if (note?.empty) return '—';
  return (note?.incomplete ? '≥ ' : '') + text;
}

// The keys that more than one machine has.
function sharedKeys(machines) {
  const seen = new Set();
  const shared = new Set();
  for (const m of machines) {
    for (const key of Object.keys(m.values.totals || {})) {
      if (seen.has(key)) shared.add(key);
      seen.add(key);
    }
  }
  return shared;
}

// addUp returns Map(name → { total, buckets }) over the machines. A project has
// one name on every machine, a session does not: two machines can have a process
// with the same number.
function addUp(head, machines) {
  const keys = new Map();
  const at = (name) => {
    if (!keys.has(name)) keys.set(name, { total: 0, buckets: new Array(head.bucket_starts.length).fill(0) });
    return keys.get(name);
  };
  const ambiguous = head.group === 'session' ? sharedKeys(machines) : new Set();
  for (const m of machines) {
    const nameOf = (key) => (ambiguous.has(key) ? key + ' · ' + m.name : key);
    for (const [key, value] of Object.entries(m.values.totals || {})) at(nameOf(key)).total += value;
    for (const p of m.values.series || []) {
      // By its time, so a machine whose buckets have another width still counts.
      const i = Math.floor((p.ts - head.start) / head.bucket_seconds);
      if (i >= 0 && i < head.bucket_starts.length) at(nameOf(p.project)).buckets[i] += p.value;
    }
  }
  return keys;
}

// The rows without a value on the group axis become "unknown" when they are a
// tenth of all or more, and else they are left out.
function resolveUnknown(keys) {
  const unknown = keys.get('');
  if (!unknown) return;
  let all = 0;
  for (const k of keys.values()) all += k.total;
  keys.delete('');
  if (all > 0 && unknown.total / all >= UNKNOWN_MIN_SHARE) keys.set('unknown', unknown);
}

function forecastOf(head, total) {
  const n = head.bucket_starts.length;
  const horizon = Math.min(Math.max(Math.floor(n / 5), 1), MAX_FORECAST_BUCKETS);
  const rate = total / n;
  const series = [];
  for (let k = 1; k <= horizon; k++) series.push({ ts: head.bucket_starts[n - 1] + k * head.bucket_seconds, value: rate });
  return { projected: total + rate * horizon, basis: 'linear', horizon_buckets: horizon, series };
}

// combineMachines adds the selected machines up to one answer in the daemon's
// form. head is an answer by machine: its window, chart and group are the same
// for all. `machines` in the result says what it consists of, for the export.
export function combineMachines(head, selected, { range, forecast }) {
  const included = selected.filter((m) => m.values);
  const keys = addUp(head, included);
  resolveUnknown(keys);
  const order = [...keys.keys()].sort((a, b) => keys.get(b).total - keys.get(a).total || compareNames(a, b));
  const data = {
    range, chart: head.chart, group: head.group, start: head.start, end: head.end,
    bucket_seconds: head.bucket_seconds, bucket_starts: head.bucket_starts,
    total: order.reduce((sum, key) => sum + keys.get(key).total, 0),
    series: order.flatMap((key) => keys.get(key).buckets
      .map((value, i) => ({ ts: head.bucket_starts[i], project: key, value })).filter((p) => p.value !== 0)),
    top_contributors: order.slice(0, TOP_CONTRIBUTORS).map((key) => ({ label: key, value: keys.get(key).total })),
    machines: selected.map((m) => ({ daemon_id: m.id, name: m.name, state: m.state })),
  };
  if (head.scope) data.scope = head.scope;
  const splits = included.map((m) => m.values.token_split).filter(Boolean);
  if (splits.length) {
    const sum = (kind) => splits.reduce((n, s) => n + s[kind], 0);
    data.token_split = { input: sum('input'), output: sum('output'), cache: sum('cache') };
  }
  if (forecast && USD_CHARTS.has(head.chart) && data.total > 0 && head.bucket_starts.length) data.forecast = forecastOf(head, data.total);
  return data;
}

// machineQuery is the request that the daemon and the relay both get: that of the
// tab, with the window in seconds and without what only the daemon can answer.
export function machineQuery(tabQuery, now = new Date()) {
  const p = new URLSearchParams(tabQuery);
  const range = p.get('range');
  for (const name of ['range', 'forecast', 'cost_basis']) p.delete(name);
  if (range) {
    const end = Math.floor(now.getTime() / 1000);
    const start = range === 'this-month'
      ? Math.floor(new Date(now.getFullYear(), now.getMonth(), 1).getTime() / 1000)
      : end - TRAILING_DAYS[range] * 86400;
    p.set('start', String(start));
    p.set('end', String(end));
  }
  p.set('by_machine', '1');
  return p.toString();
}

// ask returns the answer, or `{ problem }`.
async function ask(url, options) {
  try {
    const r = await fetch(url, options);
    if (r.status === 401 || r.status === 403) return { problem: 'refused' };
    // 404 from a relay before this route, 503 from one without a dashboard.
    if (r.status === 404 || r.status === 503) return { problem: 'no_history' };
    return r.ok ? await r.json() : { problem: 'no_answer' };
  } catch (e) {
    console.debug('irrlicht: no history from ' + url.split('?')[0], e);
    return { problem: 'no_answer' };
  }
}

// A relay without a connection is not asked: the request would only run into its
// time limit.
async function askRelay(relay, query) {
  if (!relay.connected) return { problem: 'not_connected' };
  const stop = new AbortController();
  const timer = setTimeout(() => stop.abort(), RELAY_TIMEOUT_MS);
  const answer = await ask(relay.url + '/api/v1/history?' + query, {
    signal: stop.signal, headers: relay.token ? { Authorization: 'Bearer ' + relay.token } : {},
  });
  clearTimeout(timer);
  return answer.problem || Array.isArray(answer.machines) ? answer : { problem: 'no_history' };
}

// newMachineMemory is what stays known from one request to the next.
export function newMachineMemory() {
  return { own: {}, known: [], relayUrl: '', originIsRelay: false };
}

// loadMachines asks the page's own address and the relay. It returns the machines
// (see machineList), why there is no answer from the relay, and an answer whose
// window holds for all, null without any.
async function loadMachines(query, relay, memory) {
  const [origin, remote] = await Promise.all([ask('/api/v1/history?' + query), relay && askRelay(relay, query)]);
  if (relay && relay.url !== memory.relayUrl) Object.assign(memory, { known: [], relayUrl: relay.url });
  const self = origin.machines?.find((m) => m.self);
  if (!origin.problem && !origin.machines) {
    // A daemon from before by_machine answers in its plain form. It gives no id, so
    // a machine of the relay could be this one, and count twice.
    return { list: machineList({ own: { state: INCLUDED }, relay: { machines: [] } }), problem: 'own_too_old', head: null };
  }
  // A daemon asks for no token, so the page comes from a relay that does.
  if (origin.problem === 'refused') memory.originIsRelay = true;
  let own = null;
  let others = remote || origin;
  if (self) own = memory.own = { ...self };
  else if (origin.machines) {
    memory.originIsRelay = true;
    others = { ...origin, machines: [...new Map([...origin.machines, ...(remote?.machines || [])].map((m) => [m.daemon_id, m])).values()] };
  } else if (!memory.originIsRelay) own = { ...memory.own, state: 'own_no_answer' };
  for (const d of relay?.daemons || []) if (!memory.known.some((k) => k.daemon_id === d.daemon_id)) memory.known.push(d);
  if (others.machines) memory.known = others.machines.map(({ daemon_id, daemon_label }) => ({ daemon_id, daemon_label }));
  return {
    list: machineList({ own, relay: others, known: memory.known }),
    problem: others.problem || '',
    head: [origin, others].find((a) => a.machines) || null,
  };
}

async function plainAnswer(query) {
  const r = await fetch('/api/v1/history?' + query).catch(() => null);
  return { status: r?.status, data: r?.ok ? await r.json().catch(() => null) : null };
}

// loadUsage gets what a Usage chart shows: `data` in the daemon's form, null when
// it could not be loaded, and the machines to choose from. Without a relay that is
// the daemon's answer and no machines. With only this machine selected it is that
// answer too, at the cost setting of the reader. As soon as another machine is
// selected, every machine counts at the API token price, because the share of a
// plan does not reach the relay.
export async function loadUsage({ query, range, forecast, relay, deselected, memory }) {
  if (!relay && !memory.originIsRelay) {
    const plain = await plainAnswer(query);
    // 400 is a relay that serves this page: it answers only by machine.
    if (plain.status !== 400) return { data: plain.data, list: [], problem: '' };
  }
  const { list, problem, head } = await loadMachines(machineQuery(query), relay, memory);
  const selected = list.filter((m) => !deselected.has(m.id));
  const ownOnly = selected.length > 0 && selected.every((m) => m.own);
  let data = null;
  if (ownOnly && selected[0].values) data = (await plainAnswer(query)).data;
  else if (head) data = combineMachines(head, selected, { range, forecast });
  return { data, list, problem };
}

// renderMachinesMenu fills the choice of machines: a checkbox for each, with the
// reason at one that has no figures.
export function renderMachinesMenu(details, list, deselected, onToggle) {
  const selected = list.filter((m) => !deselected.has(m.id)).length;
  details.querySelector('summary').textContent = selected === list.length ? 'All ' + list.length : selected + ' of ' + list.length;
  details.querySelector('.menu').replaceChildren(...list.map((m) => {
    const label = document.createElement('label');
    const box = document.createElement('input');
    box.type = 'checkbox';
    box.checked = !deselected.has(m.id);
    box.addEventListener('change', () => onToggle(m.id, box.checked));
    const name = document.createElement('span');
    name.textContent = m.name;
    label.append(box, name);
    const reason = machineReason(m);
    if (reason) {
      const why = document.createElement('span');
      why.className = 'history-machine-reason';
      why.textContent = reason;
      label.append(why);
    }
    return label;
  }));
}

// renderMachinesNote writes what machinesNote says, or nothing for null.
export function renderMachinesNote(el, note) {
  el.hidden = !note;
  const [included, missing] = el.children;
  included.textContent = note?.included || '';
  missing.textContent = note?.missing || '';
}
