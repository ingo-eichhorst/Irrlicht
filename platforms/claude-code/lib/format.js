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
  const labelMin = Math.min(columns(label), 6);
  let keep = ['tokens', 'context', 'model'].filter(k => row[k]);
  const dropOrder = ['model', 'context', 'tokens'];
  for (;;) {
    const labelRoom = room - spaceTaken(compose('', keep));
    if (labelRoom >= labelMin || keep.length === 0) {
      return compose(shorten(label, Math.max(1, labelRoom), columnWidth), keep);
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

// rowTail is what fitRow never drops, in the order it is drawn: the lock of a
// numbers-only session, the adapter tag, then the here-marker.
function rowTail(row) {
  const tail = [];
  if (row.isNumbersOnly) tail.push('🔒');
  if (row.adapterTag) tail.push(row.adapterTag);
  if (row.isHere) tail.push('← here');
  return tail;
}

// spaceTaken is how many columns `text` takes beside the label, the space
// that separates them included; none when there is no text.
function spaceTaken(text) {
  return text ? columns(text) + 1 : 0;
}

// WIDE_RANGES are the code points a terminal draws two columns wide: East
// Asian wide and fullwidth characters, and emoji in two groups. From U+1F300 up
// the emoji blocks are taken whole. Below it only the symbols with East Asian
// Width W are listed (✅ ⚡ ⭐, #2281), because their blocks also hold
// one-column ones (✔ ⚠). A short table rather than the full Unicode East Asian
// Width data: it covers the scripts a session title is written in (#2210), and
// the figures, tag and marker beside it are one-column characters.
const WIDE_RANGES = [
  [0x1100, 0x115f], // Hangul Jamo
  // Emoji below the CJK blocks: ⌚ to ⏳, ◽ to ⛽, ✅ to ➿, ⬛ to ⭕.
  [0x231a, 0x231b], [0x23e9, 0x23ec], [0x23f0, 0x23f0], [0x23f3, 0x23f3],
  [0x25fd, 0x25fe], [0x2614, 0x2615], [0x2648, 0x2653], [0x267f, 0x267f],
  [0x2693, 0x2693], [0x26a1, 0x26a1], [0x26aa, 0x26ab], [0x26bd, 0x26be],
  [0x26c4, 0x26c5], [0x26ce, 0x26ce], [0x26d4, 0x26d4], [0x26ea, 0x26ea],
  [0x26f2, 0x26f3], [0x26f5, 0x26f5], [0x26fa, 0x26fa], [0x26fd, 0x26fd],
  [0x2705, 0x2705], [0x270a, 0x270b], [0x2728, 0x2728], [0x274c, 0x274c],
  [0x274e, 0x274e], [0x2753, 0x2755], [0x2757, 0x2757], [0x2795, 0x2797],
  [0x27b0, 0x27b0], [0x27bf, 0x27bf], [0x2b1b, 0x2b1c], [0x2b50, 0x2b50],
  [0x2b55, 0x2b55],
  [0x2e80, 0xa4cf], // CJK radicals through Yi, kana included
  [0xac00, 0xd7a3], // Hangul syllables
  [0xf900, 0xfaff], // CJK compatibility ideographs
  [0xfe30, 0xfe4f], // CJK compatibility forms
  [0xff00, 0xff60], // fullwidth forms
  [0xffe0, 0xffe6], // fullwidth signs
  // The wide mahjong tile, joker, and squared and enclosed characters: 🀄 to 🉥.
  [0x1f004, 0x1f004], [0x1f0cf, 0x1f0cf], [0x1f18e, 0x1f18e], [0x1f191, 0x1f19a],
  [0x1f200, 0x1f202], [0x1f210, 0x1f23b], [0x1f240, 0x1f248], [0x1f250, 0x1f251],
  [0x1f260, 0x1f265],
  [0x1f300, 0x1faff], // emoji and pictographs
  [0x20000, 0x3fffd], // CJK extensions B onward
];

// columnWidth is how many terminal columns one code point takes.
function columnWidth(ch) {
  const c = ch.codePointAt(0);
  return WIDE_RANGES.some(([lo, hi]) => c >= lo && c <= hi) ? 2 : 1;
}

// oneColumn counts every code point as one column: shorten's default, which
// caps text by characters.
const oneColumn = () => 1;

// columns is how wide `text` is, measuring each code point with `widthOf`
// (terminal columns by default).
function columns(text, widthOf = columnWidth) {
  let n = 0;
  for (const ch of text) n += widthOf(ch);
  return n;
}

// shorten cuts `text` to at most `max` columns, the last an ellipsis, by code
// point so an emoji is never split into a lone surrogate. `widthOf` measures a
// code point: one column each by default, columnWidth for terminal columns.
function shorten(text, max, widthOf = oneColumn) {
  if (columns(text, widthOf) <= max) return text;
  let out = '';
  let used = 0;
  for (const ch of text) {
    used += widthOf(ch);
    if (used > max - 1) break;
    out += ch;
  }
  return out.trimEnd() + '…';
}
