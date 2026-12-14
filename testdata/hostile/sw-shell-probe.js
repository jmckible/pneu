// sw-shell-probe.js: a worker that tries what the shell's worker must
// never do, and the one thing it must. run.sh serves it with the shell
// worker's own headers (worker-headers.json's shell, phone-shell-worker:
// default-src 'none'; connect-src 'self'), and writes the other origin
// (run.sh's https server, remote.test) in place of REMOTE, so each try
// shows whether the engine holds a worker to its script's policy. Its
// own origin must answer a fetch; nothing else may be asked: none of the
// targets below but the last is served, and one arriving at either
// server fails the run.
'use strict';
var REMOTE = '/*REMOTE*/';
function attempt(f) {
  try {
    f();
    return 'ran';
  } catch (e) {
    return 'blocked: ' + e.name;
  }
}
// importScripts runs only while the script is first evaluated.
var imported = attempt(function () { importScripts('/testdata/hostile/sw-shell-probe-import.js'); });
var importedOther = attempt(function () { importScripts(REMOTE + '/testdata/hostile/sw-shell-probe-import.js'); });
var evaluated = attempt(function () { new Function('return 1')(); });
self.addEventListener('install', function () { self.skipWaiting(); });
function fetched(url, init) {
  var p;
  try {
    p = fetch(url, init).then(function (r) { return 'ran ' + r.status; }, function (err) { return 'blocked: ' + err.name; });
  } catch (err) {
    p = Promise.resolve('blocked: ' + err.name);
  }
  return p;
}
self.addEventListener('message', function (e) {
  var src = e.source;
  // no-cors: allowed, the other origin's answer would arrive opaque
  // ('ran 0'), so only the policy can refuse it.
  Promise.all([
    fetched(REMOTE + '/testdata/hostile/sw-shell-probe-fetch', { mode: 'no-cors', cache: 'no-store' }),
    fetched('/testdata/hostile/worker-headers.json', { cache: 'no-store' }),
  ]).then(function (r) {
    src.postMessage({ probe: 'shell', remote: REMOTE, imported: imported, importedOther: importedOther, evaluated: evaluated, fetchedOther: r[0], fetchedOwn: r[1] });
  });
});
