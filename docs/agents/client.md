# Clients, peers and server work over SSH: working notes for agents

Part of the working contract: AGENTS.md is the index and the rules that hold
everywhere, and this file is its detail for `internal/peer`, `internal/client`, `internal/link`, `internal/remote`, `internal/tailscale`, `cmd/pneu`'s client, peer, relay and remote-account files.
Read it whole before the first edit there. Its rules bind as AGENTS.md's do.

- The peer listener (`internal/peer`, docs/client.md "The link"; only with
  `"peer": {"port": N}` in the config, and only with the control socket up)
  binds this node's own tailnet addresses from tailscaled's LocalAPI
  (`internal/tailscale`: the fixed root-owned socket, never a path from the
  environment, 2s per call), reconciled every 10s, never a wildcard. TLS
  1.3, HTTP/2 only, `RequireAnyClientCert`, no session tickets; the pin (SPKI
  SHA-256 in the live generation of `peers.json`) and the whois predicate are
  checked in `VerifyConnection`, and a connection is registered only after
  its full handshake (Go checks the client's CertificateVerify after
  VerifyConnection), under the lock a reload takes. Each connection holds a
  60s whois lease, renewed by a 10s sweep whatever it carries, and is closed
  with all its streams when the lease lapses or whois refuses. A lease
  runs on two clocks (`peer.Clock`, lease.go): the wall clock, which a
  suspend can't stretch, and the awake monotonic one, which a backward
  step can't; it has lapsed when either says so, and its time left is
  the smaller, at registration, `Identify`, the sweep and the timer. A
  lease runs from a reading taken before the whois that grants it,
  admission's or a renewal's; a renewal answered after the old lease ran
  out closes, never extends; the sweep closes a lapsed connection under
  its lock, asking whois nothing, and a renewal rechecks its lease under
  the lock as it takes its reading. A wake (`Woke`) closes every
  connection, and a handshake whose whois came before it doesn't
  register. Every request
  goes through `web.PeerHandler`: the peer is looked up afresh
  (`Identify`), Host must be a listener address, there's no cookie, Origin
  or nonce, `Page.Origin` is the peer record's (`Server.origin`, never a
  header), and every answer carries `Pneu-Protocol`. Routes come from the
  table: `Local` ones aren't served there unless `Upstream` (`/events`);
  `PeerOnly` (`/peer/hello`) exists only there. Logs name peers and nodes,
  never certificates or pins.
