// Visitor statistics on irrlicht.io. The collector gets the path and referring
// host, and the count stores nothing in the browser. An objection stops both
// hits: Do Not Track, Global Privacy Control, or the button in the privacy
// notice, whose answer is the only thing kept (Art. 21 GDPR).
//
// Tested by platforms/web/siteConsent.test.js, which also runs versions that
// ignore an objection and requires the checks to fail on them.
(function () {
  'use strict';

  // The key and value of the banner that asked about counter.dev until it was
  // removed. "Ablehnen" there ended this count too, so it still has to.
  var KEY = 'irrlicht-consent';
  var DECLINED = 'declined';
  // The objection on this page, for a browser that blocks storage.
  var declinedHere = false;

  function declined() {
    if (declinedHere) return true;
    try { return localStorage.getItem(KEY) === DECLINED; } catch (e) { return false; }
  }

  function signals() {
    return navigator.doNotTrack === '1' || !!navigator.globalPrivacyControl;
  }

  function objects() {
    return signals() || declined();
  }

  // The host the visitor came from; empty when the browser names none.
  function referringHost() {
    try { return new URL(document.referrer).host; } catch (e) { return ''; }
  }

  // The collector and what it keeps: examples/web-analysis in
  // ingo-eichhorst/factory. The page must not notice when it is unreachable.
  function report(kind) {
    if (objects()) return;
    try {
      fetch('https://app.aidevelopercards.com/stats/hit', {
        method: 'POST', credentials: 'omit', keepalive: true, referrerPolicy: 'origin',
        body: new URLSearchParams({ kind: kind, page: location.pathname, from: referringHost() })
      }).catch(function () {});
    } catch (e) { /* a browser without fetch is not counted */ }
  }

  report('view');
  if (referringHost() !== location.host) {
    setTimeout(function () { report('visit'); }, 4500);
  }

  // ---- The button in datenschutz.html ------------------------------------------

  var button = document.querySelector('[data-count-objection]');
  if (!button) return;
  var state = document.querySelector('[data-count-state]');
  if (signals()) {
    state.textContent = 'Ihre Besuche werden nicht gezählt, weil Ihr Browser „Do Not Track“ oder „Global Privacy Control“ sendet.';
    return;
  }

  function show(text) {
    button.textContent = declined() ? 'Wieder mitzählen' : 'Nicht mehr zählen';
    state.textContent = text;
  }

  button.addEventListener('click', function () {
    var stored = true;
    declinedHere = !declined();
    try {
      if (declinedHere) localStorage.setItem(KEY, DECLINED);
      else localStorage.removeItem(KEY);
    } catch (e) { stored = false; }
    if (!declinedHere) show('Ihre Besuche werden wieder gezählt.');
    else if (stored) show('Ihre Besuche werden nicht mehr gezählt.');
    else show('Ihr Browser lässt den Eintrag nicht zu. Der Widerspruch gilt nur, bis Sie diese Seite verlassen. Schalten Sie bitte „Do Not Track“ oder „Global Privacy Control“ ein.');
  });
  show(declined() ? 'Ihre Besuche werden nicht mehr gezählt.' : '');
  button.hidden = false; // without JavaScript nothing is counted either
})();
