# remote: working notes for agents

Part of the working contract in the root `AGENTS.md`, which says what pneu is and the rules that hold everywhere. This file covers server work run from a client over SSH.

- Server work from a client (`internal/remote`, `cmd/pneu/accountremote.go`,
  `relay.go`, `accountstdin.go`; docs/client.md "As built: step 8" and its
  Y1–Y3): `pneu account add|auth|status` on a client runs `ssh -T
  <config.SafeSSHOptions> -- <target> 'PATH="$HOME/.local/bin:$PATH" exec
  pneu account <verb> --stdin'`, the command a fixed string per
  `remote.Verb` (never built from input), the parameters one JSON object
  as stdin's first line (16 KiB; exact keys, each once, strings and
  booleans, all required; `remote.Parse*`). The server answers with
  line-delimited events (`progress`, `waiting`, `consent-url`, `result`,
  `error`; ≤ 8 KiB a line, exact keys per kind, text plain at 500 runes, a
  closing `result`/`error` and nothing after; `remote.ParseEvent`); its
  stderr reaches the terminal only as plain prefixed lines. **No pneu ssh
  ever forwards anything**: every one, consent included, has
  `ClearAllForwardings=yes` (a real-ssh `-G` test holds it against a
  config adding forwards, `Match command` included); never add `-L`, `-R`,
  `-D` or `ClearAllForwardings=no`. auth's consent comes back through the
  relay: the client binds 127.0.0.1:8080 and [::1]:8080 itself, takes one
  `GET /` whose query is Google's callback keys only with this consent's
  state (`remote.ParseCallback`), answers fixed text (never reflecting the
  request), and sends `{"callback":…}` as one more stdin line; the server
  replays it to lieer on 127.0.0.1:8080. The consent URL is opened only if
  `gmi.ValidConsentURL` passes, the one rule every consent URL meets. The
  remote command's context (heartbeat, stdin's end, signals) covers the
  lock wait and every gmi it runs; each gmi pneu account runs outside a
  terminal is a process group of its own (`procgroup.go`): SIGINT, grace,
  SIGKILL to the group, and the lock is released only once the group is
  gone. Consent is bounded at 10 minutes and the token check at 2; on the
  client, a closing event closes the relay and stdin at once (ssh killed
  5s later if it lingers), and the relay has a 3-minute bound for the
  consent URL and 10 minutes from it, with time, size and connection
  limits on its listener. `pneu gmi` on a
  client refuses. Every ssh command pneu prints is `config.SSHHint` (the
  same safe options), or a local `pneu account …` where that exists. Fix
  with agent has a `reauth` situation (`control.Situation.Reauth`, a
  count), and a client's page shows `pneu account auth <name>` instead of
  Reconnect (the server answers that 409 `reauth-on-server`).
