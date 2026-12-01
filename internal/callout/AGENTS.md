# callout: working notes for agents

Part of the working contract in the root `AGENTS.md`, which says what pneu is and the rules that hold everywhere. This file covers what `pneu agent` may hand to an agent.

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
