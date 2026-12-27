// Visitor statistics on irrlicht.io. Every page loads this file. Two counts:
//
// 1. Our own, on every page: it sends the page's path and the host the visitor
//    came from to our server and stores nothing in the browser. An objection
//    stops it: "Ablehnen", Do Not Track or Global Privacy Control.
// 2. counter.dev, until both have been compared (#2328): only after "Annehmen".
//    The banner asks once and keeps the answer in localStorage. Any link with
//    data-consent-settings (the footer's "Datenschutz-Einstellungen") reopens
//    the question; without JavaScript that link leads to the privacy notice.
//
// Tested by platforms/web/siteConsent.test.js, which also runs versions that
// load counter.dev unconditionally or ignore an objection, and requires the
// checks to fail on them.
(function () {
  'use strict';

  var KEY = 'irrlicht-consent';
  var ACCEPTED = 'accepted';
  var DECLINED = 'declined';

  // Pages sit at different depths, so links are resolved from this file.
  var siteRoot = new URL('../', document.currentScript.src).href;
  var banner = null;
  var opener = null;
  var statisticsLoaded = false;
  // The refusal of this page, for a browser that blocks storage.
  var declinedHere = !!(history.state && history.state.irrlichtDeclined);

  // Storage can be blocked. Then there is no stored choice: the banner shows on
  // every page and counter.dev does not load without a click.
  function storedChoice() {
    try {
      var value = localStorage.getItem(KEY);
      return value === ACCEPTED || value === DECLINED ? value : null;
    } catch (e) {
      return null;
    }
  }

  function store(value) {
    try { localStorage.setItem(KEY, value); } catch (e) { /* this page only */ }
  }

  // ---- Our own count -----------------------------------------------------------

  function objects() {
    return navigator.doNotTrack === '1' || !!navigator.globalPrivacyControl ||
      declinedHere || storedChoice() === DECLINED;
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

  // An arrival from another site, or from none, counts once it has stayed 4.5
  // seconds, as counter.dev counts it. report() checks for an objection again.
  function reportArrival(kind) {
    if (referringHost() === location.host) return;
    setTimeout(function () { report(kind); }, 4500);
  }

  // ---- counter.dev, for the comparison -----------------------------------------
  //
  // When counter.dev is switched off, remove loadStatistics() with its call in
  // start() and the hit "compare", accept(), withdraw() with `_swa`, the reload
  // in decline(), the banner's question, and the section "counter-dev" of
  // datenschutz.html with what the notice says about counter.dev elsewhere.
  // Our own count stays, and so must a way to object to it, including the
  // "declined" that earlier visitors have stored.

  function loadStatistics() {
    if (statisticsLoaded) return;
    statisticsLoaded = true;
    var script = document.createElement('script');
    script.async = true;
    script.src = 'https://cdn.counter.dev/script.js';
    script.setAttribute('data-id', '2d845c2a-ed61-4410-8850-e6339766176f');
    script.setAttribute('data-utcoffset', '1');
    // Counted apart: only visitors who accepted can be in counter.dev's number.
    // From `load`, so that a browser that blocks the script is in neither.
    script.addEventListener('load', function () { reportArrival('compare'); });
    document.body.appendChild(script);
  }

  // Deletes the stored acceptance and counter.dev's own marker.
  function withdraw() {
    try { localStorage.removeItem(KEY); } catch (e) { /* nothing was stored */ }
    try { sessionStorage.removeItem('_swa'); } catch (e) { /* nothing was stored */ }
  }

  // Where nothing could be stored, history.state carries the refusal through a
  // reload of this page, such as the one in decline().
  function refuseHere(refused) {
    declinedHere = refused;
    if (!storedChoice()) history.replaceState(refused ? { irrlichtDeclined: true } : null, '');
  }

  function accept() {
    store(ACCEPTED);
    refuseHere(false);
    close();
    loadStatistics();
  }

  function decline() {
    withdraw();
    store(DECLINED); // so that the next page neither counts nor asks again
    refuseHere(true);
    close();
    // counter.dev's script reports the visit and writes _swa 4.5 seconds after
    // it loads. A reload is the only way to stop that once it is running.
    if (statisticsLoaded) location.reload();
  }

  var CSS =
    '.consent{position:fixed;z-index:1000;left:1rem;right:1rem;bottom:1rem;max-width:760px;margin:0 auto;' +
    'max-height:calc(100vh - 2rem);overflow-y:auto;padding:1.25rem 1.5rem;border-radius:12px;' +
    'border:1px solid rgba(138,92,246,.35);background:#0a1020;color:#c8cdd8;' +
    'box-shadow:0 20px 60px rgba(0,0,0,.6);font:300 .9rem/1.55 Outfit,sans-serif;text-align:left}' +
    '.consent:focus{outline:none}' +
    '.consent-title{margin:0 0 .4rem;font-size:1.05rem;font-weight:500;color:#e8ecf4}' +
    '.consent p{margin:0 0 .6rem}' +
    '.consent-en{font-size:.82rem}' +
    '.consent a{color:#a78bfa;text-decoration:underline}' +
    '.consent-links{display:flex;flex-wrap:wrap;gap:.25rem 1.25rem}' +
    '.consent-buttons{display:grid;grid-template-columns:1fr 1fr;gap:.75rem;margin-top:.9rem}' +
    '.consent button{padding:.6rem 1rem;border:1px solid #a78bfa;border-radius:8px;background:#1a1533;' +
    'color:#e8ecf4;font:500 .95rem/1.3 Outfit,sans-serif;cursor:pointer}' +
    '.consent button:hover{background:#2a2150}' +
    '.consent button span{display:block;font-size:.75rem;font-weight:300}' +
    '.consent a:focus-visible,.consent button:focus-visible{outline:2px solid #e8ecf4;outline-offset:2px}' +
    '@media (max-width:600px){.consent{left:.5rem;right:.5rem;bottom:.5rem;padding:1rem;font-size:.85rem}' +
    '.consent-en{font-size:.78rem}.consent-buttons{margin-top:.6rem}.consent button{padding:.5rem}}' +
    '@media print{.consent{display:none}}';

  function build() {
    var style = document.createElement('style');
    style.textContent = CSS;
    document.head.appendChild(style);

    // A <div>, not a <section> or <footer>: the pages style those elements.
    var box = document.createElement('div');
    box.className = 'consent';
    box.lang = 'de';
    box.tabIndex = -1;
    box.setAttribute('role', 'region');
    box.setAttribute('aria-labelledby', 'consent-title');
    box.innerHTML =
      '<p class="consent-title" id="consent-title">Besucherstatistik</p>' +
      '<p>Wir zählen Besuche auf unserem eigenen Server, ohne etwas auf Ihrem Gerät zu speichern. Dürfen wir zum ' +
      'Vergleich auch mit counter.dev zählen? Der Dienst erhält dann Ihre IP-Adresse, die verweisende Seite, ' +
      'Bildschirmgröße und Seitenpfad und merkt sich im Browser, dass Ihr Besuch gezählt ist. „Ablehnen“ beendet ' +
      'auch unsere eigene Zählung. Ändern jederzeit unter „Datenschutz-Einstellungen“ in der Fußzeile.</p>' +
      '<p class="consent-en" lang="en">We count visits on our own server without storing anything on your device. ' +
      'May we also count with counter.dev, to compare? It then receives your IP address, the referring page, screen ' +
      'size and page path, and notes in your browser that your visit was counted. “Ablehnen” (decline) also ends our ' +
      'own count. Change this any time via “Datenschutz-Einstellungen” (privacy settings) in the footer.</p>' +
      '<p class="consent-state" hidden></p>' +
      '<p class="consent-links"><a class="consent-privacy">Datenschutz</a>' +
      '<a class="consent-imprint">Impressum</a></p>' +
      '<div class="consent-buttons">' +
      '<button type="button" data-choice="accept">Annehmen <span lang="en">Accept</span></button>' +
      '<button type="button" data-choice="decline">Ablehnen <span lang="en">Decline</span></button></div>';
    box.querySelector('.consent-privacy').href = siteRoot + 'datenschutz.html';
    box.querySelector('.consent-imprint').href = siteRoot + 'impressum.html';
    box.querySelector('[data-choice="accept"]').addEventListener('click', accept);
    box.querySelector('[data-choice="decline"]').addEventListener('click', decline);
    box.addEventListener('keydown', function (event) {
      // Escape keeps a choice already made. Without one the question stays.
      if (event.key === 'Escape' && storedChoice()) close();
    });
    return box;
  }

  function show() {
    if (!banner) banner = build();
    var choice = storedChoice();
    var state = banner.querySelector('.consent-state');
    state.hidden = !choice;
    state.textContent = choice
      ? 'Ihre aktuelle Auswahl: ' + (choice === ACCEPTED ? 'angenommen' : 'abgelehnt') + '.'
      : '';
    // First in the document, so that keyboard and screen reader meet it first.
    if (!banner.isConnected) document.body.insertBefore(banner, document.body.firstChild);
    // Room below the page's end, so that the banner never hides the footer.
    document.body.style.paddingBottom = banner.offsetHeight + 32 + 'px';
    document.documentElement.style.scrollPaddingBottom = banner.offsetHeight + 32 + 'px';
  }

  function close() {
    if (!banner || !banner.isConnected) return;
    banner.remove();
    document.body.style.paddingBottom = '';
    document.documentElement.style.scrollPaddingBottom = '';
    if (opener) opener.focus();
    opener = null;
  }

  // What the footer link calls: show the choice again and move the focus there.
  function open(event) {
    opener = (event && event.currentTarget) || document.activeElement;
    if (event) event.preventDefault();
    show();
    banner.focus();
  }

  window.irrlichtConsent = { open: open };

  function start() {
    document.querySelectorAll('[data-consent-settings]').forEach(function (link) {
      link.addEventListener('click', open);
    });
    report('view');
    reportArrival('visit');
    var choice = storedChoice();
    if (choice === ACCEPTED) loadStatistics();
    if (!choice) show();
  }

  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', start);
  else start();
})();