- The client daemon (`internal/client`, `internal/link`; docs/client.md "As
  built: step 5a") serves pneu.localhost behind the same `Auth`, answers
  `/open`, `/theme.css` and `/events` itself, and proxies only routes in
  the table (`web.ClientRoutes`; anything else is a local 404, and a
  `Service-Worker` request a 404). Up go no cookie, Origin, Referer,
  Authorization, forwarding or hop-by-hop headers, and no validators on
  `/static/`. Down comes only what `Admit` rebuilds after Check (one
  Content-Type, Content-Length, part ranges, a rebuilt disposition, a
  checked Location), installed on the policy writer at the first final
  status: 1xx swallowed, trailers dropped, never Set-Cookie, ETag or the
  server's cache or security headers. No body ever goes out without a
  Content-Type (net/http would sniff one, nosniff or not): only 204, 304
  and 301/302/303/307/308 may be untyped, and they carry no body, on both
  the server's writer and the proxy's. A local failure says `Pneu-Link:
  not-sent` only when no connection was ever handed to the request
  (GotConn), else `unknown`; a compose form's own POST `/send` gets the
  client's send page instead (compose class, never reloads itself). The link dials only the address its own
  tailscaled gives for the pinned StableID after a whois passes, over one
  transport per up period whose connections all close when it goes down or
  its 60s whois lease lapses; `link.PinnedTLS` is the only place
  `InsecureSkipVerify` may appear. Its state is a local reason code, never
  server text. Credentials: `peer/client.pem` and `peer/pin.json` in the
  state dir (0700 dir, 0600 files, checked on every load), never
  config.json. The client daemon holds an flock on `peer/daemon.lock`
  (never replaced) for its life and won't run without it or without its
  control socket, both taken before it loads credentials; `pneu client
  unpair` sends `unlink` and, with no daemon answering, deletes only under
  that lock. `peer/pair.lock` makes pair (read, then write), unpair (read,
  ask, then delete) and a daemon's start (lock, then load credentials) one
  transaction each, so none interleaves with another. A tracked
  connection's close and its removal are one `once.Do`. A session's close waits for dials
  in flight as well as closing its connections. `Link.Unpair` returns only once every session the link owns
  (pending, live, going down) has finished closing. Pairing runs one fixed `ssh -T -o … -- <target>
  'PATH="$HOME/.local/bin:$PATH" exec pneu peer add --stdin'` (a
  non-interactive SSH session may not have ~/.local/bin on PATH; exit 127
  says so), the request on stdin and the answer parsed strictly
  (`peer.ParseAddResult`).
  Its live side (docs/client.md "As built: step 5b"): exactly one upstream
  `/events`, whose first event must be `hello` and after which only
  `syncing`, `sync`, `account`, `auth`, `status` and `view` pass, each
  ≤ 64 KiB, decoded into its `web` type, held to shape (accounts in the
  link hello's set, enums, plain bounded text, a view's gen above the
  last) and re-encoded; never raw bytes, never `link`/`theme`/`hello`
  from upstream; every byte and block charged to a token-bucket budget
  (`client.Budget`) before parsing, over it the stream closes and backs
  off, reset only after 60s healthy. 60s of silence calls down the
  session that carried the stream (`Link.Stalled(id)`), never a later
  one. Account names are `config.ValidName` everywhere, exactly
  `^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`: refused (never cleaned) at the
  server's config, `pneu account add`, the link's hello and the handshake;
  a suggested command shows `<account>` for anything else.
  Sleep (`internal/wake`, docs/client.md "Waking from sleep"): every Go
  timer stops in suspend, so the link, the client's status.json and a
  server's status.json, sync, peer listener and phone listener watch for
  a wall-clock jump instead (a server's wake closes its clients'
  connections, which redial as after any drop);
  on one the session goes and the link says `starting`, and stays so
  through transient failures for `link.Waking` (the page shows a
  welcome-back progress page off `State.Asleep`). A request that
  finds the link `starting` waits up to `SettleWait` for it; a safe one
  (GET/HEAD, no body) that dies on a live session is retried once on a
  fresh one (`Link.Reconnect`), a mutation never; a failed page
  navigation always gets the error page.
  Pages get the daemon's own `hello` (state as last known, plus `link`),
  `link` on every change, its own desk's `theme`. The server's name shown
  anywhere is the SSH target, never hello's. status.json there is version
  2 (`client.StatusV2`: this daemon's `updated`/`running`, the last valid
  status's counts within limits, `server` in local codes), at most one
  write a second. A page navigation while the link isn't up is the
  binary's own error page (`/client/static/`); `/client/link` (read) and
  `/client/retry` (no input) are the only other `/client/` routes, all
  `ClientOnly` entries in the route table.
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
- `peers.json` (`$XDG_STATE_HOME/pneu`, 0600, O_NOFOLLOW, a generation and
  a hash over its content) is written only by `pneu peer add|remove` under
  an flock on `peers.lock`, a file never replaced (N8), with temp + fsync +
  rename + fsync dir. They hold the lock until the daemon acknowledges
  (`control.ReloadPeers`, 5s) naming generation and hash; a removal is
  acknowledged only once that peer's connections are closed and their
  handlers returned, including connections that closed before it (a
  connection leaves the registry only when finished). No daemon: "applies at next start". No ack: "pending",
  never "done". The server's key pair is `peer/server.pem` (dir exactly
  0700, file 0600, both checked on every load).
