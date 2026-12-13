// page-shim.js: the harness's pageShim (harness.html), run in a page
// run.sh serves at a real URL (/testdata/hostile/page/<file>) rather than
// in a srcdoc frame: an engine's service worker API may refuse a srcdoc
// document (WebKit does), and the workers checks need the page's own.
(0, eval)('(' + parent.__pageShimSrc + ')({}, ' + JSON.stringify(parent.__pageShimOpts || {}) + ')');
