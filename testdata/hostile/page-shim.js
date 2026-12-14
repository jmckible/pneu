// page-shim.js: the harness's pageShim (harness.html), run in a page
// run.sh serves at a real URL (/testdata/hostile/page/<file>) rather than
// in a srcdoc frame: an engine's service worker API may refuse a srcdoc
// document (WebKit does), and the workers checks need the page's own;
// and the phone's thread page at a thread path (/t/personal/<id>), the
// only page that claims a list's tap (app.js claimOpened).
(0, eval)('(' + parent.__pageShimSrc + ')(' + JSON.stringify(parent.__pageShimBodies || {}) + ', ' + JSON.stringify(parent.__pageShimOpts || {}) + ')');
