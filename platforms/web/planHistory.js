import { planAccountLabel } from './planLabels.js';

// The chart "Plans" (#2378): how well each subscription was used in the past.
// The daemon works out every figure (GET /api/v1/history?chart=plans); this file
// says them in words and draws them.
//
// platforms/macos/Irrlicht/Models/PlanHistory.swift says the same in the app.
// Both are held to snapshots/planHistoryCases.json, by planHistory.test.js here
// and by PlanHistoryTests.swift there.

export const PLAN_HISTORY_TEXT = {
  running: 'Running window, not in the average',
  gap: 'No reading',
  atLeast: '≥ means at least: no reading is stored from the last hour of the window, so more may have been used.',
  unconfirmed: 'These readings name no account, so they can come from more than one.',
  noLog: 'Nothing is recorded: the Irrlicht daemon cannot store the readings of your plans.',
};

const quotaScopeLimit = 'limit'; // session.QuotaScopeLimit

// The date formats per time zone. They are kept because making one costs far more
// than using it, and a year of short windows has thousands of dates.
const formats = new Map();
function formatsFor(timeZone) {
  if (!formats.has(timeZone)) {
    formats.set(timeZone, {
      date: new Intl.DateTimeFormat('en-US', { month: 'short', day: 'numeric', year: 'numeric', timeZone }),
      time: new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit', hourCycle: 'h23', timeZone }),
    });
  }
  return formats.get(timeZone);
}

// "Dec 10, 2026", and with a time "Dec 10, 2026 09:00".
function dateText(ts, timeZone) { return formatsFor(timeZone).date.format(ts * 1000); }
function timeText(ts, timeZone) { return dateText(ts, timeZone) + ' ' + formatsFor(timeZone).time.format(ts * 1000); }

function count(n, one, many) { return (n || 'No') + ' ' + (n > 1 ? many : one); }

// "≥41%". The daemon sends a figure with one decimal at most.
function planPercent(percent, atLeast) { return (atLeast ? '≥' : '') + percent + '%'; }

// "7-day windows". Codex reports 10079 minutes for 10080.
function windowsText(minutes) {
  const hours = Math.round(minutes / 60);
  return (hours % 24 === 0 ? hours / 24 + '-day' : hours + '-hour') + ' windows';
}

function windowText(w, timeZone) {
  const used = (w.at_least ? 'at least ' : '') + w.used_percent + '% used' + (w.running ? ' so far' : '');
  return timeText(w.start, timeZone) + ' – ' + timeText(w.end, timeZone) + ': ' + used
    + ', last reading ' + timeText(w.last_reading, timeZone);
}

// Everything the chart says about one subscription. `average` is the figure for
// the side panel, '—' without a finished window.
export function planBlock(s, timeZone) {
  const label = planAccountLabel({ provider: s.provider, account_ref: s.account_ref, product: s.product || s.plan_type });
  const hasAverage = typeof s.average_percent === 'number';
  const note = [
    s.account_ref ? '' : PLAN_HISTORY_TEXT.unconfirmed,
    s.filled_in_until ? 'Readings up to ' + dateText(s.filled_in_until, timeZone) + ' are from old session files.' : '',
  ];
  return {
    label: label + (s.quota_scope === quotaScopeLimit ? ' · Limit ' + s.quota_id : ''),
    length: windowsText(s.window_minutes),
    average: hasAverage ? planPercent(s.average_percent, s.average_at_least) : '—',
    summary: [
      hasAverage ? 'Average ' + (s.average_at_least ? 'at least ' : '') + s.average_percent + '%' : 'No finished window',
      count(s.full_windows, 'window', 'windows') + ' reached 100%',
      count(s.days_without_reading, 'day', 'days') + ' without a reading',
      'Readings since ' + dateText(s.first_reading, timeZone),
    ].join(' · '),
    note: note.filter(Boolean).join(' '),
    windows: s.windows.map((w) => ({ label: planPercent(w.used_percent, w.at_least), text: windowText(w, timeZone) })),
    gaps: s.gaps.map((g) => timeText(g.start, timeZone) + ' – ' + timeText(g.end, timeZone) + ': no reading'),
  };
}

// What the chart says in place of subscriptions, '' when there are some.
export function planHistoryEmptyText(data, timeZone) {
  if (data.subscriptions.length) return '';
  if (!data.recording_since) return PLAN_HISTORY_TEXT.noLog;
  return 'Recording since ' + dateText(data.recording_since, timeZone)
    + '. No agent has reported yet how much of a plan is used.';
}

