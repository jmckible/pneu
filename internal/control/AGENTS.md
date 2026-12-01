# control: working notes for agents

Part of the working contract in the root `AGENTS.md`, which says what pneu is and the rules that hold everywhere. This file covers the control socket.

- The control socket, `$XDG_RUNTIME_DIR/pneu/control` (`internal/control`,
  docs/client.md), is the only way a process outside the browser talks to
  the server, and no page can reach it: one command line per connection
  from a fixed set (`launch`, `status` (build, instance, `listening` once
  loopback HTTP is up), `reset-window` (arms
  `Clear-Site-Data: "cache", "storage"` for the next authenticated
  same-origin top-level navigation, once, either mode), `unlink` (a client's daemon only:
  it drops the link and acks once its connections are closed; `pneu client
  unpair` sends it before deleting anything), `situation` (the daemon's
  view for `pneu agent`: mode, a client's link reason code, the server's
  revision as 40 hex, failing account names, the skew state; JSON on one
  line, parsed by token: each key once, nothing after, every field
  bounded), `update-checked` (a client's daemon only: reread skew.json),
  `peers-reload <gen> <hash>`
  (a client's daemon refuses it), `push-reload <gen> <hash>` and
  `push-state <account>` (push sync, `internal/push/AGENTS.md`; a client's daemon answers
  push off), whose only arguments are a decimal generation and 64 hex
  digits, or an account name, validated before any handler runs), both ends checking `SO_PEERCRED`
  for our uid, the directory 0700 and ours (`Lstat`, no symlink) or the
  server runs without it. `/open` starts no sync. A throwaway server
  (screenshots, the fixture server) sets its own `XDG_RUNTIME_DIR`, or a
  real `pneu open` could launch it.
