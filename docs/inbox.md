# The inbox pass

Decided 2026-12-13, after a day of living on the phone. All five
pieces are built (As built, further down). Piece 2's fold is taken out
again by section 6, decided 2026-12-20, at the end. The
levels (docs/attention.md) are right in direction and close to invisible
in use: the inbox is one list by date, Later and Noise sit behind a
sheet, nothing empties them, and a correction fixes one thread and
teaches nothing. This pass makes the sort the shape of the inbox, makes a
correction a rule by default, and gives the low lists an exit. Reading
only: compose, send and unsubscribe on the phone stay where docs/phone.md
left them. The digest (docs/phone.md "The digest") is not next and may
not be needed once Later can be emptied.

Mockups, drawn over the real pages on the fixture mail, are in
`docs/mockups/inbox/`: `phone-inbox.png`, `desk-inbox.png`,
`phone-strip.png`, `phone-correct.png`, `phone-noise.png`. They show
intent, not pixels; where this text and a mockup differ, the text wins.

## What the day showed

Measured on the owner's two accounts, counts only:

- 58 verdicts in two days, no correction and no rule. Correcting on the
  phone is a hold, Attention…, a level, then a second step for the rule.
- Every `now` verdict was a GitHub notice, and every one of those came
  from one automation bot. Over 30 days that bot sent 93% of the
  account's GitHub mail. It assigns issues and requests reviews, so its
  mail arrives with the reasons the GitHub rule sends to `now`.
- About half of the bot's mail is an event with no words of its own
  (assigned, closed, merged, reopened).
- The inbox itself is kept near empty, so Later and Noise are two more
  places to empty, by hand, one thread at a time.

## 1. GitHub: who sent it, and whether it says anything

The owner's rulings: a bot never interrupts, `today` at most; a person's
mention or review request is `now`; an event is Noise.

The GitHub case in `decide` (docs/attention.md "Deciding", 4) becomes,
for mail verified under `github.com`, first match wins:

1. **An event** is `never`, final. An event is a message whose
   Message-ID has GitHub's event shape (`…/issue_event/…`) and whose first
   non-empty line of inline text is one of GitHub's own: `Merged #N into
   …`, `Closed #N…`, `Reopened #N…`, `Assigned #N to …`, `Unassigned …`.
   Both, by fixed patterns, on every file of the message; anything
   ambiguous is not an event. A review request ("requested your review
   on") is not an event.
2. **A bot** is `today` for the reasons that are `today` now, `later`
   otherwise, and **not final**: with a model on, the model places it
   among `today`, `later` and `never` (a question put to the owner up, a
   status report nobody needs to open down). Never `now`: that is a
   model's ceiling already, fresh or replayed. A bot is a From whose
   display name ends in `[bot]`.
3. **A person** is as the rule is today: `now` under every condition
   there (the signed Cc reason, the strict List-Id, a named owner), else
   `today` or `later` by reason, final.

- **Why From's name.** GitHub's signature always covers From (measured:
  every signature on a fortnight of its mail), every GitHub App's From
  name ends in `[bot]`, and no person's did. `X-GitHub-Sender` says the
  same and is unsigned. A person who names themselves `x[bot]` lowers
  their own mail, which they could do by not sending it.
- **Why the body's line, and what it is worth.** A merge and a review
  request share a Message-ID shape and, to a requested reviewer, a
  reason; only the line tells them apart. It is a heuristic that lowers,
  not a proof of who wrote the line: the signature covers the raw body,
  the line is read from notmuch's decoding of it, and a person can type
  `Closed #12` as a comment. All either new test can do is lower the
  mail it is in; nothing here can make `now`.
- **A user's rule still comes first** (a rule on GitHub mail binds the
  repository's list), with one limit: under a rule at `now`, a bot's mail
  is held at `today`, as an unverified sender's is. The owner's ruling is
  that a bot never interrupts, and a rule made for a repository's people
  shouldn't hand its bot the buzz.
- **Inputs.** `readHeaders` keeps From's display name (it parses and
  drops it today); the id is passed down from `decideOne`. The line comes
  from the same inline text the model's input reads, fetched only for
  mail already known to be GitHub's, verified and event-shaped. A lookup
  that fails defers that one message, keeps the verdict it has, and the
  pass goes on: a failure in `decideOne` otherwise aborts the pass and
  marks the account unhealthy, which one unreadable notice must not do.
- **Re-deciding.** Changing `decide` re-decides nothing by itself. The
  store gains a header-rules version beside `OwnersRev`; when the build's
  is higher, automatic verdicts on GitHub mail are decided again, once, by
  the path a change of owners takes. A user's verdict and a user's rule
  are untouched. A re-decision is never an arrival, whichever way it
  moves a verdict (docs/attention.md "As built: arrival"), so nothing
  buzzes.
- Without a model, a bot's comment stays at the rule's `today` or
  `later`. The owner's notes are where "a comment that opens *Question
  for me* is today, a status report is later" goes; nothing about one
  team's bot is in the code.

## 2. The inbox in sections

`phone-inbox.png`, `desk-inbox.png`. One page, read top to bottom: Now,
Today, then Later and Noise folded.

- **Order.** On Inbox, threads at `now` come first, then `today`, each
  newest first. The level is the thread's (docs/attention.md "Threads and
  lists"), so the order is settled in the snapshot before paging. The
  whole comparator (level, then time, then thread) is applied inside
  each account before `pick` takes its prefix, and `merged` sorts the
  prefixes by the same, then account: a prefix cut by time alone would
  drop a `now` thread older than the page's `today` ones. Pages stay 50.
  An account that isn't cut has every thread at `today` for the order
  only; its rows carry no `data-attn`, as now. With no account cut there
  are no sections and Inbox is the plain list it is now.
- **Headers.** A section header is an `<li>` in the list that is not a
  row: its icon and its name. No count: a total across pages would need a
  count of every uncut account's inbox as well, and the rows are right
  there. It shows on a page that has rows of its section. Keys, the
  cursor, selection and the pager see rows only (row selection already
  ignores other `<li>`s). The cursor starts on the first row, which is
  the first `now` thread when there is one.
- **The fold.** Under every Inbox page, outside the list of rows and
  drawn even when Inbox is empty (an empty inbox over a full Later is the
  case it is for): one row each for Later and Noise when it holds
  anything. Icon, name, the first authors of its newest three threads,
  the number of threads, and on the desk its key (`7`, `8`). It is a link
  to the list. The number is **every thread in the list, read or not**:
  these are piles to clear, and a read newsletter still in Later is still
  in the pile. It is counted from the same snapshots the rows come from,
  so the two agree; past the snapshot's 20,000 bound it says `20,000+`.
- **After a change on the page.** Archiving a row, undoing, or a
  correction that moves a thread between sections can leave a header
  over nothing, a row under the wrong header, or a stale fold. A
  sectioned Inbox therefore takes the server's page again after each of
  those (and after one that failed and was put back), where the plain
  list patches itself in place.
- **The tube keeps its count for now.** The Later station's number is
  unread threads, from the status doc, and the fold's is all threads,
  from the snapshot at render. Two numbers for one list on the desk is a
  wart, taken on purpose for the trial: making the tube's a total means a
  new field in status.json, through `cleanStatus` and the link, and a
  client update. If the two numbers grate, that is the fix; the bar's
  number stays unread `now + today` either way.
- **Both screens.** The same markup on the desk and the phone; only the
  fold's key hint is the desk's. The owner asked to try the fold on the
  desk beside the tube and see.
- The authors in the fold are sender text: escaped by the template, as a
  row's are.

## 3. Icons on the phone

`phone-strip.png`. The thread's strip is Archive, Trash, Star, Unread,
the thread's level, More, as icons. Each keeps its word as the
accessible name. Star still says which way it will go (filled when the
thread is starred). The level button shows the thread's level by its
list's icon (bell for `now`, tray for `today`, clock, struck bell), in the
accent, only on a thread whose account is sorted; a tap opens the
correction sheet (4), which leaves More with Spam alone. Since
2026-12-19 the strip is four, More, Archive, Trash, Reply, with a mark
on the one this mail usually gets, and Star, Unread and the level are
More's (docs/phone-native.md "The strip, for the thumb").

The row sheet keeps its words and gains the same icons beside them: a
menu reads better with both. One icon set, defined once in the phone's
markup and cloned by `touch.js`, in the stations' own stroke. Phone
only: under `{{if .Phone}}` and `body[data-phone]`
(docs/agents/phone.md).

Swiping a row to archive was not in this pass. It is built since, in the
local inbox and on the online lists (docs/phone-local.md "As built: the
online lists' rows and swipe").

## 4. Correction leads with the sender

`phone-correct.png`. One surface, one tap. The chooser (attn.js), on
both screens, opens already holding the rule's preview:

- **What it binds,** exactly as the rule step discloses it today: the
  address, or the list, with its signing domain or the plain statement
  that nothing signed it. A list rule's key is the List-Id alone, so a
  rule made from unsigned mail that names a list binds that list's real
  mail too; that has to be on screen before a level can be picked, by
  touch or by key.
- **Recent mail claiming this address:** up to five subjects with dates,
  the 30 days before now by the server's clock, newest first, so a sender
  who sends more than one kind of thing is visible before a rule hides
  them. It is its own field of the preview (`recent`), apart from the
  binding and the token, which stay as they are (a list's preview still
  carries no From). The query is built as `earlier`'s is (words only,
  one quoted phrase, then an exact comparison of the address); the
  model's own `earlier` and its contract don't change. Bounded in count
  and length. From can be forged, so the list is a hint about the
  sender, never evidence the mail is theirs, and it is worded that way.
  Subjects are the sender's text: `textContent` in the chooser's
  `untrusted` wrapper. A lookup that fails shows none.
