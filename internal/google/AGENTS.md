# google: working notes for agents

Part of the working contract in the root `AGENTS.md`, which says what pneu is and the rules that hold everywhere. This file covers the Google boundary and push consent.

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
