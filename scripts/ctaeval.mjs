// The browser half of scripts/ctaeval (docs/actions.md, "Evaluating it"):
// render each extracted body through the shipping mailframe.js and
// actions.js in headless Chromium, run the button heuristic, and print one
// JSON line per message with only the fields below.
//
//   node scripts/ctaeval.mjs <dir>
//
// <dir> is the script's private temp dir: <dir>/bodies holds ctaeval's
// manifest.json and bodies, <dir>/profile becomes Chromium's profile.
//
// The browser, its blocked network and the local server are
// scripts/evalbrowser.mjs, shared with trackeval. Remote images are off
// here too (the frame's CSP has no https:).
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { createServer as serve, inBrowser, staticFile } from './evalbrowser.mjs';

// The page: the frame at the eval's fixed width, the shipping scripts. Its
// own CSP names nothing but itself; a srcdoc frame inherits it on top of
// the frame's own (AGENTS.md), so it is one more wall.
const PAGE = `<!DOCTYPE html><html><head><meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src data:">
<style>body{margin:0} #f iframe.mail{display:block;width:900px;border:0;height:0}</style>
<script src="/static/purify.min.js"></script><script src="/static/dialog.js"></script><script src="/static/actions.js"></script>
<script src="/static/trackers.js"></script><script src="/static/mailframe.js"></script><script src="/eval.js"></script>
</head><body><div id="f"></div></body></html>`;
// evalOne renders a body (the string it is called with) and reports what o
// would do: the declared action's presence, the heuristic's pick, the best
// other destination, the score of the pick or else of the top candidate,
// the top candidate when nothing is picked, and how many links showed.
// Link text is capped at 60 code points and destinations are reduced to
// their host here, in the page, so nothing more leaves it.
const EVAL = `window.evalOne = async function (html) {
  var holder = document.getElementById('f');
  holder.replaceChildren();
  var built = Pneu.renderMailFrame(String(html), {}, location.origin, {});
  var loaded = new Promise(function (r) { built.frame.addEventListener('load', r, { once: true }); setTimeout(r, 8000); });
  holder.appendChild(built.frame);
  await loaded;
  await new Promise(function (r) { setTimeout(r, 30); });
  var A = Pneu.actions, g = A.guess(built.frame, [location.origin]);
  holder.replaceChildren();
  var host = function (u) { try { return new URL(u).hostname; } catch (e) { return null; } };
  var text = function (s) { return A.cap(String(s || ''), 60).text; };
  var best = g.pick || g.ranked[0] || null;
  return {
    declared: !!built.action,
    pick: g.pick ? { text: text(g.pick.text), host: host(g.pick.url) } : null,
    runnerUp: g.runnerUp ? { text: text(g.runnerUp.text), host: host(g.runnerUp.url), score: g.runnerUp.score } : null,
    score: best ? best.score : null,
    top: !g.pick && best ? { text: text(best.text), host: host(best.url) } : null,
    candidates: g.candidates,
  };
};`;

// createServer serves the page, eval.js and the shipping scripts, and
// nothing else: no route reads the temp dir. A request whose Host isn't
// the server's own address (a rebinding page in another browser) gets 403.
export function createServer() {
  return serve({
    '/': { type: 'text/html; charset=utf-8', body: PAGE },
    '/eval.js': { type: 'text/javascript', body: EVAL },
    '/static/purify.min.js': staticFile('purify.min.js'),
    '/static/trackers.js': staticFile('trackers.js'),
    '/static/mailframe.js': staticFile('mailframe.js'),
    '/static/dialog.js': staticFile('dialog.js'),
    '/static/actions.js': staticFile('actions.js'),
  });
}

const EMPTY = { declared: false, pick: null, runnerUp: null, score: null, top: null, candidates: 0 };

async function main(dir) {
  const bodies = path.join(dir, 'bodies');
  const manifest = JSON.parse(fs.readFileSync(path.join(bodies, 'manifest.json'), 'utf8')) || [];
  const counts = { declared: 0, picked: 0, none: 0, errors: 0 };
  const summary = (blocked) => process.stdout.write(JSON.stringify({ summary: { messages: manifest.length, ...counts, blockedRequests: blocked } }) + '\n');
  if (!manifest.length) { summary(0); return; }

  const blocked = await inBrowser(dir, createServer(), async ({ call, dead }) => {
    for (let i = 0; i < manifest.length; i++) {
      let r;
      try {
        const html = fs.readFileSync(path.join(bodies, manifest[i].file), 'utf8');
        r = await call(html, 20000, 'message ' + i);
      } catch (e) {
        // Counted, not described: the error could quote the message.
        if (dead()) throw e;
        counts.errors++;
        r = EMPTY;
      }
      counts[r.declared ? 'declared' : r.pick ? 'picked' : 'none']++;
      // Only these fields, in this order.
      const line = { domain: manifest[i].domain, declared: r.declared, pick: r.pick, runnerUp: r.runnerUp, score: r.score, top: r.top, candidates: r.candidates };
      process.stdout.write(JSON.stringify(line) + '\n');
    }
  }, { debug: !!process.env.CTAEVAL_DEBUG });
  summary(blocked);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const [dir] = process.argv.slice(2);
  if (!dir) { console.error('usage: node scripts/ctaeval.mjs <dir>'); process.exit(2); }
  try {
    await main(dir);
  } catch (e) {
    // A category, never the error itself: it could quote a message.
    console.error('ctaeval: ' + (/^chromium /.test(e && e.message) ? e.message : 'the browser run failed'));
    process.exitCode = 1;
  }
}
