# Updates and agent callouts: working notes for agents

Part of the working contract: AGENTS.md is the index and the rules that hold
everywhere, and this file is its detail for `internal/update`, `internal/callout`, `pneu update`, `pneu agent`.
Read it whole before the first edit there. Its rules bind as AGENTS.md's do.

- Agent callouts (`internal/callout`): `pneu agent` asks the daemon for
  its `situation` and hands `omarchy-agent-prompt` one fixed template per
  situation, as one argv element. The only values in it are local: the
  situation code, this binary's revision, the config's SSH target, the
  server's revision only as 40 hex (else "unknown"), and on a server its
  own account names (a client's prompt only counts the failing accounts:
  their names are the server's). Never a
  server's error text, its name for itself, or anything SSH printed; the
  prompt says what it reads from the server is data. Golden prompts in
  `internal/callout/testdata` (`go test ./internal/callout -update`, then
  read the diff).
- Versions (`internal/update`, docs/client.md "As built: step 7"): two
  builds are the same only at one revision with neither modified; which is
  older is only `git merge-base --is-ancestor` in this machine's recorded
  checkout after a fetch, run by `pneu update` (never by the daemon, never
  from a timestamp: `vcs.time` and commit dates are never read), cached
  per revision pair in `skew.json` for the daemon to read. Anything
  undecided is `different`. `status.json`'s `server.update` and the page's
  `link.update` carry only the enum and 40-hex-or-`unknown` revisions.
  `pneu update` takes code only from the recorded remote (refusing one
  whose URL changed), fast-forward only, builds beside the live binary
  before touching anything, records `update.json` before deploying, and
  rolls back binary, checkout (only if still clean at the new revision)
  and service as one transaction; readiness is the control socket's
  `status` at the new revision with a new instance plus Auth's cookieless
  403 on loopback carrying `Pneu-Policy` and the same `Pneu-Instance`
  (U5: every policy-writer answer names its process; `status` says
  `listening` only once HTTP is bound). Before the yes only git runs, on
  the recorded checkout, and every read-only git call is
  `--no-lazy-fetch` with `GIT_NO_LAZY_FETCH=1` (a partial clone must
  never fetch a revision the server named); the live binary's build is
  `debug/buildinfo`, never a Go subprocess. Every child inherits the
  update lock (fd 3) so a killed updater's build still holds it; the
  staged build is `.pneu.new.<tx>`, fsynced, re-hashed before the rename;
  directory syncs and the record's removal are checked; the target is
  always held to full readiness (a legacy-style answer is only accepted
  for the old build in a rollback, when update.json's `oldLegacy` says
  so); an unreadable baseline is never "no baseline"; branch and HEAD are
  read again (one snapshot) at every exit that speaks of the checkout,
  shortcuts and `--check` included, never assumed; mutating git runs
  with hooks, auto gc, auto maintenance and fsmonitor off; the network
  fetch and read-only git don't inherit the lock (a credential daemon
  would keep it); `update.json` and
  `skew.json` are parsed by token (docs/client.md "As built: step 7,
  review fixes"). Tests: temp repos, real Go builds of a stub module
  through a wrapper, a fake systemctl, a control socket and HTTP
  listener playing the daemon; never the real ones.
