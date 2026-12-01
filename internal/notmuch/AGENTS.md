# notmuch: working notes for agents

Part of the working contract in the root `AGENTS.md`, which says what pneu is and the rules that hold everywhere. This file covers two notmuch behaviours that look like bugs.

- The Arch notmuch is built with `retry_lock`, so a contended `notmuch tag`
  blocks rather than failing; `Tag()` bounds the wait with a deadline and
  returns `ErrLocked`. A long `gmi pull` stalls triage on that account for the
  deadline, by design.
- `notmuch show --format=raw --part=N` returns transfer-decoded bytes, but text
  parts keep their original charset; use the JSON's inline UTF-8 content for
  text and raw only for binary parts (`Part()` already does).
