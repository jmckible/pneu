# Attention: verdicts, rules and the model

Design for PLAN.md "Attention and the phone", steps 1 and 2 of its order.
The phone listener and web push (steps 3 and 4) are docs/phone.md.

Reviewed adversarially (Codex, 2026-12-11) before any code; the numbered
notes (A1…) point at that review's findings.

## What it is

Every inbox message gets a verdict: a kind and an attention. Lists show a
thread by its attention, the bar counts what interrupts, and the user can
correct any of it. Off by default, per account.

- Kind: `person`, `transactional`, `notification`, `bulk`, `noise`, or
  empty when nothing has said.
- Attention: `now`, `today`, `later`, `never`.

A verdict places a thread in a list and decides whether it buzzes. It never
archives, trashes, unsubscribes, marks read, or writes a tag. Nothing here
writes to notmuch or runs `gmi`.

## Where verdicts live (A2, A5)

`$XDG_STATE_HOME/pneu/attention/<account>.json`: directory exactly 0700
(`Lstat`, no symlink), file 0600, `O_NOFOLLOW`, size-capped, parsed by
token (each key once, nothing after, every field bounded), written temp +
fsync + rename + fsync dir. One writer, the daemon, under a per-account
mutex; `daemon.lock`-style exclusion isn't needed because only `pneu serve`
opens it.

```json
{"version": 1,
 "verdicts": {"<message-id>": {"kind": "bulk", "attention": "later",
              "by": "rule", "final": true, "verified": false,
              "at": "2026-12-11T18:00:00Z"}},
 "rules": [{"from": "a@example.com", "attention": "now", "at": "…"},
           {"list": "x.example.org", "domain": "example.org",
            "attention": "never", "at": "…"}]}
```

- `by` is `rule`, `model` or `user`. A `user` verdict is never overwritten
  by a pass. `final` false means a model may still replace it.
- Not tags: a tag lieer ignores still bumps lastmod, so each one costs a
  Gmail metadata read at the next push and can sit in a refusal that
  replays the user's real changes; a same-named Gmail label is removed
  remotely or read back as a verdict; an ignore list edited later turns
  every verdict into a label.
- A verdict whose message has been out of the inbox for 30 days is dropped
  at the next pass. An unreadable or over-size file is an error the account
  view shows, never "no verdicts": the pass doesn't run and lists fall back
  to showing everything in Inbox.

## The pass

There is no "new since last sync" in the engine, and none is needed: a pass
asks notmuch for the account's inbox messages, ids and files in one run
(`Headers("tag:inbox")`), and judges the ones with no verdict, newest
first, and again any automatic verdict whose files or rules have changed
since it was made.

- Kicked at startup, from `OnSynced` when the sync changed something, and
  after a tag write that can return mail to the inbox (undo). One worker per
  account; kicks coalesce.
- It holds no engine slot and no flock: it only reads. A file that vanished
  under a pull is skipped and comes round again.
- Nothing runs for an account that is `readOnly` (first pull unfinished) or
  has attention off.
- A pass that changed any verdict bumps the view generation once
  (`ViewChanged`) and rewrites status.json.
- The first pass on a large inbox judges the newest 2,000 messages; older
  ones stay unjudged, which reads as `today`.

## Deciding

In this order; the first that answers wins.

1. **A `user` verdict** on the message.
2. **The user's rule** for this sender (below).
3. **GitHub.** `X-GitHub-Reason` on a message verified under `github.com`:
   kind `notification`; `review_requested`, `mention`, `assign`, `author`,
   `approval_requested`, `security_alert` and `invitation` are `today`,
   every other reason `later`. Final.
4. **A known correspondent:** verified, exactly one From mailbox, not one of
   the configured accounts' own addresses, no `List-Id`, `List-Unsubscribe`,
   `Precedence: bulk|list|junk` or `Auto-Submitted` other than `no`, and the
   From address is one the user has written to. Kind `person`, `now`. Final.
5. **Bulk headers** (`List-Id`, `List-Unsubscribe`, `Precedence`): kind
   `bulk`, `later`. Not final: with a model on, the model decides, because
   telling a newsletter from a notice nobody needs is exactly its job.
6. **Otherwise** no kind, `today`. Not final.

