// Formatting helpers for the panel. Pure and DOM-free: they run in the hooks
// module's environment (no DOM, no Node) and under vitest alike.

// formatTokens is compact on purpose (the pane is a narrow column): 950,
// 4.2K, 177K, 1.2M, 12M.
export function formatTokens(n) {
  if (!isPositiveNumber(n)) return '';
  if (n < 1000) return String(Math.round(n));
  if (n < 10_000) return (n / 1000).toFixed(1) + 'K';
  if (n < 1_000_000) return Math.round(n / 1000) + 'K';
  if (n < 10_000_000) return (n / 1_000_000).toFixed(1) + 'M';
  return Math.round(n / 1_000_000) + 'M';
}

// formatPercent prints a context-window fill to one decimal, or nothing when
// the daemon reported none.
export function formatPercent(p) {
  if (!isPositiveNumber(p)) return '';
  return p.toFixed(1) + '%';
}

// isPositiveNumber is a figure formatTokens and formatPercent print: a finite
// number above 0 (absent, NaN, Infinity, 0 and below all print nothing).
function isPositiveNumber(n) {
  return Number.isFinite(n) && n > 0;
}

// shortModel turns a model id into what fits a row: the vendor prefix and a
// dated snapshot suffix dropped, a trailing major-minor pair joined with a
// dot (claude-opus-5-5 → opus-5.5, claude-sonnet-4-5-20250929 → sonnet-4.5);
// an id already dotted (gpt-5.4) is left as it is.
export function shortModel(id) {
  if (!id || id === 'unknown') return '';
  return id
    .replace(/^claude-/, '')
    .replace(/-\d{8}$/, '')
    .replace(/-(\d+)-(\d+)$/, '-$1.$2');
}

// fmtDuration mirrors the dashboard's formatters.js fmtDuration.
export function fmtDuration(secs) {
  if (!Number.isFinite(secs) || secs < 0) return '';
  secs = Math.floor(secs);
  const h = Math.floor(secs / 3600);
  const m = Math.floor((secs % 3600) / 60);
  const s = secs % 60;
  if (h > 0) return h + 'h' + m + 'm';
  if (m > 0) return m + 'm' + s + 's';
  return s + 's';
}

// formatUsd mirrors the dashboard's quotaChips.js formatUsageCost: $0,
// <$0.01, $12.34, $123.
export function formatUsd(cost) {
  if (!cost || cost <= 0) return '$0';
  if (cost < 0.01) return '<$0.01';
  if (cost >= 100) return '$' + Math.round(cost);
  return '$' + cost.toFixed(2);
}

// oneLine folds whitespace (newlines included) to single spaces and cuts the
// text at `max` characters with an ellipsis (shorten).
export function oneLine(text, max) {
  if (typeof text !== 'string') return '';
  return shorten(text.replace(/\s+/g, ' ').trim(), max);
}

// quotaBar draws `width` cells, filled in proportion to `percent`.
export function quotaBar(percent, width) {
  const p = Math.min(100, Math.max(0, percent || 0));
  const filled = Math.round((p / 100) * width);
  return '█'.repeat(filled) + '░'.repeat(width - filled);
}

// fitRow lays one session row out in `width` columns. The row reads
//   ● <label> <tokens> <context> <model> [adapter] ← here
// where the label is the session's title, else its branch (#2210), and when
// it is too wide the label is shortened first (it is the one free text), then
// the model, then the context figure: the state dot, the adapter tag and the
// here-marker are what the row is for, so they go last.
// Returns the text after the dot, the dot itself drawn by the caller in the
// state's colour.
export function fitRow(row, width) {
  const tail = rowTail(row);
  const room = Math.max(0, width - 2); // "● " is drawn ahead of this text
  const compose = (label, keep) =>
    [label, ...keep.map(k => row[k]), ...tail].filter(Boolean).join(' ');

  const label = row.label || '—';
  let keep = ['tokens', 'context', 'model'].filter(k => row[k]);
  const dropOrder = ['model', 'context', 'tokens'];
  for (;;) {
    const labelRoom = room - spaceTaken(compose('', keep));
    if (labelRoom >= Math.min(columns(label), 6) || keep.length === 0) {
      return compose(shortenToColumns(label, Math.max(1, labelRoom)), keep);
    }
    const drop = dropOrder.find(k => keep.includes(k));
    keep = keep.filter(k => k !== drop);
  }
}

// DETAILS_HINT is the only place the pane says its rows can be pressed.
const DETAILS_HINT = 'press a session for details';

// footerLines lays the pane's footer out in `width` columns: the 24h spend and
// the hint on one line where both fit, else the hint on a line of its own
// below, never dropped (a docked sidebar of about 30 columns is common). The
// hint is returned whole even where it is wider than the pane; the Text that
// draws it wraps it. Measured in UTF-16 units, which is columns here: the
// spend is formatUsd's ASCII and the separator one narrow character.
export function footerLines(dayCost, width) {
  const cost = '24h ' + dayCost;
  const both = cost + ' · ' + DETAILS_HINT;
  return both.length <= width ? [both] : [cost, DETAILS_HINT];
}

// rowTail is what fitRow never drops, in the order it is drawn: the adapter
// tag, then the here-marker.
function rowTail(row) {
  const tail = [];
  if (row.adapterTag) tail.push(row.adapterTag);
  if (row.isHere) tail.push('← here');
  return tail;
}

// spaceTaken is how many columns `text` takes beside the label, the space
// that separates them included; none when there is no text. `text` is the
// row's figures, tag and marker, all one column per UTF-16 unit.
function spaceTaken(text) {
  return text ? text.length + 1 : 0;
}

// columnWidth is how many terminal columns one code point takes: 2 for East
// Asian wide and fullwidth characters and pictographic emoji, else 1. A short
// range table rather than the full Unicode East Asian Width data: it covers
// the scripts a session title is written in (#2210), and the rest of a row is
// ASCII.
function columnWidth(ch) {
  const c = ch.codePointAt(0);
  return (c >= 0x1100 && c <= 0x115f) || // Hangul Jamo
    (c >= 0x2e80 && c <= 0xa4cf) || // CJK radicals through Yi, kana included
    (c >= 0xac00 && c <= 0xd7a3) || // Hangul syllables
    (c >= 0xf900 && c <= 0xfaff) || // CJK compatibility ideographs
    (c >= 0xfe30 && c <= 0xfe4f) || // CJK compatibility forms
    (c >= 0xff00 && c <= 0xff60) || // fullwidth forms
    (c >= 0xffe0 && c <= 0xffe6) ||
    (c >= 0x1f300 && c <= 0x1faff) || // emoji and pictographs
    (c >= 0x20000 && c <= 0x3fffd) // CJK extensions B onward
    ? 2 : 1;
}

// columns is how many terminal columns `text` takes.
function columns(text) {
  let n = 0;
  for (const ch of text) n += columnWidth(ch);
  return n;
}

// shortenToColumns cuts `text` to at most `max` terminal columns, the last an
// ellipsis. For ASCII it cuts exactly where shorten does.
function shortenToColumns(text, max) {
  if (columns(text) <= max) return text;
  let out = '';
  let used = 0;
  for (const ch of text) {
    const w = columnWidth(ch);
    if (used + w > max - 1) break;
    out += ch;
    used += w;
  }
  return out.trimEnd() + '…';
}

// shorten cuts `text` to `max` characters, the last an ellipsis, by code
// point so an emoji is never split into a lone surrogate.
function shorten(text, max) {
  const chars = Array.from(text);
  if (chars.length <= max) return text;
  return chars.slice(0, Math.max(0, max - 1)).join('').trimEnd() + '…';
}