- **Four levels**, the current one marked.
- **Scope:** "This sender, always" or "Just this thread". Picking a
  level acts at once: with always, `POST /attention/rule` with the
  preview's token; with just this thread, `POST /attention` as now.
  - Always is the default only when the binding is verified (the address,
    or a list its signature covers) and the mail isn't GitHub's. For an
    unverified binding the default is this thread, and always is still
    there to choose.
  - GitHub's mail defaults to this thread: its rule would bind a whole
    repository's list, people and bots alike, which is the opposite of
    section 1.
  - A preview with no sender (`no-sender`, no token), or one that failed
    or was refused, offers only this thread. A rule is never armed
    before its binding is drawn, and each drawn preview has one usable
    token: a retried GET that issued two uses the one it drew.
  - `now` says what it will do: for this message, held at `today` when
    the sender isn't verified; for the rule, `now` for later mail from
    that address that does verify.

Why a rule by default: a sender mostly sends one kind of mail, a rule
binds an exact address or list and never a domain, and a correction that
teaches nothing is why none were made. The risk is lopsided. A rule that
raises fails loudly, as a buzz. A rule that lowers fails silently and is
final: the model never sees that sender again. The recent subjects and
the marks in 5 are for that case. A sender who really is mixed gets
"just this thread" and a line in the owner's notes.

- On the desk `m` opens it, `1`–`4` pick, `s` flips the scope. `m 3`
  therefore makes a rule where it made a single correction; `z` takes it
  back, and the status line says which was made.
- The preview is now fetched on every open, not only at the rule step:
  a token per open, single use, two minutes. The token store holds 1,024
  and can refuse; a refusal is the failed preview above, not an error
  that blocks the correction.
- The rule reaches the thread it was made from through the next pass,
  unless that thread has a user's verdict, which still wins.

## 5. Later and Noise: why it is here, and Archive all

`phone-noise.png`.

