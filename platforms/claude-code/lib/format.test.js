import { describe, expect, test } from 'vitest';
import { fitRow, fmtDuration, footerLines, formatTokens, formatUsd, oneLine, quotaBar, shortModel } from './format.js';
import { barTone, formatTimeUntil, quotaWindowLabel } from './quota.js';

describe('formatting', () => {
  test('tokens', () => {
    expect([0, 950, 4200, 66_000, 177_400, 1_250_000, 12_400_000].map(formatTokens))
      .toEqual(['', '950', '4.2K', '66K', '177K', '1.3M', '12M']);
  });

  test('models', () => {
    expect(['claude-opus-5-5', 'claude-sonnet-4-5-20250929', 'gpt-5.4', 'unknown', '', 'kimi-k2']
      .map(shortModel)).toEqual(['opus-5.5', 'sonnet-4.5', 'gpt-5.4', '', '', 'kimi-k2']);
  });

  test('durations, as the dashboard prints them', () => {
    expect([0, 59, 61, 3725, undefined].map(fmtDuration)).toEqual(['0s', '59s', '1m1s', '1h2m', '']);
  });

  test('money, as the dashboard prints usage cost', () => {
    expect([0, 0.004, 12.345, 123.6].map(formatUsd)).toEqual(['$0', '<$0.01', '$12.35', '$124']);
  });

  test('one line, cut by code point', () => {
    expect(oneLine('a\n\n b\tc ', 10)).toBe('a b c');
    expect(oneLine('😀'.repeat(5), 3)).toBe('😀😀…');
  });

  test('quota bars', () => {
    expect(quotaBar(11, 10)).toBe('█░░░░░░░░░');
    expect(quotaBar(83, 10)).toBe('████████░░');
    expect(quotaBar(150, 4)).toBe('████');
  });

  test('quota helpers ported from the dashboard', () => {
    expect([300, 299, 10080, 1440, 120, 30].map(quotaWindowLabel)).toEqual(['5h', '5h', '7d', '1d', '2h', '30m']);
    expect([barTone(90, null), barTone(72, null), barTone(55, null), barTone(10, null)])
      .toEqual(['orange', 'orange', 'yellow', 'green']);
    expect([barTone(40, 20), barTone(40, 34), barTone(40, 40)]).toEqual(['orange', 'yellow', 'green']);
    const now = 1_000_000_000_000;
    expect(formatTimeUntil(now / 1000 + 2 * 3600 + 14 * 60, now)).toBe('2h 14m');
    expect(formatTimeUntil(now / 1000 + 3 * 86400 + 4 * 3600, now)).toBe('3d 4h');
    expect(formatTimeUntil(now / 1000 - 5, now)).toBe('0m');
  });
});

