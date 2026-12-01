# web: working notes for agents

Part of the working contract in the root `AGENTS.md`, which says what pneu is and the rules that hold everywhere. This file covers the server's pages: attachments, security headers, the app page's CSP, `/open`, view generations, sending, and how mail takes the theme. `web/static` is governed from here too.

- Attachments (docs: SPEC.md, Thread page): the server picks each one's viewer
  kind (`attach.go`, `data-view`) from the same effective type `/part` serves,
  so the two agree. HTML attachments and Markdown render through
  `renderMailFrame` like a body; Markdown is parsed in the browser by vendored
  marked (Go's stdlib has no Markdown, and this way its output goes straight
  to DOMPurify). Everything else the viewer builds with textContent. `/part` never
  serves an active type: SVG is `image/svg+xml` only to `Sec-Fetch-Dest:
  image` (an `<img>` runs no script), text/plain otherwise. A PDF is the one
  unsandboxed frame, because Chromium's viewer refuses a sandbox CSP; it gets
  `frame-ancestors 'self'` and `X-Frame-Options: SAMEORIGIN` in place of the
  global DENY (`part-pdf`, only on `/part` with a parsed `application/pdf`),
  and nothing else is frameable.
- Security headers come only from the policy classes (`policy.go`: `app`,
  `compose`, `data`, `part-sandbox`, `part-pdf`, `static-svg`), applied at
  the final header write (1xx writes are swallowed) and named in
  `Pneu-Policy` (and the process in `Pneu-Instance`, pneu update's
  readiness check); SVG is never `data`; a handler picks one with `usePolicy`
  or gets `app` for HTML and `data` otherwise. Never set a security header
  (`Clear-Site-Data` included: only `Auth.ArmClearSite` does) in a handler. Routes come only from the table (`routes.go` `Routes`): a
  new route is an entry with its classes and their media types, its
  disposition, Sec-Fetch-Dest, redirect and cache rules, or it doesn't
  exist. `Checker.Check` is the contract; every response in the web tests
  goes through it and through `Checker.Admit`, which the client proxy runs
  on every upstream answer. A route's `Wait` is the client's
  response-header timeout on it (10s unless the handler is slow on
  purpose, as `/send` is).
- A write that changes what a list or thread shows bumps the view
  generation once it has written anything (`viewChanged`, view.go; SPEC.md
  "Other windows"), naming the threads it wrote as the database says, not
  as the page does. `X-Pneu-Window` (`from`) is a hint for skipping one
  page's own refresh; nothing may authorize or trust anything on it.
  `/events` subscribes and snapshots `hello` under the locks that order
  `view`, `account` and `status`: keep new state events behind the same
  locks. A client daemon does the same for its pages under its one mutex.
- A srcdoc iframe inherits the app page's CSP on top of its own meta CSP, and a
  load must pass both. The app page's policy (`web.AppCSP`, the `app` and
  `compose` classes) is therefore exactly `script-src 'self'; object-src
  'none'; base-uri 'none'; worker-src 'none'`: a second script wall that
  names nothing the frame needs, and no service worker (one would outlive
  the page and any fix). Never add `default-src`, `img-src`, `style-src` or
  `font-src` to it.
- `/open?nonce=N` takes a single-use nonce from `~/.local/state/pneu/launch`,
  written by the server at startup and rotated on every successful open. The
  install token stays in the token file and the cookie; never log or print it.
  `pneu open` reads the nonce only after the server answers HTTP, which starts
  after the nonce is written, so it never reads a previous run's file.
- A send is idempotent on its draft id, the form's `message_id`, which
  compose.js keeps with the localStorage draft (a second copy in the
  sessionStorage marker; the submit is blocked if localStorage won't keep
  it). `SendLog` (`$XDG_STATE_HOME/pneu/sends/`, dir 0700, files 0600,
  temp + fsync + rename + fsync dir) holds a reservation for (account, id,
  payload hash) before gmi is handed anything, then the result: accepted,
  accepted-no-local-copy, unknown, or rejected. Only rejected frees the id,
  and only a failure that proves nothing went out is rejected: `ErrBusy`
  (gmi never started) or `gmi.Result.NotSent` (lieer exited on its own
  before its "sending message" line, from a scan of the whole output
  stream, never the tail). After that line, anything short of acceptance
  is unknown, whatever HTTP error follows. A reservation with no result is
  unknown too: "may have been sent", never resent. Same id and hash gets
  the recorded answer; a different hash is refused. The hash is the
  server's, over what it sends. Records are kept 30 days from the last
  submit (`SendKeep`; a replay refreshes it); a submitted draft keeps its
  id until discarded. Mailto unsubscribes use the same log, keyed by
  account, message and mailto. Known limit: httplib2 (lieer's transport)
  resends a POST whose connection dropped, so one `gmi send` can send
  twice; that is lieer's, not patched here.
- An empty list shows pneu's mark (the `mark` template in base.html, the
  drawn cut of brand/mark.svg) as a faint watermark in the theme's colours.
- HTML bodies render in the app's colors unless the sanitized document
  declares a background or text color (inline style, `<style>`, `bgcolor`/
  `text`/`color`/`background` attributes), in which case the frame is the
  off-white sheet. The themed rule is built only from strictly validated
  `#rrggbb`/`light|dark` values read off our own stylesheet; the hostile
  corpus (cases 41–44) covers the detector.