- **Why.** On Later and Noise each row says what it is and who decided:
  the kind in a word when the verdict has one, then `model`, `rule`,
  `your rule` or `you`, both from the one verdict that placed the
  thread. A row placed by the user's rule is marked in the accent: those
  are the ones nothing else will ever look at again. This is how Noise
  earns trust or loses it. A verdict that changes only in who decided
  (automatic to the user's rule, same level) must still count as a
  visible change, which `Verdict.same` doesn't today. On the phone
  Inbox's Now rows carry the line too, online as in the local inbox.
- **The sweep** is the one PLAN.md names: one press files every thread
  the page drew, with one undo. On the desk `A`, only on Later and Noise.
  On Noise it is **Trash all**. On Later it is **Clear**: each row goes
  to its usual Trash or Archive (the server's `usualOf` on the row's
  inbox messages, as the thread strip's mark; a starred row Archive). It
  was first Archive all, everywhere, which left a Later full of an
  app's notices one sweep away from Archive when they belonged in Trash.
  - It sends what the page rendered, per account and action, the message
    ids of each row (AGENTS.md: never `thread:X`), and nothing from other
    pages.
  - **No new route.** It is one ordinary `POST /tag` trash or archive
    per account and action, one after the other, each carrying its rows'
    ids, so every rule a trash or archive already has holds unchanged:
    the read-only refusal, the lock and its deadline, the id cap (500 on
    the phone, 5,000 on the desk, checked on the page for every write
    before anything is sent), the view
    generation, and above all what happens to a write that failed partway
    (no undo, no replay). A single request over two accounts was the
    first design and the review turned it down: it needs an undo entry
    with several owners, its own time budget on both listeners, and its
    own answer to a half-committed batch.
  - **Undo is the page's group.** Each write returns its own undo id;
    the page keeps the sweep's ids together, and the toast or `z` takes
    them back newest first. After one write has succeeded the sweep is
    never sent again whole: a later one that fails is reported by name,
    and the first stays done with its undo.
  - The page takes the server's list again when the sweep ends, however
    it ended.
  - It trashes or archives and nothing else: no mark-read. Never
    automatic. Noise that archives itself after some days would reopen
    "a verdict places and buzzes, nothing else" (PLAN.md); it waits until
    the owner trusts the list.

## The design review

Codex, 2026-12-13, one pass, fifteen findings; all taken except where
said. In section 1: a failed body lookup defers one message (it would
have failed the account), the event test is a lowering heuristic needing
both the id's shape and the line, a bot is held at `today` under a
user's rule too, and "a re-decision can only lower" was false and beside
the point. Not taken: clamping a model's answer for a bot to the header's
level; `later` to `today` is wanted. In section 2: the whole comparator
before the prefix, no header counts, the fold outside the rows and drawn
on an empty inbox, the page refetched after a change. In section 4: the
binding on screen before any level is armed, always as the default only
for a verified binding and never for GitHub's mail, recent mail as its
own field, a failed preview leaving the thread correction. In section 5:
`POST /sweep` dropped for per-account archives, and the why-line's two
faults. Found sound: exclusive list membership, row selection over
non-row items, the cross-site guards and single-use tokens, and that no
re-decision can buzz.

## Where it lands

Names as of 2026-12-13, for an implementer's brief; a moved function is
found by its name.

- **1.** `internal/attention`: `judge.decide` (decide.go; the GitHub
  case, `githubNow`), `headers` and `readHeaders` (sender.go; From's
  display name is dropped there), `githubCcReason`, `githubOwner`,
  `decideOne` and `plan` (engine.go; where the id is known, and where
  `OwnersRev` queues a re-decision), `File.Revision` (store.go),
  `modelable` and `input` (modelrun.go; the inline text).
  Tests: `TestGitHubNow`, `TestGitHubOwnersChange`, `TestDecide`.
- **2.** `internal/web`: `attnViews`, `inboxSnap`, `readInbox`, `pick`
  (attention.go), `merged` and `list` (read.go), `Nav` and `laterUnread`
  (server.go), `templates/list.html` (the row, `data-attn`),
  `templates/base.html` (`station-ico`). The page: app.js's list code
  (`listRemove`, `listToggle`, the undo's re-insert), triage.js's
  reconcile. Tests: `TestAttentionLists`, `TestAttentionPaging`,
  `TestAttentionBound`, `TestListPageBound`, `TestAttentionTube`.
- **3.** `templates/base.html` (`phone-bar`, `phone-sheets`, `#strip`),
  touch.js (`VERBS`, `rowActions`, `sheet`, `threadMore`), app.js
  (`rowSheet`, `rowAct`, `stripSync`), app.css from the phone block's
  opening comment to the end. `web/touch.test.js`; the harness pages
  (`TestHarnessThreadPage -update-harness`); `scripts/phoneshot`.
- **4.** attn.js (`chooser`, `sender`, `preview`, `binding`, `raises`),
  app.js (`attnChoose`, `attnSet`, `attnRule`), `internal/web/correct.go`
  (`attnSet`, `attnPreview`, `attnPreviewJSON`, `attnRule`, `undoAttn`),
  the engine's `Preview`, `CreateRule` and `Apply`, `earlier` and
  `earlierQuery` (modelrun.go). Tests: `web/attn.test.js`, `TestAttnSet`,
  `TestAttnRule`, `TestAttnPreviewNoSender`, `TestUndoOutcomes`.
- **5.** `internal/web/tag.go` (the `/tag` handler, `maxTagIDs`,
  `maxDeskIDs`, the undo ring, `undoTag`), triage.js (`tagArgs`,
  `capTag`), `Verdict.same` (attention.go), `list` in read.go for the
  why-line's fields. No entry in `routes.go` changes.

## Order

1 stands alone and is the server's. 2 before 3 to 5 only because they
share the list's markup. 4 uses 3's icons. Each piece: a fresh
implementer, the checks its change can affect, one review after.

## Not here

Swipe; the digest; sending or unsubscribing from the phone; the tube's
counts as totals; Noise expiring by itself; a line of what a message
wants in place of its subject.

## As built: 1, the GitHub rule

`decide.go` (`event`, `githubEventID`, `githubEventLine`, `HeaderRules`),
`sender.go` (`headers.Bot`), `engine.go` (`judgeFor`, `text`, the
deferral in `pass` and the pass `Run` schedules after it, `plan`'s
`bumped`) and the verdict file's `headerRules`.
Where the design left a choice open or didn't meet the code, this is what
was taken and why.

- **The patterns** are fixed regular expressions, case as GitHub writes
  them. The id, as notmuch gives it: `owner/repo/issue/N/issue_event/N@github.com`
  (singular: an issue's comments are under `issues/N`, and the plural
  never carries `issue_event`) or the same with `pull`. The line,
  trimmed: `Merged #N into ` and a word, `Closed #N` or `Reopened #N`
  alone or followed by a space or a full stop, `Assigned #N to ` and a
  word, `Unassigned ` and a word. Checked against the owner's own
  notices, by shape only: the two id shapes, and every event-shaped id's
  first line either one of these or an `@` mention (a review request and
  the like, rightly not an event). `Unassigned` wasn't seen and is kept
  from the design. A pattern that misses GitHub's real line only leaves
  an event where the rule put it before.
- **Every file.** notmuch shows one file's text, and no wrapper picks
  another, so a message with more than one file is never an event. The
  id is notmuch's, which every file shares. The lookup that reads the
  text must name exactly one file as well: `fileKey` compacts names that
  differ only in directory or flags, so its match alone can't say so.
- **The text** is `Mail.Message` and `notmuch.PlainPart`, the model's
  input's, taken only when the files notmuch shows are the ones deciding
  read. Anything else, a lookup that failed included, defers: that one
  message keeps the verdict it has (none, read as `today`, when it is
  new) and the pass goes on. A quiet account may see no kick for hours,
  so `Run` schedules a pass after one that deferred: 30 seconds (the
  retry floor), doubling to an hour while passes keep deferring, cleared
  by a whole pass that deferred nothing; in memory, as a restart passes
  anyway. The log says
  only that a notice's text didn't read, never the id or the error, which
  can carry the id.
- **A bot's name** is From's display name as `net/mail` decodes it,
  trimmed. GitHub quotes it (`"tidy-bot[bot]" <…>`); unquoted, `[` isn't
  allowed in a name, From doesn't parse, and the mail is unverified bulk,
  `later`, as before. `readHeaders` keeps no name, only `Bot`: From at
  `github.com` and its name ending `[bot]`. Copies of one message agree
  as they did, whatever their names, except GitHub copies that differ on
  being a bot, which disagree and so are unverified.
- **A known correspondent** is never a GitHub bot: the owner may have
  written to `notifications@github.com`, and a bot's signed mail with no
  reason or bulk header would otherwise be `now` by that branch.
- **The model** takes a bot's verdict as it takes any rule's that isn't
  final (`modelable`): its answer's kind replaces `notification`, and
  `checkAnswer` refuses `now`, so its answer is `today`, `later` or
  `never`.
- **Under a rule at `now`** a bot's mail is held at `today` whether or
  not it verified: the test is From at `github.com` and the name.
- **`headerRules`** is the version of these rules the file's verdicts
  were decided under, absent (0) in a file from before. A build whose
  `HeaderRules` differs, higher or lower, takes the owners' path once:
  a new revision, `ownersRev` moved to it, every automatic verdict on
  `github.com` mail decided again in full, the rest only re-stamped. A
  verdict one revision behind, when that revision is the bump
  (`bumped`), is re-stamped even under a user's rule, with no
  verification: the rules haven't changed since it, and deciding it
  again would let a DNS failure hold the rule's `now` at `today`. One
  further behind is decided as before. The
  design said higher; either way keeps verdicts matching the running
  build across a rollback and a return. A new file is born at the
  current version, having nothing to decide again. A re-decision keeps
  an arrival and never adds one, and `OnBuzz` hears only first verdicts,
  so a verdict raised to one that `Buzzes()` by the upgrade still
  doesn't buzz (`TestGitHubHeaderRules`).
- **A rollback** past this build: the previous build's strict reader
  refuses the file once it holds `headerRules`, which every account's
  does after its first pass here. The account is `store-unreadable`,
  attention off, the file untouched, until this build is back, as with
  `arrived` (As built: arrival). Read from the parser, not run.
- **Tests**: `TestGitHubEvents` (each pattern, both id shapes and the
  plural that isn't one, the review request, the words without the id or
  not first, two files, exactly which messages are read),
  `TestGitHubBots` (and a rule at `now`), `TestGitHubBotNotKnown`,
  `TestGitHubBotAgreement`, `TestGitHubBotModel`, `TestGitHubTextDefers`,
  `TestGitHubTextOneFile`, `TestGitHubDeferWakes`,
  `TestGitHubHeaderRules`, `TestGitHubHeaderRulesKeepARule`, and a bot in
  `TestGitHubNow`.

### Review fixes

- **F1** The event id is `issue/N` or `pull/N`; the build had `issues`,
  which misses every event on an issue. The plural is pinned as not one.
- **F2** The patterns checked against real notices by shape (above).
- **C1** A GitHub bot is never promoted by the known-correspondent
  branch.
- **C2** A pass that deferred schedules another, 30 seconds doubling to
  an hour; before, a deferred notice waited for an unrelated kick.
- **C3** The bump re-stamps a ruled verdict on other mail instead of
  deciding it again (`bumped`).
- **C4** `headers` keeps `Bot`, not the name: copies that differ only in
  a display name agree again, outside GitHub entirely.
- **C5** The text lookup must name exactly one file.
- **C6** Not taken: a file at `revision` `maxRev-1` can't take the bump,
  unreachable in use and the owners path has always had it.
- **C7** The tests compare exact read counts, judge a healthy message
  after the failing one, and check the second start moves neither
  `revision` nor `ownersRev`.

## As built: 2, the inbox in sections

`attention.go` (`pick`, `listOrder`, `section`, `fold`, `foldRow`),
`read.go` (`merged`, `list`, `listSection`, `authorList`), `list.html`
(`data-sections`, the header `<li class="sec">`, `<nav class="fold">`),
`base.html` (a `now` bell in `station-ico`), app.js (`sectioned`,
`sectionsMoved`, `refreshList`, `loadList`, `putRow`, `takeRow`,
`undoOnList`, `updatePager`), triage.js (`section`, `homeBefore`,
`putBack`, `savedCursor`, `spanEnds`) and app.css. Where the design left
a choice open or didn't meet the code, this is what was taken and why.

- **One order for every list.** `listOrder` is section (now, then the
  rest), newest first, account, thread; `pick` sorts a snapshot's threads
  at the list's levels by it before taking the prefix, and `merged` sorts
  the prefixes by it. Later and Noise are one section, so their order is
  what it was, ties included; so is every list with no account cut, whose
  threads all have no level. Sorting a snapshot per request is up to
  20,000 comparisons' worth, cheap beside the scan it is cut from.
- **Whether Inbox is cut** is settled before the search, from the
  accounts sorted, so a page past the end of an uncut Inbox is the plain
  page too. `data-sections` on the list says the page is sectioned; a
  plain Inbox's markup is byte for byte what it was:
  `testdata/hostile/app-list.html`, a plain list checked in before
  sections, is still what the template renders (`TestHarnessThreadPage`).
- **Headers.** Now has the bell (Noise's, unstruck: no station has one),
  Today the Inbox tray; Now's header is in the accent, as its senders are.
  The mockups' counts are left out, as the text says.
- **The fold** is a `<nav>` after the rows and the unsorted note. A
  thread's first author is the first name in its author list, `me` for
  the account's own, each name once: three threads from one sender name
  them once. Past the bound the count is what was sorted with a `+`
  (`1,204+`), since the list holds exactly that many; the design's
  `20,000+` is that rule at its extreme. Its screen reader text is
  `, threads N`, as a station's is `, unread N`. On the phone a chevron
  ends the row (CSS only, under `body[data-phone]`).
- **Taken again.** After an archive, trash or spam that took a row or
  closed a thread beside the list, any undo on the list, and a
  correction, each also when it failed and was put back, a sectioned
  Inbox fetches its list again in place, in every layout: beside a
  thread, on its own page wide or narrow, maximized, and on the phone. It
  never reloads. The first build reloaded a list page on its own and the
  phone's, and the review found what that cost: a maximized list's URL is
  its thread's, so the reload opened it again and read it; the narrow
  desk's toast came back without its Undo; the phone's reload didn't wait
  for its stream's hello; and a refresh armed in the split was dropped
  when the window narrowed before it ran. Now `sectionsMoved` asks
  (`sectionsAsked`), and the ask stands until a list fetched after it
  lands (`loadList`, `sectionsDone`), whatever held it off meanwhile: a
  write in flight or a key in the last two seconds, a finger
  (`touchHolds`, taken up again by `touchReleased`), the phone's page
  unsettled (taken up again by its hello), or a layout change. One
  `refreshList` timer carries it with every other in-place refresh, so an
  archive is one fetch; a list page on its own that a view event is
  about to reload anyway lets the reload take it. The fetch is the one
  the split already makes (`fetchMain`, server-rendered, parsed and
  adopted), so the URL, the toast and an open or maximized pane are
  untouched; the scroll offset is the pane's in the split and the
  document's otherwise. A maximized list's other refreshes go in place
  too, for the same URL. Until the fetch lands the in-place patch
  stands: a row put back goes under its own header (`homeBefore`), and a
  leaving row whose successor is past a header doesn't pull the cursor
  into its slot. After it the cursor is on the same row, by account and
  thread, else in the same slot (`cursorWant`).
- **Undo** puts a held row back on a sectioned Inbox only into the render
  it was taken from (`putBack`, `L.render`) and only while no row of its
  thread is listed; once the list has been fetched since, the header it
  sat under may be gone, so the undo just asks for the fetch, as it
  always does after.
- **The cursor's start** is the remembered slot as on every list; on a
  fresh Inbox that is the first row, the newest `now` thread. Headers are
  not in `L.items`, so nothing can land on one. The remembered row is its
  thread and its account (`:a` beside the thread and the slot in the
  tab's storage, `savedCursor`): two accounts' databases can hold the
  same thread id. A thread saved without an account falls back to the
  slot.
- **The pager's span** on a sectioned page is its rows' newest and
  oldest dates (`spanEnds`), not its first and last rows'; Now's rows can
  be older than Today's.
- **Tests**: `TestInboxSections`, `TestInboxNowBeforePrefix` (with two a
  page, a time-only prefix would put a today thread beside Quillmate and
  push Kitchen back), `TestInboxPlainUnchanged` (no account sorted renders
  what attention off does; the markup's history is app-list.html's),
  `TestInboxPagingMixed`, `TestInboxFold`, `TestInboxFoldEmpty`,
  `TestInboxFoldBound`, `TestInboxFoldEscaped`, the attention lists'
  expected orders, and `section`, `homeBefore`, `putBack`, `savedCursor`
  and `spanEnds` in `web/triage.test.js`. The refetch itself is app.js
  and has no browser test of its own; the review's scenarios were run by
  hand in headless Chromium on the fixture (below).

### Review fixes

- **R1** Not taken: a mixed-account Inbox can skip or repeat threads at a
  page boundary when an unsorted account has three or more threads with
  one timestamp there (its prefix comes in notmuch's order, with no
  thread tiebreak, before the merge sorts by thread). Inherited from the
  plain list, which does the same at the same boundary; fetching through
  the tie is its own change, in PLAN.md's loose ends.
- **R2** Archiving, trashing or spamming a thread open beside Inbox that
  has no row there (a Later or Noise thread) fetches the list again, so
  the fold's count and senders move.
- **R3** The remembered row carries its account, and paging clears it with
  the thread.
- **R4**, **R5**, **R7**, **R8** One in-place fetch in every layout
  (Taken again, above): no reload of a maximized list's thread URL, the
  phone's waits for its stream's hello and a finger, a refresh armed
  before the layout changed still runs, and the narrow desk's toast keeps
  its Undo.
- **R6** Undo puts a row back only into the render it left and never
  beside its own thread's row; `homeBefore` puts a Now row whose slot is
  among Today's rows above Today's header, and a Today row whose slot is
  among Now's right under it.
- **R9** Not taken: the tie order is section, time, account, thread where
  the design said thread before account. Only equal times across accounts
  differ, the order is still total and the same in `pick` and `merged`,
  and one comparator's tail for every list is worth more than the
  wording.
- **R10** Not taken: a page past the 10,000-page limit has no fold; it is
  past the end by rule and nothing links to it.
- **R11** Not taken: a cutoff with timestamp zero hides the `+` and the
  unsorted note, as the bound's own note always has; a 20,000th thread
  with no usable date isn't worth a second field.
- **R12** `TestInboxPlainUnchanged` says what it checks and leaves the
  markup's history to app-list.html; `TestInboxPagingMixed` pages a sorted
  and an unsorted account (distinct times within each) at every page
  size, each thread once, `data-attn` only on the sorted account's rows;
  `TestInboxSections` no longer claims to check the cursor. Run by hand in
  headless Chromium on the fixture, each passing: a Later thread archived
  beside Inbox (the fold's count drops, no navigation); a maximized list
  over an open thread marked unread, another row archived (no
  navigation, the thread stays unread); the only Now row archived, the
  fetch, undo (one copy, under a Now header); the last Now row archived
  wide and the window narrowed before the fetch (the header goes); a
  narrow list page's archive (the toast's Undo works through the fetch);
  one archive, split and narrow, one list fetch.

## As built: 3, icons on the phone

`base.html` (`phone-icons`, `phone-ico`, four new names in
`station-ico`, `#strip`), touch.js (`ICONS`, `LEVEL_ICONS`, `levelIcon`,
`icon`, `setIcon`, `rowActions`, `threadMore`, `sheet`), app.js
(`stripSync`, `rowSheet`, the strip's click, `attnMark`) and app.css's
phone block. Nothing on the desk changed: the desk's harness pages
regenerate unchanged.

- **The one set** is a `<template id="icons">` in `phone-sheets`, so on
  every phone page and only there: one `<svg class="ico" data-ico>` per
  name, each drawn by `station-ico`, so in the stations' stroke. Star,
  Trash, Spam and the levels are the stations' own (`starred`, `trash`,
  `spam`; `now`, `inbox`, `later`, `noise` for now, today, later and
  never, as the section headers and the fold use them). Archive, the
  unread envelope with its dot, the open envelope for Mark read, and
  More's three dots are new names in `station-ico`, which no station
  renders. touch.js `icon` clones by name and `setIcon` puts one at the
  front of a button; nothing builds an icon. `web/touch.test.js` reads
  base.html and holds the set to exactly the names `ICONS` and
  `LEVEL_ICONS` use, each once.
- **The strip's buttons are empty in the markup**, each named by its
  word in `aria-label` (they had no `title`, so none was added);
  `stripSync`, which already set Star or Unstar, gives each its icon. A
  phone page without app.js shows an empty strip where it showed words;
  drawing the icons in the markup as well would have been the set twice.
- **The level button** is in the markup on every thread, `hidden`;
  `stripSync` shows it from `main.thread`'s `data-attn` (`attn.level`),
  named `Attention: Today` and so on: the word More's item had, and the
  level, as Star's name says its state. `attnMark` calls `stripSync`, so
  a correction, its undo's refetch and any other refetch redraw it. A tap
  is `attnChoose(null, 'thread')`, the chooser More's Attention… opened.
  The thread's `Attn` level isn't read in base.html: there `.Attn` is the
  thread page's level and every other page's bool.
- **More** is Spam alone, hidden where the phone refuses spam (Trash,
  Spam), as before; `threadMore` takes no `attn`.
- **Colours.** The strip's icons are `--fg` (the words were `--accent`),
  so the level, in `--accent`, stands apart, as the mockup draws it. Star
  is filled (`fill: currentColor` on the icon's group) while the thread is
  starred, and so is a sheet's Unstar item. In a sheet the icons are
  `--muted`, as the views' stations are, and Attention… shows the row's
  level by its list's icon in `--accent`. Unread shows no state: its word
  never did. Icons are 20px, as the bar's and the views'; the buttons
  keep their 52px and the strip its home-indicator inset.
- **Tests**: the corpus's `page-phone-strip-icons` (the strip's names and
  icons in order, no words drawn, 44px at least, the level set apart, no
  set icon outside the strip, the level's tap opens the chooser, Later
  chosen there redraws it as `Attention: Later` with the clock),
  `page-phone-strip-unsorted` (no level button; More is Spam), `strip-star`
  (named and filled after a refetch) and `hold` (each item's icon, and
  Attention…'s the row's level), in both engines.

### Review fixes

- **P1** A thread refetch sent before a write this page made on that
  thread, and answered after it, put the old state back (Today over a
  correction to Later, Star over an Unstar), and the write's own event is
  skipped, so nothing fetched again. Each write's success on the open
  thread records its generation (`T.wrote`, app.js `wroteOpen`: star,
  unread, mark read on open, a list row's toggle in the pane, undo, a
  correction), and `refetchThread` refuses an answer rendered before it
  (`tri.predates`: same epoch, older generation) and fetches again. A
  generation, not send time: an answer sent before the write but rendered
  after it is taken. The same on the desk, where the race was the same.
  `page-phone-strip-stale` holds a refetch, corrects, releases it, and
  ends on Later after one more fetch.
- **P2** Not taken here: the chooser ignoring a click with no pointerdown
  (a screen reader's), and its `tabIndex = -1` buttons, are the chooser as
  it was; piece 4 rebuilds it and takes them there.
- **P3** Not taken: a phone page wide enough for the split opens a thread
  in place with no strip. Older than the icons, and no phone's width
  splits; it goes in PLAN.md's loose ends.
- **P4** `page-phone-strip-icons` checks the level the correction settles
  on, not one it showed for a moment; `strip-star` checks the strip ends
  on an unfilled Star named Star once both unstars answered.
- **P5** `page-phone-strip-icons` checks each strip button is 44px both
  ways, and each icon is `aria-hidden="true"` with a shape that has a box;
  `web/touch.test.js` checks every name in the set has a `station-ico`
  branch with a shape that draws.

## As built: 4, the correction chooser

attn.js (`chooser`, `scopeOf`, `scopeDefault`, `flip`, `nowLines`,
`recentOf`, `preview`, `V` and `plain`, the dialog's `draw`, `line` and
`askPreview`), app.js (the
`?` line; `attnSet` and `attnRule` unchanged but for the words),
`correct.go` (`attnPreviewJSON`'s `github`, `bot` and `recent`,
`attnRecentOf`, `Capped` for a bot), the engine's `Preview` (`GitHub`,
`Bot`) and `Recent`, `fromQuery` (modelrun.go) and app.css. No route
changed; `routes.go`'s entry for the preview was already `data` JSON
with no shape of its own, and `Admit` passes it as it did. Where the
design left a choice open or didn't meet the code, this is what was taken
and why.

- **Before the preview.** A level acts only in a scope that is drawn. While
  the preview is read the scope is neither: no level acts, the levels are
  drawn dimmed, and "This sender, always" is offered but off. `s`, or a
  tap on "Just this thread", picks the thread, and a level then acts at
  once, as the design allows; when the preview lands a scope the user
  picked stays. The other reading, the thread by default until the
  preview lands and then always for a verified sender, would make `m 3`
  a rule or a thread correction by how fast the DNS answered, and would
  switch the scope under a finger. A `3` typed before either is dropped,
  as any key before the chooser has armed already is.
- **A thread too large to set** (more inbox messages than the 500 one
  correction takes) never makes always the default by itself. A
  verified binding that isn't GitHub's starts at always as anywhere; any
  other leaves no scope selected, the levels dimmed, and the note saying
  why the thread can't be set and to pick always; `s` or its button
  picks it, and only then does a level make the rule.
- **Each redraw arms again** (`rearm`): the preview arriving, `s`, a tap
  on a scope. So the rule is never armed until two frames after its
  binding is on screen, and a level never acts on a scope drawn after the
  key went down.
- **GitHub's mail** is From at `github.com` or a List-Id under it, read
  by `Preview` off the headers `decide` reads, wider than decide's own
  GitHub case: defaulting to the thread is the cautious side, and a
  forged From at github.com gains nothing by it. **A bot** is
  `headers.Bot`. Both are the preview's booleans, never the page's
  reading of sender text. `Capped` in the rule's answer is now also true
  for a bot's rule at now.
- **Recent mail** is `Engine.Recent`: notmuch's From of the message, read
  and compared as `earlier` does (`senderOf`), the query `fromQuery`, which
  `earlierQuery` now calls with its own window (its output is unchanged,
  `TestEarlierQuery`). The 30 days end at the engine's clock; the message
  itself is among them (the mockup draws it; a sender with one message
  shows one line); any tags, as `earlier`. Five at most, a subject cut to
  200 runes on the server, the date `shortDate`'s as a list row's (16 at
  most). The page takes it whole or not at all (`recentOf`): anything
  out of bounds is none, never a refused preview. The handler asks only
  after `Preview` found one sender and the token was issued, within 5
  seconds of its own. `"recent": null` (the section isn't drawn) when no
  lookup ran (`Recent`'s nil: no single From, the message gone between
  reads) or it failed, which is logged nowhere; `[]`, drawn as "None",
  only for a search that ran and found none. A list's preview still
  carries no From; its recent mail is its From's. Drawn under "Mail
  claiming this sender, last 30 days", each subject and each date its
  own field through `actions.field`, the `untrusted` wrapper.
- **Sender values** are each their own field. A line the chooser draws
  is parts (`V`): the page's words as text, and each address, list id,
  domain and error its own `untrusted` field between them, bounded by
  its own cap (the preview's, so never cut), never by the line's. The
  signing domain is named once a line (a verified list's is "from and
  signed by"), so "(verified)" and the statement around it are always
  the page's text, whole.
- **Wording.** "This list, always" for a list binding, as the mockup has
  it; "This sender, always" otherwise. The unverified address's note was
  wrong for the rule (it said a rule could never raise the address): it
  now says this message holds at Today and only mail signed by the
  domain can reach Now. Under always, Now's words (`nowLines`) say two
  things apart, this message and the later mail the rule matches, in a
  line under the scope on both screens; Now's row says this message's
  part alone, so the foot stays short. A
  list nothing signed says first that nothing on it can reach Now,
  whoever sent it; a GitHub bot's message stays at Today, as do the
  bot's later notices, while the list's (or the address's) verified
  mail from people goes to Now; otherwise this message is Now or held at
  Today (not verified), and later mail Now when signed by the sender's
  domain. The status line for the thread is `This thread goes to the
  Later list`; for a rule `Mail from this sender goes to the Later list`
  (or `Mail on this list`; the words changed with the sweep's, see "As
  built: 5"), naming
  no sender, since the line is plain text and the chooser drew the
  binding; at Now it adds the same two parts, this message's from the
  server's `capped`.
- **Layout.** The title, subject, binding, its note and the recent mail
  are a region of their own that scrolls (`.about`, in the tab order, at
  least 4.5em); the levels, the scope, Now's line, the notes and Close
  are the dialog's foot, always in view, so a level never acts with its
  scope out of sight. Below a window of about 360px the foot alone
  fills the dialog and Close is what scrolls.
- **The phone** has the desk's dialog with the levels four across, each
  its list's icon (`touch.icon`, `levelIcon`, `aria-hidden`) over its
  name, the scope two buttons side by side, and Now's line under them,
  as on the desk; the binding's longer note is the desk's alone (CSS
  under `body[data-phone]`). The mockup's Unsubscribe row is
  not built: unsubscribing on the phone is outside this pass.
- **P2 from piece 3.** A choice acts on a click while armed when the
  pointer went down armed or the click has `detail` 0 (a screen reader's,
  `button.click()`), as touch.js `armed` does; the opening tap's click
  comes before the dialog exists. On the phone every button has
  `tabIndex` 0 (the desk keeps -1: keys are its way), and a redraw keeps
  focus on the button it was on (`data-k`).
- **Tests.** `web/attn.test.js` (the scopes and their defaults, loading,
  failure and no sender, the 500 cap, Now's words, the binding, recent
  bounds, the status lines); `TestRecent` (the window, the exact From,
  itself, tags, the cut); `TestGitHubBots` (the booleans);
  `TestAttnPreviewRecent` (order and bound through the handler, markup
  as a JSON string, a list, GitHub's bot and its capped rule, no sender,
  a failed lookup leaving the token usable). The corpus, both engines:
  `page-attn-recent-markup` (markup in subjects stays text in the
  untrusted wrapper and runs nothing, the binding above the levels, a
  verified sender's `3` posts the token and the level alone, the status
  says a rule), `page-attn-slow-preview` (a gated preview: `3` writes
  nothing, `s` then `3` sets the thread, the landing preview keeps it),
  `page-attn-failed-preview`, `page-attn-long-binding` and
  `page-phone-chooser-short` (a short window, the longest binding, five
  long subjects: the levels and the scope inside the dialog's visible
  box once armed; the domain with an override once, whole, escaped),
  `page-attn-arming`, `page-attn-arming-thread`, `page-attn-reopen` and
  `page-phone-chooser-arming` (the frames held by the harness:
  `heldFrames`), and `page-phone-chooser` (the set's icons, the tab
  order, the order drawn, detail-0 clicks, Now's line). The older
  chooser cases' preview is GitHub's mail, as the server would say, so
  they stay thread corrections. The new cases hold previews, which
  spends Chromium's virtual clock and WebKit's real one: run.sh's
  budget is 4,800 virtual seconds and WebKit's deadline 420 (the
  baseline was already at 234 of 240).

### Review fixes

- **Q1** A thread over the id cap no longer forces always: an unverified
  or GitHub binding leaves no scope until the user picks always, and the
  note says why the thread can't be set (node tests for an unsigned
  address, an unsigned list and a verified GitHub list at 500 and 501).
- **Q2** Now's words under always say this message and later mail
  apart, the unsigned list first, a verified GitHub bot's notices at
  Today and the list's verified people at Now, on both screens and in
  the status line.
- **Q3** Every sender value is its own untrusted field, dates included;
  the domain is named once a line and bounded by itself, so the mark is
  never cut (a node test and `page-attn-long-binding`: 253 characters
  and a right-to-left override). The status line names no sender.
- **Q4** The variable part scrolls in its own region above a fixed foot
  (`page-attn-long-binding`, `page-phone-chooser-short`).
- **Q5** `"recent": null` when no lookup ran, `[]` only for a search that
  found none (`TestRecent`, `TestAttnPreviewRecent`).
- **Q6** The arming transitions under frames the harness steps: a level
  before the preview, between the redraw and arming, a pointer across
  the arming, a thread correction before the answer, and two opens
  answered in reverse.
- **Q7** The bot cap is tested on a verified GitHub bot, with a verified
  person on the same list as the control.

## As built: 5, the why-line and Archive all

`Verdict.same` (attention.go), `attnBy` and `whyOf` (correct.go,
read.go), list.html, app.css, triage.js (`sweeps`, `sweepPlan`,
`writeOutcome`, `sweepLine`, `sweepUndoLine`, `sweepDrop`, the group
entry on the undo stack) and app.js (`archiveAll`, `rememberSweep`,
`undoSweep`, `sweepHolds`, `sweepSaid`, `unTake`, `inPlace`). No route,
policy class or CSP changed. Where the design left a choice open, this is what was
taken and why.

- **The placing verdict** is the one `attnBy` already picks for the
  chooser (you, then your rule, then the model, then pneu's rule, among
  the inbox messages at the thread's level), so the why-line and
  `data-attn-by` never disagree. `attnBy` now returns its kind as well.
  The kind words are the engine's names; the mockup's "newsletter",
  "the model" and the address under "your rule" were not used, the last
  because it is sender text. A verdict with no kind (a correction by
  you) shows who decided alone.
- **`Verdict.same`** now compares `Ruled`, so a verdict that moves from
  pneu's rule to yours at the same level notifies and moves the view
  (`TestRuleSameVerdictChanges`, kept mail at Today, where only `Ruled`
  changes; it failed before).
- **Where it sits.** On the desk the why-line is a column of its own
  before the date (`.row:has(> .why)`), muted, `24ch` at most; on the
  phone a third line under the subject; the phone's Later and Noise dropped it
  on 2026-12-26, since it did nothing there and changed nothing he does with
  the row, and the desk's keep it. Inbox's Now rows on the phone dropped
  theirs on 2026-12-31, for the same reason. The mockup's counts line ("2
  threads · 1 unread") was not built; the pager already counts.
- **The control.** On the phone a bar above the rows with one button,
  its icon cloned from `phone-icons` like every phone icon, drawn only
  when Later or Noise has rows (`listPage.Sweep`) and disabled while a
  sweep runs or once the rows are gone. On the desk there is no button
  and no footer hint: `A` and its `?` line, as with every other key past
  the footer's few.
- **Accounts fail alone.** Each account's archive is its own write, so a
  failure doesn't stop the next account. A part is an ordinary archive
  on `locked` too: the one retry the server asks for, after a 503 that
  wrote nothing, and never another send after a failed or uncertain
  write. The toast says what is known of each account and no more
  (`writeOutcome`, `sweepLine`): archived (with its undo), nothing to
  archive (the server answered with no undo id), not archived and why
  (the server, the page or a client daemon that never sent it refused,
  so nothing was written), or "may have been archived" (no answer, or the
  server's uncertain). However it ends, the list is fetched again in
  place.
- **While it runs** every write a row could take (archive, trash, spam,
  star, unread, the chooser, the row sheet, undo) answers `Archiving
  all…`, not just those on swept rows: the swept rows are the whole page.
  Opening a row is allowed. Refetches wait for the sweep. `A` needs a
  fresh keydown: a key held down never starts another sweep.
- **The undo group** is one stack entry, under its first part's id,
  carrying each account's undo id; it weighs as many entries as it has
  parts, so the page never keeps more ids than the server's ring of 20.
  A plan with more accounts than that is refused before anything is sent.
  When later actions push a group's oldest parts out of the ring's reach,
  the group keeps the parts still in reach and names the accounts it lost
  (`lost`), which its undo then says no undo can reach; it goes with its
  last part. Each part is stored the moment its archive is in
  (`rememberSweep`), so a page left mid-sweep keeps every acknowledged
  part. Undo walks the parts newest first and takes each off the stored
  entry as its outcome is known (`sweepDrop`): restored, refused, spent
  or unknown, each named, none sent again by itself; a part the server
  can't do yet (`later`) stays on the entry for `z`. A page left mid-undo
  keeps exactly the parts not yet tried, and nothing interrupted resumes
  by itself. A group is never marked "changed elsewhere": it names no
  thread, and the server's undo restores only what is still as the
  archive left it.
- **The desk's line** for a sweep and its undo lifts off the key bar and
  wraps, four lines at most, the Undo first (`#status.wrap`), since it
  can name several accounts and their reasons; the phone's toast already
  wraps, its Undo at its end.
- **Tests.** `TestLaterNoiseWhy` (the four deciders' words, the accent,
  Kitchen's Later message not placing its Now thread, no why-line or
  button on Inbox, All or a search, none on an empty Noise);
  `TestRuleSameVerdictChanges`; node tests for the plan (order, dedupe,
  both caps and their edge, the ring's, a row with no ids), the outcome
  of a failed write, the toast lines, and the weighted, trimmed,
  validated stack and its part-by-part drop; the corpus cases
  `page-triage-sweep-held`, `-sweep-refused`, `-sweep-5001` and
  `-fail-paged`, `page-attn-later-why` and `page-phone-sweep`
  (testdata/hostile/README.md). `TestPhonePreview` now serves
  `whyFixture`, so phoneshot draws the why-lines.

### Review fixes

- **S1** A failed archive, trash or spam, and a failed correction, put
  their row back only into the list and render it left (`unTake`, the
  check `tri.putBack` makes for an undo); a list paged or fetched since
  is fetched again instead, so a sweep can't take a row another page
  drew (`page-triage-fail-paged`).
- **S2** `A` ignores a repeat; a failed sweep is never started again by
  a key held down (`page-triage-sweep-refused`).
- **S3** A plan with more accounts than the ring holds is refused before
  anything is sent; a group pushed past the ring keeps the parts still in
  reach and names the rest in its undo (node tests).
- **S4** Each part is stored as its archive is answered, and an undo
  takes each part off the stored entry as its outcome is known; neither
  is ever resumed by itself (`page-triage-sweep-held`, `-sweep-refused`
  read the stored stack while the second account's write is held).
- **S5** A correction, its undo or a rule made on Later or Noise fetches
  the list in place, so the why-line is the server's
  (`page-attn-later-why`).
- **S6** Not taken in code: a part retried once on `503 locked` is the
  ordinary archive's behaviour, which the design keeps; SPEC.md and this
  section now say so.
- **S7** Four outcomes for a sweep's account (done, unchanged, failed,
  unknown) and four for its undo's (done, failed, spent, unknown), the
  words claiming no more than that (node tests).
- **S8** The desk's line for a sweep wraps, four lines at most, its Undo
  first; looked at at 760px with two accounts and a refusal.
- **S9** A sweep or its undo sets `inPlace`: a reload a view event arms
  meanwhile is taken by the in-place fetch, on any layout, until a list at
  least as new as that reload wanted has landed. Piece 2's sectioned
  refresh is unchanged.
- **S10** Not taken: a group names no thread to mark, and the server's
  conditional undo still restores only what the archive left.
- **S11** The corpus cases above, in both engines; no check in them is
  one an engine can't run, so the pinned skip inventories are
  unchanged.

### Trash all and Clear

Archive all became Noise's Trash all and Later's Clear (section 5), with
three changes under it in attention (docs/attention.md "Deciding"):
`Auto-Submitted` mail is a notification at Later, a rule keeps the kind
of the verdict it replaced, and `usualOf` counts mail at never as
machine mail whatever its kind. Without those an app's notices under
the user's own rule at never, with no kind, would have been Archive. The
level `never` reads as Noise wherever the user sees it (the chooser,
the thread's mark, the status line: `Mail from this sender goes to the
Noise list`, `This thread goes to the Later list`). Where the brief
left a choice:

- **The row's usual** is `data-usual` on every Later and Noise row,
  desk and phone alike (`row.Usual`, `usualOf` on the row's matched
  inbox ids, the ones `attnBy` reads), never on another list. The page
  decides each row's action (`tri.sweepAction`): Noise's is Trash
  whatever the word; Later's is the word, Archive for a starred row or
  any word but `trash`.
- **Order.** One write per account and action, in the order the rows
  first name them (`tri.sweepPlan`), so a page's writes follow its rows.
  The cap is each write's; over it, the line names the action when the
  sweep has both. The ring's limit counts writes, not accounts.
- **Words.** The button's label is the server's for the view (`Trash
  all` on Noise, `Clear` on Later) and app.js draws it again from the
  rows at once and on every change (`tri.sweepButton`): one way, `Trash
  all` or `Archive all`; both, `Clear` with the split on a second line
  inside the button, so VoiceOver reads both (since 2026-12-31 beside the
  button, at the strip's right end, and its description:
  docs/phone-native.md "Ruled"), and the icon of the larger
  part. The busy word follows the plan (`Trashing all…`, `Archiving
  all…`, `Clearing…`); the result names each action's count
  (`Trashed 18 threads · archived 5 threads`), and the undo `Undid
  trash all`, `Undid archive all` or `Undid trash and archive`.
- **The undo group.** Each part carries its `action`; a part stored
  before has none and reads as an archive, so a stack left in a tab
  across the update still parses. The entry's own `action` is `trash`
  when every part is, else `archive` (nothing reads it for a group but
  the shell's toast label).
- **Tests.** `TestDecide`, `TestRules` (Auto-Submitted, under a rule),
  `TestRuleKeepsKind` (carried through a re-decision, gone with the
  undo), `TestThreadUsual` (never), `TestLaterNoiseWhy` (each row's
  usual, the button's words); node tests for `sweepAction`, the split
  plan, its caps, the button, the lines and a part's action on the
  stack; corpus cases `page-phone-sweep-clear` and
  `page-phone-sweep-noise`.

## 6. Later and Noise leave the page

Decided 2026-12-20, after a week on sections and the fold. Piece 2's
fold is taken out again, on both screens, and what it carried moves to
the controls around the list. Not built yet; this section is the design.

Mock-ups, drawn over the real pages on the fixture mail:
`docs/mockups/inbox/piles-desk.webp`, `piles-phone.webp` and
`piles-control.webp` (the phone's control on Inbox, on Later, and the
three-icon version that was turned down). Intent, not pixels; the text
wins. The pitch with the four directions considered and the research
behind them is the owner's review page, not kept here.

### What the week showed

- On the desk the fold's rows take the list's rules, height and columns,
  so they read as two more rows and `j` stops short of them. Their total
  sits beside their key digit (`34 7`), in the place where a thread row's
  small number is a message count.
- On the phone the hierarchy is upside down: Now is cards, Today a plain
  list, and the least important mail a solid grouped card. On a
  kept-empty inbox it is the only thing on the screen, where the mark was
  ruled to stand alone (docs/phone-native.md).
- Later was on the desk twice with two numbers: unread in the tube, all
  threads in the fold.

Turned down: the fold made a real cursor row, and tabs over the list
(the owner: the same idea at either end of the list); a Later delivered
once a day (not something he reaches for); a mark for mail new since the
last look (Later is still mail to look at, so its total is the number).

### Ruled

- **The fold goes**, from the desk, the phone's online Inbox and the
  shell. Inbox is its rows.
- **Later's number is every thread it holds**, read or not, the number
  the fold showed, and the only number Later has: in the tube, in the
  phone's control and in the phone's sheet. **Noise has no number
  anywhere.**
- **The tube is renumbered**: `1` Inbox, `2` Later, `3` Noise, `4`
  Starred, `5` Sent, `6` All, the drop, `7` Spam, `8` Trash, top to
  bottom in that order.
- **On the phone, Later is one tap from Inbox** and shows its count in
  the accent while it holds anything. No icon for Noise: it is the pile
  that never wants looking at, and on a 375 pt screen a third icon takes
  Search off the row.

### The desk

- **Keys.** `navViews` is the one table (server.go); its mirrors
  (`VIEWS` in app.js, `STATIONS` and `PATHS` in tube.js) follow it, held
  by `TestTubeMirrors`, and the help overlay's rows are held to it by a
  test of their own, which they weren't. The keys are fixed: with
  attention off the tube reads 1, 4, 5, 6, 7, 8 and `2` and `3` do
  nothing, as `7` and `8` did nothing before. Keys that moved with the
  mail would be worse than a gap.
- **Nothing finds Later by its digit.** Whether attention is on was read
  off the page as "is there a station 7" (the help overlay's rows and its
  `m` and `A` lines, `stationsMoved` on hello, `goView`'s `>= '7'`), and
  the count was set on station 7 (`tube.setCount('7', …)`, on hello and
  on `status`). 7 is now Spam, which is always there: left alone, hello
  would see stations on every page and reload it, and Later's count
  would land on Spam. Each asks for Later's station by its view. The
  hostile harness's hello case assumes station 7 as well.
- **The count** after Later's name is small and muted as now, gone at
  zero and in the folded tube, `N+` when an inbox was past the snapshot's
  bound (`0+` included). Its spoken label is `, threads N`, as the
  fold's was, not `unread`. Nothing else about the station changes, and
  Noise draws none.
- **Where the number comes from.** Two new fields at the top of the
  status document: `laterThreads`, a count, there (0 included) whenever
  some account is sorted and the tally was made, and `laterMore`, true
  when a sorted inbox was past the bound, only beside `laterThreads` and
  left out when false. With no account sorted, or a tally that couldn't
  be made, both are left out and the unread counts are published as
  ever: the tally never holds them back or fails them. The tally is a
  number kept beside each account's inbox snapshot, counted when the
  snapshot is read and good for as long as it is, so a status write
  costs a scan only when the Inbox page's next read would have cost the
  same one. `fold()` is not what counts it: that sorts threads and
  builds author names. `attention` keeps exactly its four unread counts:
  the bar plugin checks their sum, and a client's `cleanCounts` refuses a
  fifth key.
- **A status says all there is.** A document with no `laterThreads`
  means no count, and the page takes it off: one rule for the render
  (which reads the last published status, as `laterUnread` did, never a
  scan of its own), for hello and for `status`. SSE `status` keeps the
  tube current after a write, once the status's debounce has run.
- **The link.** `web.Protocol` stays 2: the fields only add, as
  `/img` and the outbox routes did. A client's `upStatusDoc` reads the
  pair as optional raw fields and `cleanStatus` passes them, held to
  shape together (a count within the bound, `laterMore` only `true` and
  only beside a count); a malformed pair is dropped by itself and never
  costs the hello its unread counts. A client older than this drops
  both, so its Later station shows no count until it is updated: the
  rendered number goes at its first hello. The client's own status.json
  (`StatusV2`, its bar's) doesn't carry them; the server's file does,
  being the same document as its stream's, and the bar ignores them.
- **Nothing reads `attention.later` for the tube** after this. It stays
  in the status document for the bar.
- **The chooser's digits** (`m`, then `1` to `4` for Now, Today, Later,
  Never) now disagree with the views' (`2` Later, `3` Noise). They are
  ordinals in a different list and stay; noted so nobody "fixes" one to
  match the other without asking.

### The phone

- **The snapshot keeps `fold`**, same keys, same version, same
  validation. The shell's validator takes exactly the keys it knows and
  refuses the whole document otherwise, in both directions (an old
  cached shell against a new server, a new shell against an old server),
  so the field stays whole on the wire and only its drawing goes. The
  shell reads Later's entry from it, found by its view (a fold of Noise
  alone is valid). A shell cached from before this still draws the card
  until its worker updates.
- **The control.** Where the views button floats, a capsule of two
  halves at one fixed width. The left half is a menu glyph and opens the
  views. The right half goes to Later: its clock and its count in the
  accent while Later holds anything (`more` counts as holding; since
  2026-12-29 the accent is for something unread, "As built: 6C"), the
  clock alone in `--l3` when it is empty, and still a way in. The count
  is the fold's, as a number: past 999 it says `999+`, and with `more`
  it says `N+`. The width is sized for `999+` and never changes, so
  nothing moves when mail arrives or the snapshot lands late. Each half
  is a target of its own at the row's height, with its own accessible
  name (`Views`; `Later, N threads`). With no sections (no account
  sorted), with no snapshot, and after Erase or a retire, there is no
  right half and the control is the views button alone.
- **The count is set where rows are adopted** (`swap`), with them, and
  cleared with them. Not in `render`: that also runs to try a snapshot
  that isn't adopted yet, and would show a newer count over rows a
  finger or a sheet still holds. `swap` no longer needs a fold element
  to exist.
- **It leaves by `move()`**: the right half calls the same
  `visit('/later', …)` a sheet's link does, through `go`, with the
  gesture and offline handling that path has (docs/agents/phone.md
  "Every way off the page"). Each surface that has glass has a
  view-transition name of its own, the same in shell.css and app.css.
- **Search gives up its word** where the capsule is too narrow to hold
  it whole (a 375 pt screen); the magnifier stays and the button keeps
  its accessible name. Never clipped. Its left edge follows the
  capsule's fixed width.
- **The count does not follow a mark made on the shell** until the next
  snapshot is adopted; the shell checks in after a run of view events,
  which is soon enough for a number that says roughly how much.
- **The shell's document stays mail-free** and the same bytes for every
  phone: shell.html carries the empty targets and no count, and the
  scripts fill them as text. docs/agents/phone.md's "no counts" in the
  shell's sheet becomes "none in the document; Later's, from the
  snapshot, as text at run time". `buildShell`'s page has `Phone` false,
  so the shell's markup can't sit under a shared `{{if .Phone}}`.
- **The online pages** (their chrome was still the top bar; since
  2026-12-22 every list has the shell's controls, docs/phone-local.md "As
  built: the online lists' top") get the same
  capsule in the same place on three views, chosen by the page's view
  and drawn on an empty list too. On Inbox: the menu glyph and Later
  with its count, so the online Inbox is one tap from Later as the
  shell's is. On Later and on Noise: the menu glyph and the Inbox tray,
  which goes home (`homeURL`: the shell once the tab has seen it). So
  the thumb's trip to Later and back is one spot. The menu half opens
  that page's sheet by the opener the bar's views button uses, with its
  focus behaviour. No other list gets the capsule. It sits clear of
  `#write`, the toast and the safe areas, and hides under a sheet as the
  shell's controls do.
- **The sheet** lists the views in the tube's order, so Later and Noise
  come directly under Inbox and those three are a group, with a break
  before Starred that the template writes (reordering `navViews` alone
  gives none). With attention off, or in the shell with no sections,
  Later and Noise aren't there and Inbox heads the one group it always
  did. Later's row ends in its count, in `--l2`, uncapped; Noise's row
  is bare. No sender names there: Later's own rows and their why-lines
  are one tap on.
- **Online counts follow the status**, the capsule's and the sheet's:
  rendered from the last published status and set again on hello and on
  `status` by the one function that sets the tube's, so a sweep or an
  undo that refreshes the list in place doesn't leave them stale.
- Phone markup and CSS stay under `{{if .Phone}}` and
  `body[data-phone]`.

### Tests the pieces owe

A: all eight keys go where the tube says, attention on and off, from a
list, a thread and compose; `2` and `3` do nothing with attention off;
hello with attention on and off reloads nothing it shouldn't, through
the client daemon too; the count lands on Later, clears at zero and on
a status without the field, keeps its `+`, and loses it; the file, SSE
and hello carry the same pair; `cleanStatus` on a good pair, a malformed
one, an out-of-range one and none, the unread counts surviving each; the
bar plugin's tests with the two fields present; the scan-count tests
(`attention_test.go`) with the tally in; the snapshot still carries
`fold` whole with nothing rendering it; the goldens
(`-update-lists`, `-update-compose`) and harness pages
(`-update-harness`) regenerated and read, and the hostile corpus run in
both engines because they moved.

B: the control with a count, empty, `more`, past 999, with no sections,
before any snapshot, after Erase, a retire and a failed refresh, on
rows held in memory only, and under a held finger while a newer
snapshot waits; the right half leaving by `move()` and nothing else;
the glass and transition-name pins for each surface; the shell's exact
markup, button and link counts and its text-only writes; an old
snapshot shape still refused; no author drawn from `fold` (the hostile
case that asserted the names were text now asserts they aren't drawn);
375 pt, a larger Text Size and both inset directions for the row; the
online capsule on Inbox, Later and Noise, empty lists included, and on
no other view.

### What goes

`<nav class="fold">` and its rules in app.css, desk and phone; `#fold`
in shell.html, `foldItem` and the fold's drawing in the shell's scripts
and its rules in shell.css; the fold's `<kbd>`. `fold()` and `foldRow`
stay as the snapshot's and the status's tally. `listPage.Fold` goes if
nothing else renders from it. Piece 2's "After a change on the page"
still holds for headers and rows.

### Order

Two pieces. **A**, the server and the desk: the keys, the fold out of
list.html, the status fields, the tube's count, `cleanStatus`, the
goldens and harness pages, SPEC.md, docs/attention.md and
docs/agents/shell.md. **B**, the phone, on A: the shell's control and
sheet, the capsule on the online Inbox, Later and Noise,
docs/agents/phone.md and docs/phone-local.md. A changes `navViews`, so the order of
`phone-stations` and the shell's bytes move with it; A keeps the phone's
tests passing and B does the rest. Each piece: a fresh implementer, the
checks its change can affect, one review after.

### The design review

Codex, 2026-12-20, one pass, fifteen findings, all taken. The ones that
changed the text: the count was set on station 7 by digit, in two
places the first draft missed; the tally is a number kept beside the
inbox snapshot, not a call to `fold()`; a status with no `laterThreads`
means no count, where the draft kept the old one and could have shown a
stale number; `web.Protocol` stays 2 and the draft hadn't said so;
`swap` dereferenced the fold element, and a count set in `render` would
have run ahead of held rows; the online Inbox had lost its one tap to
Later; the sheet's grouping needed a break the template writes. Found
sound: the snapshot's version and keys in both directions, the bar
plugin with two more fields, no saved state keyed by a digit.

### Not here

Noise archiving itself after a while; the chooser's keys; the other
online lists' chrome; the mailbox switcher.

## As built: 6A, the server and the desk

`navViews` and its mirrors (server.go, app.js `VIEWS` and `HELP`,
tube.js `STATIONS` and `PATHS`), base.html's `station-count`,
statusfile.go (`laterTally`), attention.go (`inboxSnap.later`),
client/events.go (`cleanLater`), list.html and app.css (the fold out).
No route, policy class or CSP changed; `web.Protocol` is still 2. Where
the design left a choice open, or didn't meet the code, this is what was
taken and why.

- **Asking by view.** app.js keeps a second table, `ATTN_VIEWS` (`/later`
  and `/noise`), and finds a key by its view with `keyOf`; `goView`, the
  help overlay's rows, its `m` and `A` lines, `stationsMoved` on hello
  and both `setCount` calls ask through them. `TestTubeMirrors` now also
  holds `ATTN_VIEWS` to `navViews`' `Attn` and every key to the global
  map and `ANYWHERE` (a list, a thread and compose alike), and
  `TestHelpViews` holds the help overlay's Views rows to the table, in
  order, each starting with its station's name. That is why row `6`
  reads "All (all mail but spam and trash)" where it said "Archive": the
  overlay named the station something the tube doesn't.
- **The tally is a stable snapshot's, read beside the rest.** Each
  sorted account's inbox snapshot is read through the same `scan` the
  lists use (`tallyLater`), started with the status write and run beside
  it, on the unread tally's deadline (`statusReadTimeout`). Once the
  write has everything else it waits for them at most `laterGrace`, a
  second, never a deadline per account: three stalled inboxes cost the
  unread counts a second, not thirty. A snapshot that misses the grace
  leaves `laterThreads` out of that document, and when it lands asks for
  another write (`statusSoon`), which has it; one that misses its own
  deadline waits for the next write as before. The count is taken only
  when the flight held still, as the unread tally's is: an unsettled
  scan leaves `laterThreads` out rather than publish a moment that
  wasn't one. The lists still take an unsettled snapshot, as before.
- **A joined scan is of its own moment.** A request that joined a
  flight already in the air took its result whatever moment the flight
  had held still at, so a correction written as a flight checked could
  publish the count from before it. `scan` now takes a joined flight's
  result only when it is of the request's own revision and generation
  (`flight.rev`, `flight.gen`), and asks again otherwise, at most
  `snapTries` times, then has it unstable. The lists and the unread
  tally get the same rule; when the asker started the flight and the
  mail moved during it, the second ask is the cache's.
- **What a write costs.** The unread tally and the inbox snapshot are
  separate scans, each cached by revision and generation. A status write
  after a change reads the unread tally, as it always did, and the inbox
  snapshot unless the lists have already read the same one (the Inbox
  page after a verdict change, say: then the write reads the unread
  tally alone). The scan-count tests count the two kinds apart, since
  they now run at once.
- **Cut is not dated.** `inboxSnap.over` says the inbox was past the
  bound; `cut`, the oldest kept thread's date, may be 0 for an undated
  one, and `cut > 0` lost the `+`. Later's count and the snapshot's fold
  read `over`. The desk's "Mail before … isn't sorted" line and the
  snapshot's `unsorted` are still a date, unchanged here.
- **The number.** Plain digits until 2026-12-29, `1,234` since, as every
  count is (SPEC.md, "Words and numbers"); `laterThreads` and the client's bound for it
  are `MaxAttention`, the attention counts' and tube.js's `MAX_COUNT`.
  `laterMore: false` is malformed: the server leaves the field out when
  false, so the client drops the pair on it, as on anything else.
  `tube.laterCount` returns `{n, more}`, or null with no doc (a client
  before its first status), which leaves the count as it is.
- **The phone's online sheet** draws its Later row with the same
  `station-count` template the tube does, so it reads `, threads N` and
  `N+` until piece B gives it its own look. The online Inbox has no fold
  and nothing in its place yet. The shell is untouched: `#fold`, its
  drawing and its CSS stay for B, and only the order of its views sheet
  moved with `navViews`.
- **What goes.** `listPage.Fold` (nothing else rendered from it) and
  `foldRow.Key` (only the fold's `<kbd>` read it). The fold tests now
  read `listData`'s fold, which is the snapshot's, and assert no page
  draws one; `comparePage` holds the snapshot's fold whole (both entries,
  in order, name, authors, count, more) to what the desk's Later and
  Noise pages show, and Later's to the status's `laterThreads`.
- **The client's pair is by exact key.** encoding/json matches keys
  without case and keeps the last of two, so `"LATERTHREADS":34` came
  through as a count the page itself would never have read. `upStatusDoc`
  takes the pair by token (`laterPair`): exactly `laterThreads` and
  `laterMore`, each at most once, and no key matching either but for
  case; otherwise no pair, and the rest of the doc as before.
- **Keys in a browser.** `TestTubeKeysBrowser` presses `1` to `8` in
  headless Chromium on a real server's pages, through the compose
  test's driver: from a list, a thread and compose each goes where the
  tube says, and with attention off `2` and `3` stay put while the rest
  go. It skips without Chromium. The hostile harness can't follow a
  navigation out of its srcdoc frames; its `page-later-count` case
  drives the rest on the shipping scripts in both engines: hello and
  `status` setting, keeping, adding and losing the `+`, clearing at zero
  and on a status without the field, a hostile value drawn as nothing, a
  hello without a status leaving it, no other station counted, the help
  overlay with attention on and off, and `2` and `3` doing nothing on a
  page without their stations. The `hello-stations` case looks for
  Later by its href.

## As built: 6B, the phone

base.html's `phone-piles` (the capsule) and `phone-stations` (the
sheet's group and Later's count target), shell.html, shell.css,
shell.js, shell-list.js (`later`, `laterItems`; `foldItem` gone),
touch.js (`laterWords`), app.js (`setLater`, `openViews`) and app.css.
No route, policy class, CSP or snapshot key changed; the validator is
as it was, `fold` and all. Where the design left a choice open, or
didn't meet the code, this is what was taken and why.

- **One template, two documents.** The capsule is one template for the
  shell and the online pages, chosen by the page's view: Inbox's has
  Later's half while attention is on, every other view's the Inbox tray
  (`homeURL()`, set by app.js). Since 2026-12-22 every online list has it,
  not Inbox, Later and Noise alone. The shell renders it with its Page's view as Inbox and no
  count, so its bytes stay the same for every phone.
- **The count's words.** `laterWords` (touch.js, shared by both) makes
  the capsule's text (`999+`, `N+`, empty), the sheet's (uncapped, `N+`)
  and the accessible name. The name is a visually hidden span beside an
  `aria-hidden` number, not an `aria-label`: the shell writes only text,
  and a new `setAttribute` would be a new pin. Thousands separators, as
  the tube has them: the shell reads the fold's `1,234` as a number.
- **`0+` without Later's entry.** Every fold entry's `more` is the
  inbox's (`inboxSnap.over`, any sorted account past the bound), so a
  snapshot with Noise's entry and no Later's, Noise's `more` true, says
  `0+` in the accent, as the online pages do for the same inbox. With
  neither entry the snapshot can't say whether the inbox was past the
  bound, and the capsule shows the empty clock where the online pages
  may say `0+`: the snapshot's keys stay as they are, so that case is
  left.
- **Where it is set.** In the shell, `swap` sets the capsule's and the
  sheet's count from the adopted document and clears them with the rows
  (Erase, a retire, no snapshot); `render` never touches them. Online,
  the page renders them from the last published status and `setLater`,
  the function that sets the tube's, sets them again on hello and
  `status`.
- **No sections, no right half.** shell.css keys on `main[data-sections]`,
  which `swap` already sets: without it the capsule is the round views
  button and search's left edge follows it in.
- **The controls wait for the list.** Under `data-loading` the shell's
  controls are hidden, so a launch doesn't show the round views button
  and then grow it into the capsule as the store is read.
- **The width** is `--control + 50px + 2.5 × --t-body`, fixed for a
  Text Size and never for a count. Search keeps its word only where its
  own box is 7em wide (a container query): on a portrait iPhone that is
  never, 390 pt included, so search there is the magnifier alone, named
  Search. Landscape keeps the word.
- **A short row gives up the number.** At 320 pt (a 375 pt iPhone with
  Display Zoom) the whole capsule left search 21.5 pt at the default
  Text Size and 6.5 at the largest, under its own padding, and search
  slid under Sync. Where
  the row can't hold the whole capsule beside a search of at least
  `--control`, Later's half is its clock alone (in the accent while
  Later holds anything, its count still in its name and the sheet) and
  the capsule is its two targets, 96 pt. The question is a container
  query, not a viewport width: `#controls` is a box along the screen's
  foot whose content box is padded to the room search would have beside
  the whole capsule, at the real Text Size and between the real insets,
  and the capsule's width is set under `@container controls (width <
  48px)`. A query can't read a property, so 48px is `--control` written
  out, and `TestShellControls` holds the two together. The box is fixed
  to the screen's foot edge to edge, so the controls sit where they did
  whether or not an engine makes it their containing block. On a real
  phone that means 320 pt always gives up the number, 375 pt never, and
  in between the Text Size decides. The online pages' controls
  are the same three in the same CSS since 2026-12-22, so the same
  question decides for them.
- **Colours.** The accent is on Later's clock and number only, `--l3`
  for the empty clock; the menu glyph and the online Inbox tray are
  `--fg`. Each half is a target of the row's height; the capsule has the
  `views` transition name, the halves none.
- **The names don't make a morph.** The shell's capsule and the online
  pages' are both `views`, unique in each page, so each keeps its own
  glass. A tap from the shell to Later is a fresh navigation with no
  handoff, which touch.js types as nothing, so it cuts, as
  docs/phone-native.md has every such navigation do.
- **The online menu half** is the views opener (`openViews`:
  `showModal` and the current view's focus), shared, not copied.
- **Tests.** web/shell.test.js covers the count's cases (`0+` from
  Noise's `more` included), its life with Erase, a retire, a failed
  refresh, memory-only rows and a held finger, a mark made on the shell
  (the count held while the mark lies over the rows and the snapshot is
  held back, then the new snapshot's count once adopted), and
  `#to-later` leaving through `move()`; `TestPhonePiles` the template
  and the pages that draw it (Inbox, Later and Noise, empty ones
  included, attention on; nothing elsewhere or on the desk);
  `TestShellWorkerBrowser` a check of the row at 320 and 375 pt, at the
  default and the largest Text Size the tokens take, at one width (355
  pt) where the Text Size alone decides, and in landscape with the inset
  on either side: every control at least `--control` square, none over another,
  on the screen and unclipped, the number drawn or given up as the row
  allows, Later in the accent and named with its count either way, and
  `#to-later` reaching `/later`. The drivers gained a `screen` op;
  WebKitGTK can't set safe-area insets, so those cases are skipped
  there, never passed. At the smallest Text Size (14px) the rig's
  WebKitGTK font sets `999+` 39 px wide, 2.8em of the 2.5 the capsule
  gives it, 2 px into its half's padding and not past its edge; the
  check holds the padding, so it runs at the default size there, and
  how wide SF sets `999+` on a phone at 14px is not measured here.
  `TestShellTransitions` holds each stylesheet's
  view-transition names to the exact set, each once, the capsule
  `views` in both; `TestShellControls` holds each glass surface's ground
  to one rule, in shell.css and app.css alike, `background: none` let
  only into the halves' own rule. The hostile `shell-list` case now draws
  Later's count from the hostile snapshot, asserts no fold author is in
  the document, and that seven malformed folds are still refused whole;
  the seventh is an unsorted Inbox with its rows made unsorted too, and
  the same rows with no fold must validate, so it is refused for its fold
  alone. `page-phone-later-count`, the phone's twin of
  `page-later-count`, runs app.js on the phone's Inbox (the harness
  page is now rendered with attention on and a count of 7) and sends
  hello and `status` with zero, counts, `+`, past 999, no field and a
  hostile value: the capsule's number, its name and the sheet's row
  follow, and the sheet's row reads as the tube's.
- **The preview has a status.** `TestPhonePreview` writes one status at
  its start, as the server does, so phoneshot's pages carry the
  fixture's Later count.
- **The desk's goldens** change only in app.css's and app.js's `?v=`
  hashes, since the phone's rules live in those files.

## As built: 6C, the accent is unread

Asked for by the owner, 2026-12-29: the capsule's number and its accent
both said "Later holds something", and neither said whether any of it was
unread. The number stays every thread Later holds; the colour is what
changed, on the phone: the capsule, and the views sheet's Later row, where
a grey count would now say "all read" beside a capsule in the accent.

- **Three states.** Something unread: the clock and count in the accent.
  Only read mail: both in `--l2`. Nothing: the clock in `--l3`, no count.
  `0+` counts nothing, so it is in `--l2`. The number as unread was turned
  down: reading a thread doesn't take it off the pile, and a pile all
  read would show no number.
- **Not "new since the last look"**, turned down in 6: unread ends when
  the mail is read or filed, not when the list is glanced at.
- **What unread is.** A thread at `later` with notmuch's `unread` on it,
  exactly what draws its row bold in Later, read from the inbox snapshot
  the count is. Not `attention.later`, which counts a thread that sits in
  Inbox when only its unread reply is `later`.
- **The way.** Status: `laterUnread`, only `true` and only beside
  `laterThreads`; a client drops it, since only the phone's pages draw it
  and a client serves none. Snapshot: `unread` on each fold entry,
  Later's alone read. The snapshot is still version 1 with exact keys, so
  a shell and a server of different builds refuse each other's rows until
  the shell's worker brings the new one, as with `usual`
  (docs/phone-native.md, "The swipe, by the mail").
- **The mark** is `data-unread` on `#to-later` and `#later-ct`, from the template, app.js
  `setLater` and shell.js `swap`, by `laterWords`; the name ends in
  `, some unread` (`, unread` for one thread), so it isn't colour alone.
  The desk's tube doesn't change: in that column the accent is the
  station you are on (a list row's count pill is where the desk puts it
  on unread), so a count in the accent would say two things there. Noise has no number and no mark.
