# client: working notes for agents

Part of the working contract in the root `AGENTS.md`, which says what pneu is and the rules that hold everywhere. This file covers the client daemon, the link and waking from sleep (`internal/link` and `internal/wake` are governed from here too).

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
  server's status.json and sync watch for a wall-clock jump instead;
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
