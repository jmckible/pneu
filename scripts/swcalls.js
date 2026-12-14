// Injected by scripts/shellworker.mjs and .py into every new document,
// before its scripts: each service worker call a script makes, by name,
// in window.__swCalls, so TestShellWorkerBrowser can see that a launch
// the shell doesn't admit registers, polices and updates nothing.
(() => {
  const calls = [];
  Object.defineProperty(window, '__swCalls', { value: calls });
  const wrap = (proto, names) => {
    if (!proto) return;
    for (const k of names) {
      const f = proto[k];
      if (typeof f !== 'function') continue;
      proto[k] = function (...args) { calls.push(k); return f.apply(this, args); };
    }
  };
  wrap(window.ServiceWorkerContainer && ServiceWorkerContainer.prototype, ['register', 'getRegistration', 'getRegistrations']);
  wrap(window.ServiceWorkerRegistration && ServiceWorkerRegistration.prototype, ['unregister', 'update']);
})();
