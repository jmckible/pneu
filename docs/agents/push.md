# Push sync and the Google boundary: working notes for agents

Part of the working contract: AGENTS.md is the index and the rules that hold
everywhere, and this file is its detail for `internal/google`, `internal/push`, `cmd/pneu/push*.go`.
Read it whole before the first edit there. Its rules bind as AGENTS.md's do.

- Push sync (`internal/google`, `internal/push`, `cmd/pneu/push.go`;
  docs/push.md, its "As built" sections): server only, optional per
  account; the 30s poll is untouched and push only adds syncs. A Gmail
  watch per mailbox (`INBOX` changes only) posts to topic `pneu-<account>` in the user's **push
  project**, a GCP project of its own (never lieer's) with its own
  Desktop client; the daemon keeps two `:pull`s outstanding on
  subscription `pneu-<account>` with the owner's token (`pubsub`,
  `openid email`; `sub` pinned at init), and each mailbox's token is only
  `gmail.metadata` (getProfile, watch, stop). A message is only a nudge:
  `Engine.Nudge(account)` then ack; its body is never decoded, so a
  forged one can only cause a sync. One server per push project
  (subscriptions carry a `pneu-install` label; another's is refused).
- Push state is `$XDG_STATE_HOME/pneu/push/` (dir exactly 0700, `Lstat`;
  files 0600, `O_NOFOLLOW`, size-capped, parsed by token): `state.json`
  (generation, project, install, client, owner, accounts `on` |
  `off-pending`, refresh tokens) and `client.json`, written only by the
  CLI under `push.lock` (never replaced; temp + fsync + rename + fsync
  dir, generation+1, SHA-256 of the bytes), never config.json. The daemon
  only reads them, holds `daemon.lock` for life, and applies a generation
  on `push-reload <gen> <hash>` (`ok` | `stale` | `mismatch`; workers
  cancelled and joined before `ok`, no network in the handler);
  `push-state` reports instance, generation and health. The CLI decides
  "no daemon" only by taking `daemon.lock`; no ack is "pending", never
  "done". Consent and network calls run outside `push.lock`, and every
  commit re-reads under it and refuses what changed meanwhile; the one
  exception is `--off`: off-pending, ack, refresh and `users.stop`,
  removal, holding the lock throughout, since released around the stop
  a concurrent `account push` could start a watch the stop then ends
  (`users.stop` ends every watch on the mailbox). Topic, subscription
  and grants stay.
- The Google boundary is `internal/google` alone: one `http.Client`,
  three constant hosts (`oauth2`, `gmail`, `pubsub.googleapis.com`; tests
  swap a base through an unexported hook, never config or env), no
  redirects, no environment proxy, bodies capped at 64 KiB into fixed
  structs, every token answer's scope set checked exactly. Failures are
  `*google.Error{Op, Code}` in a closed vocabulary; nothing Google wrote
  reaches a log, a terminal, a remote event, a page or status.json.
  `cmd/pneu/pushwords.go` is the only place a failure becomes words, and
  the daemon logs only op and code. Push's health (`push:` in the account
  view and status.json, closed enums) never feeds `sick`.
- Push consent: pneu builds the URL (PKCE, state, the owner's nonce),
  which must pass `gmi.ValidConsentURL`. On the server it binds
  127.0.0.1:8080 and [::1]:8080 (Go's default bind: a TIME_WAIT passes,
  a listener never does) and holds them until the callback; from a client the relay forwards the callback
  line and the server checks `state` against its own consent in constant
  time and exchanges only the code (remote verbs `push`, `push-off`,
  `push-init`; the push client JSON travels as its three fields). A
  working stored grant is reused unless `--reconsent`. An owner consent
  must be the pinned `sub` (a new owner only with `push init
  --replace`, every account off); a mailbox consent must be the
  configured address by `getProfile`, and no two accounts one address. pneu never revokes a grant;
  it points to the permissions page with the owner caveat (an owner that
  is also a pushed mailbox loses both grants to one revocation).
  Tests use `internal/google/googletest` (a fake of every call, failure
  injection, a fake clock), never real Google.
