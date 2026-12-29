// Visitor statistics on irrlicht.io. The collector gets the path and referring
// host. A browser that signals an objection sends neither hit.
(function () {
  'use strict';

  function objects() {
    return navigator.doNotTrack === '1' || !!navigator.globalPrivacyControl;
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
})();
