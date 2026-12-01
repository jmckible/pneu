# push: working notes for agents

Part of the working contract in the root `AGENTS.md`, which says what pneu is and the rules that hold everywhere. This file covers push sync and its state.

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