// One row per window and per gap. A gap has no percentage.
export function planHistoryCsvLines(data, cell) {
  const iso = (ts) => new Date(ts * 1000).toISOString();
  const lines = ['provider,account_ref,limit,kind,start,end,used_percent,at_least,running'];
  for (const s of data.subscriptions) {
    const who = [s.provider, s.account_ref || '', s.quota_id || ''].map(cell);
    const spans = [
      ...s.windows.map((w) => [w.start, 'window', iso(w.start), iso(w.end), w.used_percent, !!w.at_least, !!w.running]),
      ...s.gaps.map((g) => [g.start, 'gap', iso(g.start), iso(g.end), '', '', '']),
    ].sort((a, b) => a[0] - b[0]);
    for (const [, ...span] of spans) lines.push([...who, ...span].join(','));
  }
  return lines;
}

function element(className, text, title, tag = 'div') {
  const el = document.createElement(tag);
  el.className = className;
  if (text) el.textContent = text;
  if (title) el.title = title;
  return el;
}

// A piece of the time axis, cut off at the ends of the range.
function spanElement(className, span, range, title) {
  const el = element(className, '', title);
  const at = (ts) => 100 * (Math.min(Math.max(ts, range.start), range.end) - range.start) / (range.end - range.start);
  el.style.left = at(span.start) + '%';
  el.style.width = at(span.end) - at(span.start) + '%';
  return el;
}

function windowElement(w, text, range) {
  const el = spanElement('plan-window', w, range, text.text);
  el.classList.toggle('running', !!w.running);
  el.classList.toggle('full', w.used_percent >= 100);
  const track = element('plan-track');
  const fill = element('plan-fill');
  fill.style.height = w.used_percent + '%';
  track.append(fill);
  el.append(element('plan-percent', text.label), track);
  return el;
}

function blockElement(s, range) {
  const text = planBlock(s);
  const head = element('plan-head');
  head.append(element('plan-name', text.label), element('plan-length', text.length));
  const plot = element('plan-plot');
  plot.setAttribute('role', 'img');
  plot.setAttribute('aria-label', text.label + ': ' + text.summary);
  plot.append(
    ...s.windows.map((w, i) => windowElement(w, text.windows[i], range)),
    ...s.gaps.map((g, i) => {
      const gap = spanElement('plan-gap', g, range, text.gaps[i]);
      const label = element('plan-gap-text');
      label.append(element('', PLAN_HISTORY_TEXT.gap, '', 'span'));
      gap.append(label);
      return gap;
    }),
  );
  const axis = element('plan-axis');
  axis.append(element('', dateText(range.start)), element('', dateText(range.end)));
  const block = element('plan-block');
  block.append(head, plot, axis, element('plan-summary', text.summary));
  if (text.note) block.append(element('plan-note', text.note));
  return block;
}

// Fills host with one block per subscription, or with the reason for none.
export function renderPlanHistory(host, data) {
  formats.clear(); // the computer may have moved to another time zone
  const empty = planHistoryEmptyText(data);
  host.replaceChildren(...(empty ? [element('plan-empty', empty)] : data.subscriptions.map((s) => blockElement(s, data))));
}

// Fills the side panel: every subscription with its average, then what the marks
// mean. Without an answer it shows no figure, and none of the answer before.
export function renderPlanHistoryPanel({ total, line, list }, data) {
  if (!data) {
    total.textContent = '—';
    line.textContent = '';
    list.replaceChildren();
    return;
  }
  const subscriptions = data.subscriptions;
  total.textContent = count(subscriptions.length, 'plan', 'plans');
  line.textContent = data.recording_since ? 'recording since ' + dateText(data.recording_since) : '';
  const row = (className, label, value) => {
    const li = element(className, '', '', 'li');
    li.append(element('label', label, '', 'span'));
    if (value) li.append(element('val', value, '', 'span'));
    return li;
  };
  const rows = subscriptions.map((s) => { const b = planBlock(s); return row('plan-average', b.label, b.average); });
  const windows = subscriptions.flatMap((s) => s.windows);
  const mark = (kind, label) => {
    const li = row('plan-key', label);
    li.prepend(element('dot plan-key-' + kind));
    return li;
  };
  if (windows.some((w) => w.running)) rows.push(mark('running', PLAN_HISTORY_TEXT.running));
  if (subscriptions.some((s) => s.gaps.length)) rows.push(mark('gap', PLAN_HISTORY_TEXT.gap));
  if (windows.some((w) => w.at_least)) rows.push(row('plan-key', PLAN_HISTORY_TEXT.atLeast));
  list.replaceChildren(...rows);
}