describe('fitRow', () => {
  const row = {
    label: 'feature/a-very-long-branch-name', tokens: '177K', context: '17.7%', model: 'opus-5.5',
    adapterTag: '[pi]', isHere: true,
  };

  test('everything fits a wide pane', () => {
    expect(fitRow(row, 80)).toBe('feature/a-very-long-branch-name 177K 17.7% opus-5.5 [pi] ← here');
  });

  test('the label is shortened first', () => {
    expect(fitRow(row, 44)).toBe('feature/a… 177K 17.7% opus-5.5 [pi] ← here');
    expect(fitRow(row, 40)).toBe('featu… 177K 17.7% opus-5.5 [pi] ← here');
  });

  test('then the model, then the context, then the tokens; the tag and the marker stay', () => {
    expect(fitRow(row, 36)).toBe('feature/a-… 177K 17.7% [pi] ← here');
    expect(fitRow(row, 30)).toBe('feature/a-… 177K [pi] ← here');
    expect(fitRow(row, 24)).toBe('feature/a… [pi] ← here');
  });

  // #2372: the lock is two columns wide, and stays like the tag and the marker.
  test('a numbers-only row keeps its lock at every width', () => {
    const locked = { ...row, isNumbersOnly: true };
    expect(fitRow(locked, 80)).toBe('feature/a-very-long-branch-name 177K 17.7% opus-5.5 🔒 [pi] ← here');
    expect(fitRow(locked, 27)).toBe('feature/a… 🔒 [pi] ← here');
  });

  test('the text never exceeds the room after the dot while the tag and marker fit', () => {
    for (let width = 16; width <= 80; width++) {
      expect(fitRow(row, width).length, 'width ' + width).toBeLessThanOrEqual(width - 2);
    }
  });

  // #2210 review: a session title can be CJK, whose characters take two
  // terminal columns each. Counted by code point, such a label overran the row
  // by its own length and wrapped the tag and the marker off it. The width
  // here is measured independently of format.js: an ideograph is 2 columns.
  test('a wide-character label is cut by terminal columns, not characters', () => {
    const cols = (s) => Array.from(s).reduce((n, ch) => n + (/[　-鿿]/.test(ch) ? 2 : 1), 0);
    const wide = { ...row, label: '不安定なリプレイテストを修正する' };
    for (let width = 16; width <= 80; width++) {
      const text = fitRow(wide, width);
      expect(cols(text), `width ${width}: ${text}`).toBeLessThanOrEqual(width - 2);
      expect(text.endsWith('[pi] ← here'), `width ${width}: ${text}`).toBe(true);
    }
    // 38 columns of room, 32 taken by the figures, tag and marker: 6 left,
    // so two ideographs (4) and the ellipsis.
    expect(fitRow(wide, 40)).toBe('不安… 177K 17.7% opus-5.5 [pi] ← here');
  });

  // #2281: ✅ ⚡ ⭐ ☕ sit below U+1F300, where the table's emoji used to start,
  // so each was counted as one column and pushed the row one past the pane. The
  // width here is this test's own table, not format.js's.
  test.each(['✅ Count the apples in the north shed', '⚡ Prune the ⭐ trees before lunch ☕'])(
    'a label with wide symbols is cut by terminal columns: %s', (label) => {
      const cols = (s) => Array.from(s).reduce((n, ch) => n + (/[✅⚡⭐☕]/.test(ch) ? 2 : 1), 0);
      for (let width = 30; width <= 80; width++) {
        const text = fitRow({ ...row, label }, width);
        expect(cols(text), `width ${width}: ${text}`).toBeLessThanOrEqual(width - 2);
      }
    });

  test('the label gives up the second column of its wide symbol', () => {
    expect(fitRow({ ...row, label: '✅ Count the apples in the north shed' }, 30))
      .toBe('✅ Count t… 177K [pi] ← here');
  });

  // drawnWidth is how many columns fitRow counts for `ch`: the least room that
  // shows a label of that one character whole.
  const drawnWidth = (ch) => [1, 2].find((room) => fitRow({ label: ch }, room + 2) === ch);
  const hex = (c) => 'U+' + c.toString(16).toUpperCase();

  // The JS engine's own Unicode data stands in for a second copy of the table:
  // below U+2E80 the emoji drawn two columns wide are the ones with emoji
  // presentation (✅), and the text-style ones (✔ ⚠) take one.
  test('below the CJK blocks an emoji is two columns only with emoji presentation', () => {
    const wrong = [];
    let wide = 0;
    for (let c = 0x80; c < 0x2e80; c++) {
      const ch = String.fromCodePoint(c);
      if (!/\p{Emoji}/u.test(ch)) continue;
      const want = /\p{Emoji_Presentation}/u.test(ch) ? 2 : 1;
      if (want === 2) wide++;
      if (drawnWidth(ch) !== want) wrong.push(`${hex(c)} ${ch} is ${want}`);
    }
    expect(wide).toBeGreaterThan(0); // the engine knows the property
    expect(wrong).toEqual([]);
  });

  // Both ends of each wide range from U+1F000 to U+1F2FF, listed here because
  // emoji presentation does not decide them: 🈂 (U+1F202) is text-style and wide.
  test('the wide tiles, cards and enclosed characters are two columns', () => {
    const ends = [
      0x1f004, 0x1f0cf, 0x1f18e, 0x1f191, 0x1f19a, 0x1f200, 0x1f202, 0x1f210,
      0x1f23b, 0x1f240, 0x1f248, 0x1f250, 0x1f251, 0x1f260, 0x1f265,
    ];
    expect(ends.filter((c) => drawnWidth(String.fromCodePoint(c)) !== 2).map(hex)).toEqual([]);
  });

  // A lock, not red-first: the narrow characters right before and after the wide
  // ranges, and 🂡 and 🅰 between them, take one column, so a range typed too
  // wide is caught as one typed too short is above.
  test('the characters beside the wide symbols are one column', () => {
    const narrow = '⌙⌜⏨⏭⏯⏱⏲⏴◼◿☓☖♇♔♾⚀⚒⚔⚠⚢⚩⚬⚼⚿⛃⛆⛍⛏⛓⛕⛩⛫⛱⛴⛶⛹⛻⛼⛾✄✆✉✌✧✩'
      + '❋❍❏❒❖❘➔➘➯➱➾⟀⬚⬝⭏⭑⭔⭖🀃🀅🂡🃎🅰🆍🆏🆐🆛🇿';
    expect(Array.from(narrow).filter((ch) => drawnWidth(ch) !== 1)).toEqual([]);
  });

  // Locks, not red-first: a title is cut no earlier than its columns ask. The
  // figures, tag and marker take 32 columns and the dot 2, so 52 is an exact
  // fit for the 18 columns of the first title and 53 for the 19 of the second,
  // whose variation selector (U+FE0F) stands for the second column of ⚠️.
  test('a title with a one-column symbol, or a ⚠️, is not cut early', () => {
    const rest = ' 177K 17.7% opus-5.5 [pi] ← here';
    expect(fitRow({ ...row, label: '✔ Count the apples' }, 52)).toBe('✔ Count the apples' + rest);
    expect(fitRow({ ...row, label: '⚠️ Count the apples' }, 53)).toBe('⚠️ Count the apples' + rest);
    expect(fitRow({ ...row, label: '⚠️ Count the apples' }, 52)).toBe('⚠️ Count the appl…' + rest);
  });

  test('a row with no label shows a dash', () => {
    expect(fitRow({ tokens: '1K' }, 40)).toBe('— 1K');
  });
});

