// siteConsent.mutants.testutil.js — broken versions of site/assets/consent.js.
//
// siteConsent.test.js runs its own checks against each of them and requires
// them to fail: a check that passes on a page which tracks without asking
// proves nothing about the real one. Each mutant is one edit of the shipped
// file rather than a second copy, so it cannot fall behind. An edit whose
// target is gone throws, so a rewrite of consent.js cannot turn a mutant into
// the original unnoticed.

function edit(source, target, replacement) {
  const count = source.split(target).length - 1;
  if (count !== 1) {
    throw new Error(`fail-loud: mutant target found ${count} time(s) in consent.js, expected 1: ${target}`);
  }
  return source.replace(target, () => replacement);
}

// counter.dev loads on every page, whatever the visitor chose.
export function loadsUnconditionally(source) {
  return edit(source, 'if (choice === ACCEPTED) loadStatistics();', 'loadStatistics();');
}

// "Ablehnen" closes the banner but leaves an earlier acceptance in place.
export function ignoresWithdrawal(source) {
  return edit(edit(source, '    withdraw();\n', ''), '    store(DECLINED);', '    ');
}

// Our own count goes on after "Ablehnen", with Do Not Track and with Global
// Privacy Control.
export function ignoresObjection(source) {
  return edit(source, '    if (objects()) return;\n', '');
}
