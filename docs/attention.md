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
asks notmuch for the account's inbox message ids (`MessageIDs("tag:inbox")`)
and judges the ones with no verdict, newest first.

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

- Headers come from the file: `Files("id:…")` → `unsub.Open` →
  `unsub.ReadHeader`, as unsubscribe reads them. A message with duplicate
  files must agree across them or is unverified.
- **Verified** means `internal/unsub`'s DKIM verifier finds a signature
  that verifies, covers From, and whose `d=` is the From address's domain
  or a parent of it (`d=` with at least one dot). Any qualifying signature
  counts, not only the first, so the verifier grows a call that reports
  every verifying `d=`. Gmail's `Authentication-Results` is not consulted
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
  `List-Id` together with the signing domain seen when the rule was made.
- A rule lowers attention on any matching message. It raises to `now` only
  on a verified one (for a list rule, verified under the recorded domain);
  otherwise it is capped at `today`. So nobody can borrow a rule to buzz,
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
- A list still asks notmuch for `tag:inbox`, in chunks, until the page is
  full after filtering.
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