describe('footerLines', () => {
  const hint = 'press a session for details';

  // A lock, not red-first: where the spend and the hint fit, they stay one
  // line, as the footer always was. 40 is the fixture's line to the column.
  test('the spend and the hint share a line where they fit', () => {
    expect(footerLines('$16.50', 60)).toEqual(['24h $16.50 · ' + hint]);
    expect(footerLines('$16.50', 40)).toEqual(['24h $16.50 · ' + hint]);
  });

  // Red-first for the review finding: a docked sidebar of about 30 columns
  // never showed the hint, which was dropped below 40 columns, not moved.
  test('in a narrow pane the hint goes on a line of its own, never away', () => {
    expect(footerLines('$16.50', 39)).toEqual(['24h $16.50', hint]);
    expect(footerLines('$16.50', 30)).toEqual(['24h $16.50', hint]);
    // Narrower than the hint itself (the pane's floor is 16): it is still
    // there, whole, for the Text that draws it to wrap.
    expect(footerLines('$16.50', 16)).toEqual(['24h $16.50', hint]);
  });

  test('the fit is measured on the line itself, not on a fixed width', () => {
    expect(footerLines('$0', 36)).toEqual(['24h $0 · ' + hint]);
    expect(footerLines('$0', 35)).toEqual(['24h $0', hint]);
    expect(footerLines('<$0.01', 39)).toEqual(['24h <$0.01', hint]);
  });
});
