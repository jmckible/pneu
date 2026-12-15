// Injected by scripts/shellworker.mjs and .py into every new document,
// before its scripts. The recorders for TestShellWorkerBrowser:
// window.__slide, the view transition the page was last revealed with;
// window.__swCalls, each service worker call a script makes, by name, so
// the test can see that a launch the shell doesn't admit registers,
// polices and updates nothing; and, on the shell's page alone,
// window.__shellLog, every state of the list a frame could have drawn:
// each change to its rows, to data-copy or to the line, as
// {copy, line, subjects, rows (each row's classes), at (performance.now())},
// so what was drawn is judged over the whole launch, not only its end.
// A mutation observer's callback runs before the next frame, so no drawn
// state goes unrecorded.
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

  addEventListener('pagereveal', (e) => { window.__slide = e.viewTransition; });

  if (location.pathname !== '/phone/app/') return;
  const log = [];
  Object.defineProperty(window, '__shellLog', { value: log });
  let last = '';
  const note = () => {
    const root = document.documentElement, rows = document.getElementById('rows'), line = document.getElementById('launch');
    const e = {
      copy: (root && root.getAttribute('data-copy')) || '',
      line: line ? line.textContent : '',
      subjects: rows ? Array.from(rows.querySelectorAll('li.row .subject'), (s) => s.textContent) : [],
      rows: rows ? Array.from(rows.querySelectorAll('li.row'), (r) => r.className) : [],
    };
    const k = JSON.stringify([e.copy, e.line, e.subjects, e.rows]);
    if (k === last) return;
    last = k;
    e.at = performance.now();
    log.push(e);
  };
  new MutationObserver(note).observe(document, { subtree: true, childList: true, characterData: true, attributes: true, attributeFilter: ['data-copy', 'class'] });
})();
