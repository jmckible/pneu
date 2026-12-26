# Attention: the model, corrections, arrival: working notes for agents

Part of the working contract: AGENTS.md is the index and the rules that hold
everywhere, and this file is its detail for `internal/attention` and its `model`, `internal/web/correct.go`, `web/static/attn.js`.
Read it whole before the first edit there. Its rules bind as AGENTS.md's do.

- The model boundary is `internal/attention/model` alone (docs/attention.md
  "As built: step 2"): nothing else starts a classifier, and pneu opens
  no connection for it. `claude` runs the CLI `FindClaude` resolved once
  at startup (absolute, symlinks resolved, never under an
  `agent-accounts` dispatcher directory) with the fixed argv
  (`claudeArgs`: `-p --safe-mode --setting-sources "" --tools ""
  --strict-mcp-config --mcp-config '{"mcpServers":{}}'
  --system-prompt-file <file>`, the `Schema` constant, `--output-format
  stream-json --verbose --model haiku --no-session-persistence`, pinned
  literally in `TestClaudeChild`; move `PromptVersion` with the prompt
  or schema). The prompt (`SystemPrompt`, and the owner's notes, when
  there are any, as `notesSection`'s marked section) goes only in that
  file, 0600 in the run's own 0700 directory beside the working
  directory: never in the argv, which /proc shows every user;
  `exec` runs the configured absolute path, resolved once. Both files
  pass `model/trust.go`: regular, owned by root or our uid and not group-
  or world-writable, the directory likewise, a claude script only in a
  root-owned directory; re-`Lstat`ed before every run, checked again on
  any change, `untrusted` (off until restart) if it fails. That guards
  against an accidental wrapper or a file others can write, not against
  an attacker running as the user. Every child gets an environment built
  from scratch (`model.Env`: `HOME` and `USER` from the user database
  only, never inherited; `PATH=/usr/local/bin:/usr/bin`, `LANG=C.UTF-8`;
  never `CLAUDE_CONFIG_DIR`, `ANTHROPIC_*`, a provider switch, a proxy or
  anything inherited), an empty temp working directory, its own process group
  SIGKILLed and waited for on every exit, 60 seconds, stdout and stderr
  bounded. With any model configured the daemon sets its own
  `RLIMIT_CORE` to 0, soft and hard, at startup (`model.NoCoreDumps`), so
  every child inherits it, gmi and notmuch included; never raise it, and
  know a piped `core_pattern` honours it only if its helper reads `%c`
  (systemd-coredump does). Every claude run's envelope is checked a line
  at a time: one init, first, tools exactly `StructuredOutput`, no MCP
  server, `apiKeySource` `none`; one result, last, a success, input
  tokens at most 2,500 plus the bytes sent and the notes; the answer read strictly,
  attention never `now`. An isolation failure any line shows wins over
  any other failure of the run and turns that account's model off until
  restart. The envelope proves no tools, no MCP, no API key and input
  within the allowance; it can't prove nothing else reached the model
  (short extra instructions fit in the allowance). The message goes as
  one JSON object (`Input.Encode`), never text spliced into a prompt,
  its body `notmuch.PlainPart`, or with none the visible text of
  `notmuch.HTMLPart` (`htmlText`: hidden elements skipped, an end tag
  that may not close a hidden element in a browser ignored, text, never
  markup; docs/attention.md "As built: text for HTML-only mail"), never
  an attachment or anything under one, and only while it is in the
  inbox with the files its verdict was judged from, checked again
  before the answer commits. Besides the
  message, only `earlier` leaves the machine: the date and subject of up
  to five other messages from its single From address, dated in the 14
  days before it (`notmuch.Recent`, the query only the address's
  letter-and-digit words as one phrase, each result's From compared
  exactly); never their bodies or anything else. The owner's notes
  (`attention.txt` beside config.json, `model.LoadNotes`: read once at
  startup, regular, ours, not group- or world-writable, `O_NOFOLLOW`,
  4 KiB, UTF-8, no control characters but newline and tab, refused
  never cleaned) go in claude's prompt or exec's `notes`; a refused file
  is a `model.NotesCode` in the account view, never its text, and the
  model runs without them. The effective prompt version
  (`Classifier.Prompt()`: `PromptVersion`, plus 8 hex of the notes'
  SHA-256) keys the ledger and is recorded on each model verdict; a
  change re-judges the inbox's model verdicts from another version, never
  a user's, a rule's or a kept one. Failures are
  `*model.Error{Code}` (`*model.SetupError` at startup, its detail for
  the log alone); nothing a run printed reaches a log, a page or
  status.json, and the account view names backend and state by enum,
  never a path. A call is reserved durably in `attention/<account>.calls`
  before it starts, the daily cap (UTC day) checked at that moment; a
  message goes at most once per effective prompt version while its verdict is
  retained (reservations of evicted verdicts are pruned after 48 hours);
  the answer, kind and attention only, is kept with its reservation, and
  a message due again under a version it was answered under takes it
  with no call. A message whose mail doesn't read from the database for
  its turn waits alone (model `waiting`, `mail`); one that left the
  inbox is dropped.
  Model answers call `OnChange` coalesced, every write included. Tests
  run the test binary as a fake CLI (`model/fake_test.go`, hard-linked,
  never a symlink), never the real one.
- Attention corrections (`internal/web/correct.go`, `web/static/attn.js`;
  docs/attention.md "Correction", docs/inbox.md "As built: 4"): `POST
  /attention` makes the ids the page rendered (only the account's inbox
  messages exactly among them) `user` verdicts. A rule comes only from
  the user, only through a preview's token (`GET
  /attention/{account}/{msgid}`, single use, two minutes; its own slots,
  taken before any lookup; `POST /attention/rule` takes the token and a
  level, never a sender). The chooser fetches the preview on every open
  and arms a rule only once its binding is drawn; before that a level
  acts only on the thread the user picked. The preview's `github` and
  `bot` are the server's reading of the headers decide reads, never the
  page's. Its `recent` (`Engine.Recent`) is apart from the binding and
  the token: at most five, 30 days back from the engine's clock, a
  subject 200 runes, from the local database only, null when no lookup
  ran or on a failure that is never logged and never fails the preview
  (`[]` only for a search that found none), drawn by `textContent`.
  Every sender value the chooser draws is its own `untrusted` field
  among the page's words, never spliced into them. It is not `earlier`: the model's 14 days, its contract
  and what leaves the machine don't change with it. Both
  refuse as tag writes do, plus attention off or unhealthy, undo
  through the tag ring (`Engine.Apply`; a failed undo answers `undo`
  `gone` | `later` | `dropped`, and only `later` stays on the ring), and
  write neither notmuch tags nor run gmi. A write that evicted another
  message's verdict (`Inverse.Evicted()`) also sends an unnamed `view`.
- Later's and Noise's why-line (docs/inbox.md "As built: 5") is fixed
  words the server maps from the placing verdict's enums (`whyOf`: kind,
  who decided, whether it was the user's rule), from the verdict
  `attnBy` picks, so it and `data-attn-by` agree; never sender text, never
  a word the page reads off mail. The phone draws it only on Inbox's Now rows. Anything the why-line shows is in
  `Verdict.same`, so a change to it notifies and moves the view.
- Arrival (`internal/attention/arrival.go`; docs/attention.md "As built:
  arrival"): the cutoff is the process's start (`Options.Now` at `New`),
  and only `Verdict.Arrived` is stored. An arrival is set once, on a
  message's first verdict, from its oldest file's time, which is
  Gmail's `internalDate` (lieer sets it): unread, after the start,
  within 30 minutes before `Options.Now`, and confirmed by notmuch just
  before the commit. Later verdicts carry it; a re-decision may remove
  it, and nothing ever adds one. pneu's own inbox writes are quiet in
  memory: `web.Server.quiet` calls `Engine.Quiet` before any write
  adding `inbox`, and `Quiet` never waits on the store or fails. A
  verdict dropped within the hour of its making goes quiet too.
  Inventing an arrival is the failure to avoid; losing one is accepted.
  The phone's buzz is the one reader (`Verdict.Buzzes`, `OnBuzz`, a
  pass's first verdict only; docs/attention.md "Read by the buzz").
- GitHub's rule (decide.go; docs/inbox.md "As built: 1"): the event test
  reads only notmuch's id and the first non-empty line of
  `notmuch.PlainPart`'s text, only for mail verified under `github.com`
  with an event-shaped id, and from exactly one file, and can only
  lower, to `never`; a failed read defers that message (`errDefer`),
  never the pass or the account, and `Run` schedules the pass that
  retries it. A bot (`headers.Bot`, the one bit of From's name kept) is
  never `now`, by a rule or as a known correspondent. Any change to how
  `decide` judges GitHub's mail moves `HeaderRules`, or stored verdicts
  keep the old rule; the bump re-decides only GitHub's mail.
