# Push sync, contacts and the Google boundary: working notes for agents

Part of the working contract: AGENTS.md is the index and the rules that hold
everywhere, and this file is its detail for `internal/google`, `internal/push`, `internal/contacts`, `cmd/pneu/push*.go`, `cmd/pneu/contacts.go`.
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
  files 0600, `O_NOFOLLOW`, size-capped, read strictly: encoding/json/v2
  under `internal/jsonopt`, each key once, no unknown key or null, arrays
  stopped at their cap, nothing after): `state.json`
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
- The Google boundary is `internal/google` alone, for push and contacts
  both: one `http.Client` (handed to `golang.org/x/oauth2` by context
  for the token endpoint, its errors classified and never wrapped:
  they print Google's words), constant hosts only (`oauth2`, `gmail`,
  `pubsub`, `people.googleapis.com`, and the fixed photo hosts, today
  `lh3.googleusercontent.com`, asked with no token; tests swap a base
  through an unexported hook, never config or env), no redirects, no
  environment proxy, bodies capped into fixed structs (64 KiB; a People
  list page 4 MiB, a photo 256 KiB), every token answer's scope set
  checked exactly. Failures are `*google.Error{Op, Code}` in a closed
  vocabulary; nothing Google wrote reaches a log, a terminal, a remote
  event, a page or status.json, with one exception: a contact's name and
  address reach pages through `html/template` and `/addresses`' JSON,
  and a photo reaches them only re-encoded, through `/avatar`. Nothing
  from contacts reaches a log, a terminal or status.json.
  `cmd/pneu/pushwords.go` is the only place a failure becomes words, and
  the daemon logs only op and code. Push's health and contacts' (`push`
  and `contacts` in the account view and status.json, pneu's closed
  enums) never feed `sick`.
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
- Contacts (`internal/contacts`, `cmd/pneu/contacts.go`;
  docs/contacts.md): server only, optional per account, read-only, on
  the push project's client with a grant of its own per account (C1;
  exactly `openid email contacts.readonly contacts.other.readonly`, the
  ID token's email the account's and its `sub` pinned on refresh).
  `push/contacts.json` holds the grants, under `state.json`'s rules
  exactly (0600, `O_NOFOLLOW`, size-capped, read strictly, written only by
  the CLI under `push.lock`, generation+1, read only by the daemon), and
  never in `state.json`, whose parser would refuse the key. Its `client`
  must be `state.json`'s. The daemon takes a generation on
  `contacts-reload <gen> <hash>` and reports `contacts-state`; a load
  error is the file and a fixed reason, never the parser's words.
  **It fails closed**: a file it refuses (another client, damaged, wrong
  permissions, no `state.json`, a bad `client.json`) is no contacts at
  all, every cache deleted, every account `failing`. **Generation 0 is
  the missing file**, and only `contacts-reload 0 <SHA-256 of nothing>`
  takes it. **The daemon owns the cache** (`$XDG_CACHE_HOME/pneu/contacts`):
  it deletes every account's not `on`, at start and at each generation;
  `--off` deletes nothing itself, and no ack is pending, never done. A
  photo shows only for a sender verified by DKIM (C7) **when mail
  arrives**, never when a thread opens: a render reads verdicts and never
  starts a lookup. A message has arrived when its oldest file's mtime is
  after the last arrival pass began, less 15 minutes' slack, and a pass
  takes it once (the taken set); a backfill runs at start, after each
  account's first sync and on each index commit, and no user action (a
  read, a star, a move, a label) ever selects one.