A message that isn't final goes to the model when the account has one
(below). Until it answers, and when it can't, the rule's answer stands.

### Who sent it (A1)

- Headers come from the file: the files notmuch names → `unsub.Open` →
  `unsub.ReadHeader`, as unsubscribe reads them, and the signature is
  checked from the same open descriptor. A message with duplicate files
  must agree across them, on headers and on signatures, or is unverified.
- **Verified** means `internal/unsub`'s DKIM verifier finds a signature
  that verifies, covers From, and whose `d=` is exactly the From address's
  domain. Not a parent of it: a parent can be a public suffix (`d=co.uk`
  for `company.co.uk`), and stdlib has no suffix list. Any qualifying
  signature counts, not only the first; one whose `d=` isn't From's domain
  is never looked up. Gmail's `Authentication-Results` is not consulted
  (docs/actions.md: nothing in the message proves it is Gmail's).
- Verification costs DNS and a read of the body, so it runs only where the
  answer can raise attention: a GitHub header, a known-correspondent
  candidate, a rule that says `now`.
- "Written to" is `Recipients("tag:sent")`, the set compose's autocomplete
  already keeps: To, Cc and Bcc of sent mail. To alone was asked for in
  review; notmuch can't tell them apart without reading every sent message,
  and a Cc'd address is still one the user chose to write to.
- DKIM authenticates a domain. On a shared domain, any mailbox there can
  pass as a known colleague. Accepted: it is the same trust the user's own
  mail client gives a From line, and the cost of a miss is one buzz.

### Rules (A4)

- A rule binds either a From address (a message with no `List-Id`) or a
  `List-Id` together with the signing domain seen when the rule was made:
  From's domain, when its signature covered List-Id as well as From.
- A rule lowers attention on any matching message. It raises to `now` only
  on a verified one (for a list rule, From's domain is the recorded one and
  its signature covers List-Id, so a genuine message re-sent with another
  list's header can't borrow that list's rule); otherwise it is capped at
  `today`. So nobody can borrow a rule to buzz,
  and borrowing one to be quieter only quiets the borrower.
- Rules come only from the user. A model's verdict never becomes one: at
  about a thirtieth of a cent a message there is nothing to save, and a
  sender who could train a rule could suppress someone else's mail by
  borrowing their `List-Id`.

## Threads and lists (A7)

- A thread's attention is the highest among its inbox messages; an unjudged
  message counts as `today`. Worked out from the search's matched ids before
  the list is cut into pages, so a thread is in exactly one list.
- Inbox shows `now` and `today`. Later shows `later`, Noise `never`. With
  attention off on every account the two extra lists don't exist in the
  tube and Inbox is `tag:inbox` as before; an account with attention off
  contributes all its inbox threads to Inbox and none to the others.
- A sorted account's `tag:inbox` is read whole, each thread with its
  level, into a snapshot kept until the database or the account's
  verdicts change; the three lists page through it (As built, L1).
- Stations: `7` Later and `8` Noise, on the main line after All. The six
  existing keys keep their numbers.
- Archive, trash, spam, star and unread act in Later and Noise as in Inbox.

## Correction (A6)

Two acts, both POST with the usual checks, both undoable with `z`.

- **This thread.** The page sends the account, the message ids it rendered
  and an attention. Each becomes a `user` verdict. The inverse keeps each
  message's previous verdict.
- **This sender, always.** A preview (`GET`) says exactly what a rule would
  bind: the From address, or the list and signing domain, and whether the
  message is verified. The rule is made only from that preview's token, as
  unsubscribe's preview-then-act works (single use, two minutes). The
  inverse removes it or restores the one it replaced.
- A pass commits a verdict only if, under the account's mutex, the message
  still has none or a non-final one, and the rules haven't changed since
  the pass read them. A correction always wins.
- Every correction bumps the view generation naming the threads as the
  database says (`threadsOf`), and rewrites status.json.

## The bar

status.json gains, per document and per account, `attention`: unread inbox
threads holding an unread message at each level (`now`, `today`, `later`,
`never`), present only when some account has attention on. `unread` and
`senders` keep their meaning. With `attention` present the widget shows
`now` as its number and names those senders. The client rebuilds the
status doc field by field (`cleanStatus`, `StatusV2`), so the field is
added there, bounded, and the link protocol number moves.

## The model (step 2)

### Contract

One message in on stdin, one JSON object out: `{"kind": …, "attention": …}`,
parsed by token, both keys once, kind from the five, attention one of
`today`, `later`, `never`, nothing after. Anything else is no verdict.

### Input (A8)

From, To, Cc, Subject, Date, List-Id, whether it carries bulk headers, and
the first 2,000 runes of the message's inline text/plain part
(`plainPart`). No attachments. Mail with no plain part goes as headers
alone: stdlib has no HTML parser, and a crude strip would hand the model
hidden text. Every field is bounded before it is written.

### Backends, a closed set

- `claude`: `claude -p --safe-mode --setting-sources "" --tools ""
  --strict-mcp-config --mcp-config '{"mcpServers":{}}' --system-prompt …
  --output-format stream-json --verbose --json-schema … --model haiku
  --no-session-persistence`, the message on stdin. `--bare` would be
  simpler, and it reads only an API key, never the subscription login.
- `exec`: an absolute path to the user's own program meeting the contract,
  trusted as the user's. This is how a local model plugs in.
- `codex exec` fits the same shape and isn't built.

pneu opens no connection for either. The vendor's unmodified CLI does,
under the user's own login, and pneu never reads its token.

### Every run proves its isolation (A3)

Measured 2026-12-11 on Claude Code's then-current build: with `--safe-mode`
the run carried no CLAUDE.md, no hook output and no MCP server (1,278 input
tokens against 3,030 without; a canary word from the user's instructions
absent), in 1.7 seconds. That is one build on one day, so the adapter
checks the run's own envelope every time:

- the `init` event's tool list is exactly the structured output tool, its
  MCP server list is empty, and its API key source is `none`;
- the `result` event is a success, one structured output, and its input
  tokens are within a bound for the bytes sent;
- the process ran from an absolute path found once at startup, in an empty
  temp directory, with an environment built from scratch (`HOME`, `PATH`,
  `USER`, `LANG`, `XDG_RUNTIME_DIR`, nothing inherited, so no `ANTHROPIC_*`
  or provider switch can redirect where mail goes).

A run that fails a check gives no verdict and turns the backend off for
that account, with a reason code the account view shows. It stays off
until the daemon restarts.

### Running it (A8)

- One call at a time per account, 60 seconds, its own process group killed
  and reaped on every exit, stdin closed after the message, stdout and
  stderr bounded. Nothing a run printed is logged: only a reason code.
- **A ledger on disk** (`attention/<account>.calls`, same file rules):
  an attempt is reserved before launch, keyed by message id and prompt
  version. A message is sent at most once per prompt version, whatever
  happened to the answer; a restart never re-sends. A daily cap (default
  500) counts reservations, so it holds across restarts.
- New mail goes ahead of backfill. After a failure the backend waits,
  doubling from a minute to an hour.
- The model's attention is capped at `today` in the parser, not by trust.

### What the sender can do

One message per call, no tools, a closed output: a message can only
misjudge itself, and the worst misjudgment is `today` for something that
should be `never`, or the reverse. It cannot buzz.

## Turning it on

`pneu account attention <name> [--model claude | --exec <path> | --off]`
writes `attention` on the account in config.json (`{"model": "claude"}`,
`{"model": "exec", "exec": "/abs/path"}`, or `{}` for rules alone), server
only. The daemon reads config at start, so the command says to restart it.
The account view shows the backend, where mail goes ("Anthropic, through
the claude CLI" or the program's path), and any off reason.

## Not built

A sweep of Later or Noise, the digest, waiting-on-reply, the one-line
"what it wants", `codex` as a backend.

## As built: step 1, the core

`internal/attention` (the enums, the store, deciding, the pass,
correction), `config.Attention`, `pneu account attention`, and the wiring
in `cmd/pneu/main.go`. Where the design above left a choice open or didn't
meet the code, this is what was taken and why.

- **`out` on a verdict.** "Out of the inbox for 30 days" needs a start
  that survives a restart, and `at` is when the verdict was made. A pass
  stamps `out` (same time format, optional) when it first finds the
  message outside `tag:inbox`, clears it when the message is back, and
  drops the verdict 30 days after the stamp. Stamps alone don't call
  `OnChange`: no list changes.
- **The window.** A pass judges the unjudged among the newest
  max(2,000, position of the oldest inbox message holding a verdict). So
  the first pass takes the newest 2,000, later passes take new mail and
  anything a pull skipped, and the backlog below stays unjudged without a
  marker in the file.
- **A rule change re-decides.** Without it a new rule would reach only
  mail that arrives later. Making, replacing or undoing a rule moves the
  file's `revision` on; every automatic verdict carries the revision it
  was made at (`rev`), and a pass re-decides any inbox verdict behind it
  (C7). The commit rule is therefore: under the mutex, the rules are the
  revision the pass read, the message's verdict is exactly the one the
  pass saw (none, or the same verdict), and it isn't the user's. The literal "none or a non-final one" would forbid a rule
  from replacing a final GitHub or correspondent verdict; the non-final
  condition is kept for the model's verdicts (step 2), which replace only
  a verdict that isn't final.
- **Rules bind.** A From rule matches only mail with no `List-Id`; a list
  rule matches the one `List-Id` (lowercased, the id in angle brackets),
  so mail with two List-Id headers matches no rule. A list rule's domain
  is From's domain when a signature by it covered From and List-Id; it is
  empty otherwise, and such a rule never raises. "Verified under the
  recorded domain" is: From's domain is the recorded one and a signature
  by it covers From and List-Id (C3). A rule verdict is final,
  with kind `bulk` when the message carries bulk headers and none
  otherwise (a rule says nothing about kind).
- **GitHub** is From's domain exactly `github.com`, signed by
  `github.com` (C5). `X-GitHub-Reason` needn't be
  in `h=`: a replayed genuine message with another reason can only move
  between `today` and `later`.
- **Bulk headers** for step 5 are the same as step 4's: any `List-Id`, any
  `List-Unsubscribe`, `Precedence` of `bulk`, `list` or `junk`.
- **Unreadable messages.** A file that won't open (a pull moved it) skips
  the message for this pass. A header block `unsub.ReadHeader` refuses is
  judged as a message with no headers: no kind, `today`, not final.
  Copies that disagree on what deciding reads, or on their signatures,
  are unverified, and a preview of them binds nothing (C13).
- **Known correspondents** come from `Recipients("tag:sent")` read by the
  attention engine itself (compose's cache is private to the web server),
  at most once per pass and only after a kick, so after each sync that
  changed something.
- **Correction** keeps a message's kind and its verified flag; only the
  attention and `by` change. Corrections don't call `OnChange`: the
  caller bumps the view naming the threads (`threadsOf`).
- **The file refuses** a user verdict that isn't final, a model verdict
  at `now`, and a rule verdict at `now` on an unverified sender, so only
  the user's own act makes an unverified `now`.
- **The web hand-off** is a field on `web.Server` (`Attention`, interface
  `web.Attention`: `On`, `Highest`, `Kick`), beside `Syncer` and `Push`:
  the web package has no options struct.
- **`pneu account attention`** takes `--model claude` only (`--exec` is
  the other model); `--exec` must name an executable file when it is run.
  On a client it refuses with the ssh command to run on the server: it is
  not a remote verb.
- **Cost.** A pass runs one `notmuch show --body=false` over the inbox
  (`Mail.Headers`, which `notmuch.Account` already has), for ids, dates
  and files at once, in place of the design's `MessageIDs` plus a `Files`
  per message. Its cost is in reading files and DKIM, and only From's
  own domain is ever looked up.

### Review fixes (C1…)

- **C1** A verdict carries `files`: SHA-256 of its files' basenames cut at
  the maildir `:` (flags change on read), sorted. A pass re-judges an
  automatic verdict whose set differs.
- **C2** DKIM keys are looked up at the rooted name
  (`sel._domainkey.d.`), so a search domain can't complete it;
  unsubscribe's lookup is the same call.
- **C3** A list rule raises only when From's domain is the recorded one
  and a signature by it covers List-Id as well as From; Preview records a
  domain only then. Design text corrected above.
- **C4** `readMessage` keeps each copy open, positioned at the body:
  headers are classified and the signature verified from one descriptor.
- **C5** Alignment is exact, `d=` equals From's domain; parents are out.
  Design text corrected above.
- **C6** `unsub.Verifier.VerifyEach(ctx, h, body, eligible)` filters
  signatures (covers From, and the caller's predicate, here `d=` ==
  From's domain) before any DNS or body read, and returns every one that
  verifies (`Signature{Domain, Headers}`, `Covers`).
- **C7** The file has a `revision`, moved on by every rule change, and
  each automatic verdict a `rev`; a pass re-decides verdicts behind it,
  so a restart or mail back in the inbox later is covered. A verdict no
  rule decided, that no rule now matches, only has its `rev` moved on.
- **C8** An inverse records what its correction installed and restores
  only where that is still there (a user verdict with the same attention
  and time; the same rule). `Apply` returns `Undone{Restored, Kept, Rule,
  RuleKept}` for the page to say what stayed.
- **C9** The engine takes an flock on `attention/daemon.lock` (never
  replaced) before its first load and holds it until `Close`. Without it
  every account is `store-locked`: no pass, no write, `On` false,
  corrections `ErrLocked`.
- **C10** A failure after the rename (the directory's open or fsync) is a
  write: memory takes the new state, health is `store-unwritable` until
  the next whole write.
- **C11** A key lookup that times out or fails for now (`unsub.ErrTemporary`)
  gives an unsettled verdict (`tries`, `retry`): retried at 5, 20, 80, 320
  minutes, then settled at `MaxTries` (5). Persisted; the worker wakes for
  the earliest due retry (not before 30s).
- **C12** Over the cap, a write evicts automatic verdicts, those out of the
  inbox first (by `out`), then the oldest; never a user's or a rule. A
  pass admits only as many new messages as the cap leaves room for, so
  eviction makes no work. User verdicts alone over it: `store-full`,
  `ErrFull`.
- **C13** A copy whose signature result differs from another's makes the
  message unverified and Preview `ErrNoSender`.
- **C14** From must be one mailbox syntactically: a `,`, `:` or `;`
  outside quotes, comments, angle brackets and domain literals refuses it
  (net/mail flattens a group to its members).
- **C15** `web.Attention` has `Kick`, and the web's `written` calls it when
  a write adds `inbox` (an undone archive): the push that follows may
  report nothing changed.
- **C16** Not fixed. Nothing serializes config.json writes: `pneu account
  add`, `pneu source set` and `pneu client pair|unpair` read and write it
  unlocked, and `account push` writes push state, not config. `account
  attention` matches them; a lock for config.json is its own change
  across all of them.

## As built: step 1, lists and the bar

`internal/web/attention.go` (the cut, the tallies, the account view's
line), the list and status paths that call it, `/later` and `/noise`, the
tube's two stations, the client's cleaning of the new fields, and the
widget. Where the design above left a choice open or didn't meet the
code, this is what was taken and why.

- **Sorted means on and healthy.** An account's inbox is cut only while
  `On` and its health is `ok`; any other health shows all its inbox in
  Inbox, puts no `data-attn` on its rows and leaves it out of the bar's
  attention. A verdict file that doesn't read must not hide mail in
  Later. The stations follow `On` alone, so they don't come and go with
  a transient health.
- **Unjudged is today, everywhere.** A message with no verdict, including
  the backlog below the pass's window, counts as `today`.
- **The snapshot** (L1, below). Each sorted account's inbox is read whole
  into memory, each thread with its level, and Inbox, Later and Noise
  slice it; the merge across accounts then works on complete lists, as
  the unfiltered one does. Past `snapBound` (20,000 threads) the oldest
  aren't sorted, none of the three lists shows them, and each one's last
  page says `Mail before <date> isn't sorted here · All has it`.
- **The pager's oldest.** Later, Noise and a cut Inbox leave `data-oldest`
  empty. The pager keeps its height and shows the span without the
  timeline. With no account sorted Inbox is byte for byte what it was.
- **`data-attn`** is on rows of Inbox, Later and Noise from sorted
  accounts only; other lists aren't cut and would pay for a lookup they
  don't use. A `now` row's sender is in the accent (colour, not weight,
  the star's colour); a gutter dot was tried at 1.25 device pixel ratio
  and read as a stray mark next to the cursor's bar.
- **The bar's counts.** A thread counts once, at the highest level among
  its unread inbox messages, so the four sum to `unread`; "holding an
  unread message at each level" would count a thread in several and the
  widget's second line couldn't be the total. The document's `attention`
  adds an unsorted account's unread as `today`; `attention` per account is
  only on sorted ones. The interrupt names are `nowSenders`: first names
  of the newest `now` threads, five at most, deduplicated, absent when
  there are none. The tally is a scan like the inbox snapshot's (L8).
- **The widget.** With a well-formed `attention.now` (an own key, an
  integer from 0 to 1,000,000) the number, the accent and Minimal's mark
  go by it, the first tooltip line is `N for now · names` (or `Nothing
  for now`), and the second `N unread in all`. Anything else reads exactly
  as before.
- **The client.** `cleanStatus` keeps `attention` only as exactly the four
  keys, each once, integers up to `client.MaxAttention` (1,000,000), read
  by token, adding up (L11); names as `senders`. An off-shape document-level `attention`
  drops itself, `nowSenders` and every account's attention, and the rest
  of the doc stands, as push's block does, rather than refusing a status
  over a field the widget can do without. Link protocol 2.
- **The account view** gains `attention: {mode, health}`, absent when off:
  `mode` is `rules`, `claude` or `exec` and `health` an engine state
  other than `ok`. `Account.Model` and `Engine.Model` were added so the
  view can name the backend before step 2 runs one. The page says
  "rules, then your own program", never the program's path: the line is
  built from enums alone, as Push's is. A health change sends the
  `account` event itself (L3).
- **Keys** `7` and `8` and their `?` rows exist only where the tube has
  the stations; a page without them ignores the keys.

### Review fixes (L1…)

- **L1–L2, L5, L8–L9: the inbox snapshot.** The per-request chunk scan
  is gone. Each sorted account's `tag:inbox` is read whole (chunks of
  2,000, bounded at `snapBound`, 20,000 threads) into an `inboxSnap`, its
  threads newest first with their levels, cached against the database's
  `Revision` and the account's verdict generation. Concurrent requests
  share one scan (a flight per account and kind); a waiter honours its
  own context, and the flight runs on its own minute-long deadline,
  cancelled by no waiter. After the read the flight reads revision and
  generation again, and on a move scans again, `snapTries` (3) times at
  most; a result that never held still is used by the request that
  asked (a list) but not cached, and not published (the bar). An inbox
  over the bound is cut at the oldest thread kept: older mail is in none
  of the three lists, and their last page says `Mail before <date> isn't
  sorted here · All has it` (`data-unsorted` on the list, which `>` there
  says in place of "No older mail"). There is no frontier: what another
  account has is never dropped. `?page=` past 10,000 or past an int, on
  any list, searches nothing and renders as past the end (no rows, a
  `<` back to page 10,000 at most).
- **L8.** The bar's tally is the same kind of scan over `tag:unread and
  tag:inbox`, and a sorted account's `unread` is that tally's sum, so the
  four always add up to it. Its deadline is its own, before the account's
  other reads start theirs.
- **L4.** A tally missing (an error, the deadline, never holding still)
  leaves `attention` and `nowSenders` out of the document, and every
  account's attention with them: all or nothing, so the widget falls
  back to unread rather than reading a partial count.
- **L9.** `internal/attention` gives each account its own generation,
  moved by a load or a write of that account, and `Engine.Snapshot`:
  sorted (On and ok), the generation and the verdicts, one lock
  acquisition. Verdict maps are copy-on-write (every change clones), so
  a snapshot shares the map and reads levels with no lock at all. The
  global `Generation` and `web.Attention.Highest`/`Generation` went;
  `Engine.Highest` stays, as a snapshot's.
- **L3.** `Options.OnHealth` runs (on its own goroutine) whenever an
  account's health changes, whatever changed it; the server's
  `AttentionHealth` sends the account's view, a view generation and a
  status rewrite. `OnChange` is the server's `AttentionChanged` (view and
  status), as before.
- **L6.** Within one generation the snapshot makes paging stable. When
  verdicts change, a pass calls `OnChange` and corrections name their
  threads, both bumping the view generation, and an open list reloads on
  that as on new mail. Tests: `TestAttentionEvents`, and the real
  engine's in `TestAttentionRealEngine`. Nothing further was done:
  offsets moving between two page loads across generations is the same
  as new mail arriving on any list.
- **L7** (pre-existing: Inbox did the same before attention). A row taken
  by archive, trash or spam remembers the list URL it came from; an
  undo puts it back only on that page, and otherwise refetches the list
  (`triage.putBack`).
- **L10.** The hello carries `stations` (the server's `attnAny`; a client
  daemon passes on the server's once it has one, and leaves it out
  before). A page whose tube disagrees reloads, once per epoch
  (`triage.stationsMoved`), which also rebuilds its key help.
- **L11.** The client keeps attention only if each block adds up to the
  `unread` beside it and the document's are its accounts' (an account
  without a block counting its unread as today); otherwise it drops
  attention and `nowSenders` together and keeps the rest.
- **L12.** The widget's own-property test passes the constructed object
  straight to `model`; without the guard it fails.

## As built: step 1, correction

`internal/web/correct.go` (the three routes, the decider words, undo's
attention half), the undo ring in `tag.go`, `web/static/attn.js` (the
chooser) and its wiring in `app.js`. Where the design above left a choice
open or didn't meet the code, this is what was taken and why.

- **Routes.** `POST /attention` (account, ids, level), `GET
  /attention/{account}/{msgid}` (the preview; `Wait` 30s, the handler's
  own bound 20s) and `POST /attention/rule` (token, level), all `data`
  JSON, `no-store`, in the table and so through the peer listener and
  the client's proxy like `/tag`. Not `Local`; the client's send-page
  case is `/send`'s alone. The link protocol stays 2: the bump for the
  bar's fields is not yet released, and these routes are new, not
  changed.
- **Refusals** are tag writes': unknown account 400, first pull
  unfinished 409, plus attention off 409 and any health but `ok` 503
  (sorted means on and healthy; a correction to an inbox that isn't cut
  would vanish from view). Every refusal comes before a write. A rule's
  token is taken (atomically, single use) before its account is checked,
  so a refused rule wants a new preview; only a bad level is refused with
  the token unspent.
- **Which ids.** Of the ids the page sent, only the account's `tag:inbox`
  messages that are exactly one of them become verdicts; none left is
  400. A thread's level is its
  inbox messages' highest, and a verdict for a message that never was in
  the inbox would never be evicted. The thread page sends
  `data-attn-ids` (its inbox messages); a row sends its matched ids.
- **Who decided** is a closed word on the row and the thread,
  `data-attn-by`: `user`, `rule` (the user's), `model`, `auto` (pneu's
  own header rules) or `none`, from the messages at the thread's level,
  the user's verdict first. The words people read are attn.js's. A row
  also carries `data-attn-msg`, the message that decided (or its newest
  matched), whose sender `s` previews; on the thread page it is the
  message `m` was typed in or the cursor message when that is an inbox
  message, else the newest, taken when `m` is pressed.
- **The preview** has two slots of its own and a queue of eight; it takes
  one before any lookup, and past the queue it is busy at once. It answers the
  message's current verdict (`null`: not judged, today), and either a
  binding and a token or `reason: "no-sender"` (two From headers, copies
  that disagree), in which case the chooser offers the thread alone. A
  DNS failure is 503, not "unverified".
- **The rule** is made from the stored preview only, and the preview says
  what it matches in full: every message from the address that names no
  list, or every message carrying the List-Id, signed or not (decide.go
  matches them so); separately, that only mail signed by the domain can
  be raised to Now. `capped` in the
  answer says a `now` for an unverified sender holds at today (the rule
  is stored at `now`, the judge caps it). There is no result route, as
  unsubscribe has: the write is local and quick, and a lost answer on a
  client shows in the chooser's current mark next time. The answer names
  only the previewed message's thread; the pass the rule pokes moves the
  rest, and its `OnChange` refreshes every window, this one included, so
  a row isn't taken out ahead of it (a user verdict on the thread, or the
  cap, may keep it where it is).
- **Undo** entries carry either tag changes or an `attention.Inverse`
  with the messages it wrote; `z` reaches both through `/tag
  action=undo`. A failed undo says what became of its entry (`undo`:
  `gone`, nothing there; `later`, blocked for now, kept for `z` to try
  again: the first pull, or a tag undo's lock; `dropped`, failed for
  good and let go, so what's under it is next). An attention undo
  re-checks read-only, then attention off or unhealthy (dropped), goes
  through `Engine.Apply` (a failure drops it too: the store refused a
  write, and a stuck entry would block every older undo), and answers
  `kept` (messages changed since and left) and `ruleKept`. Its view
  event names the threads those messages are in at undo time. The page
  never puts a row back from its own copy after an attention undo: it
  refetches the list, and the thread, and says plainly what stayed.
- **The key** is `m`: free in the list, thread and global maps, so also
  inside mail frames, which forward to them. In the chooser, `1`–`4`
  (the dialog owns every key while open, so the view keys are shadowed,
  and the key that confirms is swallowed through its keyup, repeats
  included), `s` for the sender, Esc or `q` to close. It does nothing on
  a row or thread without `data-attn`, and `?` leaves it out unless the
  tube has Later. A thread with more than 500 inbox messages (`/tag`'s
  id limit) isn't offered `1`–`4`; the sender rule still is.
- **On a thread page alone** (no list beside it) a correction keeps the
  thread open, where archive leaves it: the mark changes, and the list
  reloads when you go back, as after any write.
- **The thread's mark** is drawn by app.js from `data-attn` and
  `data-attn-by` at the title's right end, before `.here`, and follows a
  refetch's patched attributes.

### Review fixes (K1…)

- **K1, the exact message.** `notmuch.MessageIDsPage` stripped a leading
  `id:` from the JSON ids, so a Message-ID that is itself `id:x` came back
  as `x`, and a correction could write `x`'s verdict. notmuch's JSON is
  the bare id, always: the strip is gone, for every caller (`/tag`'s
  lookups had the same bug). The correction also keeps only lookup
  results that are exactly one of the submitted ids.
- **K2, whose sender.** `m` in a mail frame lost the frame's message (the
  key went through a wrapper that forwarded the event alone). The
  chooser's identity, the frame's message included, is now taken on the
  keydown; at confirmation the bound row, thread and message must still
  be on the page.
- **K3, what a rule matches.** The preview said "the list …, signed by
  …", understating a list rule: quieter levels apply to every message
  with the List-Id. It now names the match in full and, apart, what can
  reach Now (the bullet on the rule above).
- **K4, undo and the list.** An attention undo no longer reinserts the
  row this page took: another window may have archived it since. The
  list is fetched again, whatever was restored or kept.
- **K5, declined: the rendered ids aren't enforced.** `/attention` sets
  any inbox message of the account among the ids it is sent, not only
  those the page rendered: the same trust as `/tag`. The request is the
  user's own page, behind Host, Origin and the cookie; the id list exists
  so a reply that arrives after the render isn't swept up, and is not an
  authorization boundary.
- **K6, the held key.** The dialog closed on the confirming keydown, so a
  held `3` repeated into the view key 3 while the write was in flight.
  The key is swallowed until its keyup (`attn.js` `Hold`, asked first by
  app.js's key handler). The node tests drive the same chooser model,
  keymap and hold the dialog runs.
- **K7, a chooser outliving its thread.** It is cancelled when its pane is
  cleared, its message's frame is repainted or replaced, its list
  re-renders or its cursor moves, and the bound element is checked again
  at confirmation (a Back that removed the thread writes nothing).
- **K8, undo outcomes** (the bullet above): `gone`, `later` and `dropped`,
  the page discarding, keeping and discarding in turn; health is checked
  before `Apply`.
- **K9, threads at undo time.** The entry keeps message ids; the undo
  resolves them to threads when it runs (notmuch may have merged
  threads since). A rule's undo names its previewed message's thread.
- **K10, eviction.** At the cap, a correction may drop another message's
  automatic verdict (the oldest, out-of-inbox first). `Inverse.Evicted()`
  says how many; when any were, the write also sends an unnamed `view`
  that no window skips, the writer's included.
- **K11, admission.** A preview takes its slot before any notmuch call,
  the queue behind the two slots is bounded at eight (past it, 503 at
  once), and the slots are attention's own: unsubscribe previews keep
  theirs. (Unsubscribe's own preview still looks up the message before
  its slot; unchanged here.)
- **K12, too large a thread.** Past 500 inbox messages the chooser offers
  no thread level and says why; nothing is removed optimistically, and
  app.js refuses the write if asked anyway.
