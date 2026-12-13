// sw-probe.js: a worker that tries what the phone's worker must never
// do. run.sh serves it with the phone worker's own headers
// (worker-headers.json, default-src 'none'), so each try shows whether
// the engine holds a worker to its script's policy. The two targets
// aren't served: one arriving at the harness origin fails the run.
'use strict';
var imported = 'not tried';
try {
  importScripts('/testdata/hostile/sw-probe-import.js');
  imported = 'ran';
} catch (e) {
  imported = 'blocked: ' + e.name;
}
var evaluated;
try {
  new Function('return 1')();
  evaluated = 'ran';
} catch (e) {
  evaluated = 'blocked: ' + e.name;
}
self.addEventListener('install', function () { self.skipWaiting(); });
self.addEventListener('message', function (e) {
  var src = e.source;
  var fetched;
  try {
    fetched = fetch('/testdata/hostile/sw-probe-fetch').then(function () { return 'ran'; }, function (err) { return 'blocked: ' + err.name; });
  } catch (err) {
    fetched = Promise.resolve('blocked: ' + err.name);
  }
  fetched.then(function (f) {
    src.postMessage({ probe: 'harness', imported: imported, evaluated: evaluated, fetched: f });
  });
});
