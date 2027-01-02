# pneu UI spec

Decisions from the 2026-09-24 design pass. Colors come from the desktop theme
(`/theme.css`, from the Omarchy theme's colors.toml); this file decides everything else.
Items marked *default* were taken as best practice without discussion — change
them here if they're wrong.

## System

- **Type.** The desktop's mono font everywhere, including mail chrome. Two
  sizes: body (list rows, message text) and small (dates, counts, meta). No
  bold except unread rows; emphasis is color, not weight. HTML bodies are
  the exception: their sans text renders in Inter, which goes in ahead of
  Arial/Helvetica/`sans-serif` (Liberation Sans here, soft at a fractional
  device scale). Serif and mono stacks are left as sent.
- **Layout.** No header: the window is the **tube**, a left column of
  views, beside the panes, with the `#accounts` strip a full-width banner
  above both while it has something to say, and the key bar across the
  bottom (2026-10-04 left-nav pass, which replaced the 2026-10-03 top rail).
  The tube is `18ch` wide in the `--bar` surface with a 1px `--border` on
  its right; narrow, the page scrolls and the strip and the tube stay put.
  - *The tube, top to bottom.* pneu's mark (18px; the sync status, below),
    then the stations down a 1px vertical line: the search station `/`,
    then `1` Inbox, then, only while some account has attention on
    (docs/attention.md), `2` Later and `3` Noise, then `4` Starred, `5`
    Sent, `6` All (Gmail's All Mail: everything but spam and trash;
    `/all`), then a dashed stretch of the line (the drop, 22px of extra
    room), then `7` Spam and `8` Trash in a slightly dimmer label colour.
    The keys are fixed (docs/inbox.md, 6): with attention off the tube
    reads 1, 4, 5, 6, 7, 8. Each station has a 5px dot on the line;
    its key number is a superscript fused to the name (btop-style), muted,
    the accent on the active station, and all of them accent while the
    tube is hovered. Every station's name is also its `title`. No counts,
    but Later's: every thread it holds, read or not (the status's
    `laterThreads`), small and muted after the name, `N+` when an inbox
    was past the snapshot's bound (`laterMore`; `0+` included), gone at
    zero, in the folded tube and when the status has no `laterThreads`,
    spoken as `, threads N`, kept current by SSE `status`. Noise has no
    number anywhere.
    Pushed to the bottom, under a rule, the foot: the sync status's words
    (below). A window too short for the stations (or a high zoom) scrolls
    them, scrollbar hidden, the mark and the foot staying put; the lit
    station, and one taking focus, are kept in view.
  - *The capsule.* A 4×16px accent pill with a soft accent glow sits on
    the active station's dot. Switching views is a page load, so it moves
    by a cross-document view transition: it is rendered only inside the
    active station and named (`view-transition-name: tube-cap`); the page
    itself cuts (no root animation) and only the capsule moves, on a soft
    spring, stretching vertically mid-flight (longer trips take longer,
    `300 + 0.9·dy` ms up to 600, and stretch more, `1 + dy/70` up to 2.8);
    the new view's label lights at about three quarters of the trip. Only
    a station-to-station navigation animates (tube.js skips the transition
    on the old page, before anything is captured, for anything else: a
    thread, compose, paging, the same view again; and the new page skips
    it when its station isn't on the tube, as `/later` with attention
    off), and nothing animates under reduced motion. Keys and clicks don't wait for it: only the
    capsule is captured, so the new page is live under it from its first
    frame.
  - *A thread keeps its station.* A thread page (narrow, or split before
    its list arrives) lights the station it was opened from, with the
    capsule: the list that opened it, else the tab's last list, else
    Inbox. Another view's key there is a station-to-station trip. Esc and
    Back work as ever.
  - *Search is a station.* No permanent box: the search station (`/`
    search) heads the tube. `/` or a click turns it into an inline field
    (dashed accent underline); Enter searches (`/search?q=`), Esc or
    leaving the field cancels. On a results page the station shows the
    query, ellipsized, with the capsule and a small `×` that leaves the
    search; Esc on the list (with no thread pane open) does the same.
    Leaving goes back to the view that search was started from, kept in
    its own history entry, so Back to an older search or a reload still
    returns there. `/` there edits the query.
  - *Folded.* When there isn't room the tube folds to `7ch`: only the
    mark, the `/` and each station's icon stay (a tray, a star, a paper
    plane, a stack, a clock, a muted bell, a stop sign, a bin), its digit a superscript before
    it as on the open tube, on the same line with the capsule and the drop; the names are the
    stations' titles; the foot hides, so
    the mark's colour carries the sync status alone; the search field
    floats beside the column (`--raised`, an accent border). The width
    animates (260ms), the capsule staying on its dot throughout. The split
    outranks the tube's labels: the split needs `140ch` of panes, so the
    tube is open with the split from `158ch` of window, folded with the
    split from `147ch`, open again with one pane from `118ch` (a list of
    at least `100ch`), and folded below that. A portrait window (taller
    than wide) stacks the split instead (below), from the one-pane width
    (`118ch`) with the tube open; narrower, one pane, folded.
    It goes by the window's shape alone, never by whether a thread is
    open, and is decided before the first paint. The thresholds live together in triage.js (`layout`).
  - *The easter egg.* Clicking the mark while sync is healthy opens it
    like a valve: the mark turns a quarter on a small spring (160ms) as
    the capsule winds up (a 2px lift, a squash); the capsule falls down
    the tube, accelerating and stretching, to the floor (the foot's rule;
    folded, with no foot, the end of the stations), each label it passes
    nudging 1.5px aside as it crosses that station's dot; it lands
    squashed in a puff of four accent dots, bounces twice (28px, then
    9px, scaled down for a drop under 40px and gone when too small to
    see), rests, and is sucked back up to its station, stretched, docking
    with a squash; the valve turns shut and the mark blinks (its bowl
    squashes and reopens). About 1.9s for a full drop, less for a short
    one (tube.js `eggPlan`). One click in eight plays the older egg
    instead: up out through the top of the column like a cork, the mark
    wobbling as it goes and pulsing, then back onto the station with a
    bounce (1150ms). A stand-in flies either, clipped to the column,
    while the capsule waits unseen. Not under reduced motion; a click
    during it is ignored; keys and navigation never wait for it, and the
    capsule leaving its station abandons it. In a problem state the click
    opens the sync details.
  Two named panes, the list and the thread, and exactly one is active: it
  gets the keys, its cursor row or message carries the accent edge, and
  the footer lists its keys. At `140ch` of panes and above (beside the
  tube), with a thread open, they sit side by side: the list takes 40%
  of the panes (clamped to
  `64ch`-`100ch`), the thread the rest (at least `48ch`), its column
  (`110ch` at most) centered in the pane. A portrait window stacks them
  instead, since there the thread beside the list would be a strip at the
  right edge: the list is a strip across the top (its pager and seven
  rows, its columns as wide as a full list's, the cursor kept to its
  middle so the threads around the open one show), the thread below it
  with its column centered on the window. Stacked is the split in every
  other respect: keys, focus, history, opening and moving on. The thread has a
  one-line sticky title row, its subject; the list has none (the tube
  names the view; every list has its pager row). The pane without
  the keys dims its cursor's edge; nothing shifts when focus moves. With
  no thread open the list fills the window. Without a split the active
  pane is the whole screen (list or thread), a thread's column centered on
  the window (against the tube when there isn't room).
  Opening is explicit: `j/k` on the list only move the cursor. `Enter`,
  `o`, `l`, `Tab` or a click opens the cursor row (in the pane when split,
  as its own page when narrow), marks it read, and gives it the keys.
  `u`/`Esc`/`h` in the thread give the keys back to the list and leave the
  pane open; `Esc` on the list closes the pane (the list fills the window
  again). `Tab`/`Shift+Tab` switch panes, except inside a mail body, where
  Tab walks its links. `+` maximizes the active pane (the narrow layout)
  until `+` again or the window crosses the split width or turns between
  landscape and portrait. The one time a thread
  opens without being asked: archiving, trashing or spamming the open
  thread (`a`, `t`, `#`, `!`, from either pane) moves the cursor to the next row and opens it,
  keys staying put; an emptied list closes the pane.
  The URL is always the open thread's, or the list's when none is open, so
  a reload or narrow window shows the same thing; a thread URL loaded
  directly gets its list beside it with the cursor on its row. An open
  pushes a history entry, so Back returns to the list; the pane moving on by
  itself (the next thread after a removal, closing) replaces it. The pane
  without the keys dims its cursor rail. Clicking inside a pane gives it
  the keys.
- **Contrast.** The theme hook supplies only `--bg`, `--fg`, `--accent`,
  `--selection`. Every other tone is derived in app.css with `color-mix` from
  those two ends, so a theme with a dim comment color can't dim the app:
  `--muted` is fg 65%, `--border` is fg 12%, `--unread` is fg pushed toward
  white 40%, `--accent-hot` is the accent with chroma pushed up 35% (for the
  mark and the tube's status text when sync is in trouble only). Body text is `--fg` at 14px; only dates, counts,
  and to/cc lines are muted. Authors are never muted. *default*
- **What the accent says.** One colour, a few claims, told apart by where
  it sits. A new use is one of these or takes another signal; a changed
  meaning is changed everywhere it is said. *default*

  | Says | On the desk | On the phone |
  |---|---|---|
  | Unread | a row's count pill (the words go bold in `--unread`) | a row's dot, Later's count in the capsule and the views sheet |
  | Now | Now's header, its senders, a thread's level | Now's bell, a thread's level |
  | Where you are | the lit station, the cursor's rail, the pager's dot | the tick on the current view, the level picked |
  | Yours | a star, your own rule's why-line | nothing (a star is `--orange`, and no why-line is drawn) |
  | Press this | keys, buttons, links, focus | tinted controls, links, focus, Archive's swipe |
  | pneu itself | the mark, a check running | the mark, a check running |

  Muted never means unread. Later's count in the desk's column stays
  muted: there the accent is where you are. Noise has no count and no
  mark: it never asks. Trouble is `--accent-hot`, and on the phone, as
  Trash and Spam are, `--red`.
- **Words and numbers.** A time of day is `3:04 PM` wherever the app
  shows one, the bar's tooltip and a notification included; what a
  command prints in the terminal stays 24-hour. An age is triage.js
  `ago`: `5m ago` on the desk, `5 minutes ago` on the phone. A count has
  thousands separators. `Updated` is Gmail's last sync and nothing else;
  the phone's local inbox says `Loaded` for when its rows were last the
  server's. *default*
- **Separation.** Rows are divided by a 1px `--border` line, not zebra
  stripes. Message cards are bordered with a 3px left rail. Section headers
  (thread subject, compose fields) use a single rule above, never boxes
  inside boxes. *default*
- **Keyboard-first.** A cursor row is always present in index views and is
  the primary visual state. Mouse works everywhere but nothing is mouse-only.
- **Keys (HEY navigation, Gmail actions).**
  Views: `1` Inbox · `2` Later · `3` Noise · `4` Starred · `5` Sent · `6`
  All · `7` Spam · `8` Trash (Later and Noise only while their stations
  are on the tube; otherwise `2` and `3` do nothing and `?` leaves them
  out). The attention chooser's `1` to `4` (Now, Today, Later, Never)
  are ordinals in its own list and don't match these.
  Move: `j/k` (or `↓/↑`) rows (list) or scroll three lines (thread) · `g/G` first
  and last row · `>`/`<` older and newer page (`<` lands on the last row) ·
  `n/p` messages · `Space`/`Shift+Space` page the thread · `Enter`/`o` open
  (list) or fold (thread) · `x` select · `u`/`Esc` back to list (Esc
  first blurs any input; on a search's list with no thread pane open, Esc
  leaves the search).
  Panes: `h` (`←`) list · `l` (`→`) thread · `Tab`/`Shift+Tab` switch · `Esc` (list) closes the thread · `+` maximize.
  Replying: `Ctrl+.` between the draft and the thread beside it.
  Act: `a` archive · `A` the sweep: Noise's Trash all, Later's Clear
  (Later and Noise only; below) ·
  `t` or `#` trash · `!` spam · `s` star · `U` unread ·
  `z` undo · `r` reply all · `R` reply · `F` forward · `w` or `c` write ·
  `v` open in Gmail (block, RSVP live there) · `S` sync now · `/` search ·
  `?` key overlay · `m` attention (below; only on a row or thread its
  account's attention sorted, else it does nothing and `?` and the
  footer leave it out).
  Number keys work from anywhere, including inside a thread, so getting back
  to the inbox is `1` or `u`. The tube fuses the number to each view
  name as a small superscript (btop-style: the key lives inside the
  label); the key footer and the `?` overlay render keys in accent too.
- **Actions in index views** act on the selection if any, else the cursor row.
  After an action the cursor stays put (next row slides into it). *default*
- **Undo.** Every destructive action shows a toast with `z` to undo
  until the debounced push fires. *default* It is the action's icon in a
  ring, one word (`Archived`) and Undo; the ring is the time left. Once
  read (1.5s, a sweep's split 4s) it folds into the ring alone, now a
  counterclockwise arrow with `z` inside, which still undoes until it has
  run out (8s on the desk, 10 on the phone). Only a toast with an Undo
  folds: a failure, or a sweep that partly failed, keeps its words. One
  carried to the next page comes as it would be by then. With Reduce
  Motion nothing moves but the ring still runs out. The phone draws no
  subject, and a screen reader hears it. An attention correction is on
  the same stack: `z` puts the verdicts (or the rule) back and fetches
  the list again (the row comes back if it still belongs there), and
  when something newer has changed them since, leaves that and says so
  (`Changed since; left as it is`, `The rule changed since; left as it
  is`). An undo the server can't do yet (the first pull still running,
  a lock) stays on the stack for `z` to try again; one that failed for
  good, or that the server no longer has, goes. A sweep is one entry
  on the stack however many writes it made, each part (an account's trash
  or archive) stored as it is answered: `z` or its toast takes every
  part back, newest first, each leaving the stored entry as its outcome
  is known, and the toast names each account that stays trashed or
  archived (and why), changed since, or may have been restored; a part the server
  can't do yet stays for `z` again, alone. The entry weighs as many as
  its parts against the server's 20: when later actions push its oldest
  parts out of the server's reach it keeps the rest, and its undo names
  the accounts that are too long ago to undo. A page left midway keeps
  what it hasn't tried, and nothing interrupted resumes by itself.
- **Attention chooser (`m`).** A small modal for the cursor row (list) or
  the open thread, bound to it when `m` is pressed, that leads with the
  sender (docs/inbox.md 4). It asks for the rule's preview on every open
  (a token per open) and draws, before any level that could make a rule:
  everything the rule matches (`mail from a@example.com that names no
  list, signed or not`, or `mail on the list x.example.org, signed or
  not`) and whether this message's sender is verified; then up to five
  subjects with dates of the mail claiming that sender in the last 30
  days, drawn as the sender's text, a hint and never proof (From can be
  forged); then the four levels on `1`–`4` (Now, Today, Later, Noise: the level
  stored as `never` is read everywhere by its list's name),
  each with where it puts the thread, the current one marked with who
  decided it (`set by you`, `your rule`, `the model`, `pneu`, or `not
  judged yet`); then the scope, `s` flipping it: "This sender, always"
  ("This list, always" for a list) or "Just this thread". A level acts at
  once in the scope shown: always makes the rule from the preview's
  token, the thread sets its inbox messages as your verdict. The scope
  starts at always only for a verified binding (the address, or a list
  its signature covers) on mail that isn't GitHub's; otherwise at the
  thread, always still offered. Under always, Now says what it will do,
  this message and later mail apart: for a list nothing signed, first
  that nothing on it can reach Now; for a GitHub bot, this message and
  the bot's later notices at Today, the list's verified mail from people
  at Now; otherwise this message at Now, or held at Today when it isn't
  verified, and later mail at Now when the sender's domain signed it.
  The binding, its note and the recent mail scroll on their own; the
  levels and the scope stay in view below them. Each sender value
  (address, list, domain, subject, date) is its own field among the
  page's words, never cut by the line it is in. Until the preview has
  drawn, no level acts unless the thread was picked (`s` or a tap); a
  preview that failed, was refused, or found no single sender offers
  the thread alone and says why. On Inbox, Later or Noise a row whose
  level the list doesn't show leaves it as archive's does, with the same
  toast and `z` (whose undo fetches the list again rather than putting
  the row back); a rule moves threads through the next pass, and a
  thread with your own verdict keeps it. The status line says which was
  made (`This thread goes to the Later list`, `Mail from this sender goes
  to the Later list`, naming no sender, and at Now what it does), and `z` takes back either.
  A thread with more than 500 inbox messages can't be set as one: the
  chooser says so and offers the rule alone, already chosen only where
  always is the default; otherwise no level acts until always is picked.
  Like the unsubscribe dialog: nothing acts until it has drawn
  and `m` is up, a redraw (the preview arriving, `s`) arms again, repeats
  are ignored, every key is the dialog's, Esc or `q` closes; the key
  that confirms is held through its keyup, so a held `3` never becomes
  the view key. A cursor move, a re-render of its list or thread, or a
  repaint of its message's frame cancels it, and a thread gone from the
  page by the time a level is picked gets nothing written. Sender text is
  drawn as text, controls as escapes. On the phone the levels are the
  list icons over their names, every button is in the tab order, and a
  click with no pointer before it (a screen reader's) acts once armed.
- **Key footer.** A bar across the bottom lists the keys for the pane that
  has them (list, thread, or compose) on the left: each hint is its key in
  the accent (leaning toward fg) and its label muted, about `2ch` apart,
  no separators. It swaps with focus in the split. It lists only the
  everyday keys (the rest are in `?`); the thread's adds `o link`,
  `f files` and `X unsubscribe` only while each has something to act on:
  a chip on the cursor message, a viewable attachment in the thread, a
  `List-Unsubscribe` header on the cursor message. Both add `m attention`
  while the cursor row or the thread is sorted. Hints step aside once
  learned: after a key has been used three times in that pane its hint
  collapses out (width and opacity, 360ms); `?` always stays. The counts
  are this browser's (localStorage); when any hint has gone, the `?`
  overlay ends with a button that brings them all back.
  The toast (Undo, above) floats just over its right end. The bar runs under the tube too. Where the
  list is in time is the pager row's (Index views), never the key bar's.
- **Sync state.** The mark says how current the view is: at rest when
  fresh, breathing (opacity and scale, 1.4s) while checking, and in
  `--accent-hot` for every problem below (a service worker, the link
  down, a failing account, stale) and for a client's version nudge. The
  tube's foot is empty while healthy. What came of a sync `S` asked for
  is the toast's to say: a round ring turning about pneu's mark, no
  words, until every account's sync has ended and the list shows what
  came; then the ring closes on a tick and it opens out to `2 new`
  (unread threads or messages the list didn't have), `Updated`
  (something came that this list doesn't show, or a change that isn't
  new mail) or `No new mail`, for 2.5s, or `work: sync failing` in red.
  It never covers a standing Undo, a sweep or a failure. No other sync
  says anything. A problem's line stays in the foot (wrapping, three
  lines at most), in
  `--accent-hot` (the nudge muted), until it's over. Clicking that text,
  or the mark while it is hot, opens the details; the `?` overlay leads
  with them always. A screen reader hears changes of state through a
  live region, as before, and the mark's label carries the current line.
  The states, in priority order: `A service worker was removed
  from this window · Reset window data (bar menu)` in `--accent-hot`, in
  either mode, when the page finds a service worker registered on its
  origin (pneu never registers one: `worker-src 'none'`); it unregisters
  each and holds the line until reloaded, since whatever the worker served
  may still be running (docs/client.md R4). Then, on a client (docs/client.md),
  `Can't reach <server> · retrying` in `--accent-hot` while its link to
  the server is down (`<server>` is the SSH target it was paired with;
  the page keeps what it shows, and the line comes back when the link
  does); `Checking…` while a sync `S` asked for is queued or running, or `S`
  hasn't been answered yet (the server says queued at once; the line gives
  up waiting after 10s; the mark breathes and the foot stays
  empty): scheduled, launch and focus syncs are quiet, or
  a 30s period would keep the mark breathing; `<account>: sync failing`
  (`+N` for more) in `--accent-hot` once an account has failed as many
  times as the bar widget calls sick (one); `Updated 14m ago` in
  `--accent-hot` when idle and older than three sync periods; otherwise
  `Updated just now` / `Updated 3m ago` (said in the mark's
  label and the details, never in the foot). The age is the oldest
  account's last successful sync: the view is only as fresh as its
  stalest account. On a client, whatever the line says gets a muted `·
  Update available` after it while the version nudge stands (this
  machine's build and the server's differ; docs/client.md "Versions and
  updates"), and the details say which side is older and which bar-menu
  item updates it. Only ready accounts count; one in its first pull or
  waiting on setup or reconnection is the `#accounts` strip's (on a
  client, an account whose Gmail access lapsed shows `pneu account auth
  <name>` to run in a terminal there, and Fix with agent, instead of
  Reconnect: the consent waits on the server's lieer), and with
  no ready account synced yet the line is empty. A push (after a
  keystroke) never shows as checking either. The age refreshes every 30s while
  it can matter and on focus; a screen reader hears changes of state (a live
  region), not the age ticking. Never a progress bar.
  `data-accounts` carries each account's `lastSync`, `queued`, `running`,
  `failures` and `error` (and, for the details only, `pollEvery` and
  `push`), and the line reads its stale threshold from the
  sync period (`data-every`), so the first paint is right; SSE `account`
  keeps them current: sent when a sync is queued, starts and ends.
  `syncing`/`sync` still bracket each sync, for the line only; a sync that
  pulled something is also a `view` (below), which re-renders. Every
  `/events` stream opens with `hello`, carrying every account's view, so a
  reconnect puts the line right at once. A queued or running flag with no
  news for 11 minutes (its end lost while the stream stayed down; a sync
  is bounded at 10) is ignored.
  The details (Esc or a click closes them; the `?` overlay leads with
  the same) give, per account, the last sync as a time
  and an age, whether it's checking now or queued, failures and the last
  error, its attention (`Attention: off`, `Attention: on · rules only, no
  model`, `… · rules, then Claude (Anthropic, through the claude CLI)` or
  `… · rules, then your own program`, then with a model `· your notes in
  use` or `· your notes weren't read: <reason in words>`, and, when the
  engine isn't healthy, why in words and that everything shows in
  Inbox), and its instant mail
  (docs/push.md D7): `Instant: delivering ·
  last message 2m ago`, `Instant: listening · no message since pneu
  started`, `Instant: quiet · nothing in 24h`, `Instant: starting`, `Instant:
  off`, or `Instant: failing — <reason in words>` with the command that
  fixes it (`pneu account push <name>`; `pneu push init --reconsent` for
  the push owner's grant; for an API, permission or org policy,
  `pneu account push <name>` prints the fix; none for a network
  failure, which retries). Push never touches the line itself or turns
  anything red. The footer is the polling note, `Checks every 30s`, from
  the engine's real delay (`pollEvery`, gmi `PollDelay`: the ready
  accounts' shortest, else `data-every`), and an account backing off
  after failures says `checks every 4m while failing`. On a client also
  the link (connected, or why not, and since when) and both builds'
  revisions, and the commands are to run in a terminal there (they run
  on the server over SSH, as `pneu account auth` does).
  On a client a write that couldn't reach the server says so instead of
  its usual failure: `Not sent: can't reach <server>.` when nothing left
  this machine (pressing again is safe), `<server> didn't answer; checking
  when it's back.` when it may have landed; the next `hello` (the link
  back) brings the generation, and the list reconciles. An unsubscribe
  (X) whose POST never left says `Not sent: can't reach <server>. Nothing
  was sent.` with `y` to preview again; one whose answer was lost says
  `<server> didn't answer; checking when it's back.` and asks for the
  stored result as usual; a preview that couldn't reach the server
  flashes `Unsubscribe: Can't reach <server>.` A page loaded
  while the link is down is the client's own error page: what's wrong in
  local words, the bar-menu action or terminal command that fixes it, and
  a reload once the link is up. A server never shows any of this.
  `S` asks for a sync on every account now (`POST /sync`, coalesced with
  one already waiting). Opening the window asks too: `pneu open` sends
  `launch` over the control socket (docs/client.md) before it opens or
  focuses the window, so every path in (a new window, a restored one, a
  focus) syncs; `/open` itself starts nothing. Coming back to the window (focus or shown again,
  not a click into a mail frame; at most every 20s) asks the same. The
  phone buzzes on Gmail's push, and an idle sync is about a second, so
  the mail is there by the time you look. *default*
- **Other windows.** Two windows (or a stale tab) stay in step through the
  server's view generation (docs/client.md "Changes from other windows"):
  `(epoch, gen)`, the epoch random per server start, gen bumped once by
  every write that changes what a list or thread shows (a tag write, undo,
  mark-read, a send, a mailto unsubscribe, a sync that pulled something).
  Each bump is an SSE `view {epoch, gen, from, threads}`: `threads` the
  `(account, thread)` pairs written, none for a sync (anything may have
  changed); `from` the writing page's `X-Pneu-Window`, a random id per page
  load sent on every write. Every page is labeled with the pair as of
  before its query (`data-epoch`/`data-gen` on body), and every stream
  opens with `hello {epoch, gen, accounts}`, as of subscribing; no event
  the hello already counts follows it. On `view`, or a `hello` that
  differs from a pane's label, the list re-renders in place when quiet
  (the sync rule above: never under typing or a write in flight, cursor
  kept), and an open thread the event names (any, for a sync or a hello)
  is fetched again in place, keeping the cursor message, folds and
  scroll, without marking anything read. While you're in the middle of
  something there (a dialog, an unsubscribe, link hints, a text selection)
  its title says `changed elsewhere` instead, and it re-renders when
  you're done. A window skips only its own write's event, and only once
  it has applied that write's answer (the answer carries its gen); while
  its writes are in flight the event waits for them, and one never
  applied reconciles like any other. `from` saves a refresh, nothing more.
  An undo whose thread another window wrote since says so in its toast,
  `Changed elsewhere · z undoes yours anyway`; z still undoes yours (last
  writer wins).
- **Theme.** Everything references a CSS variable; nothing hardcodes a color.
  Verify against three Omarchy themes (one light) before merge. *default*
- **The phone's pages** (docs/phone.md; the phone listener only) follow the
  phone's own light and dark (`prefers-color-scheme`), never the desk's
  theme, with system sans in place of the desk's mono. Until mail comes to
  the phone there are four, none with script: the pairing form (one field,
  the code `pneu phone add` printed, which it asks for in the Home Screen
  app); the number page (the six digits to type at the terminal, large,
  and a Continue button); the one-tap page (a navigation another app
  started arrives without the strict cookie: "Continue to pneu", a link to
  the path asked for); and the paired page, which names the phone.
  Nothing typed on them is ever shown back. Wrong tries say how many are
  left; an ended, expired or used code says to run `pneu phone remove`
  and `add` again at the server.
- **Bar widget** (`shell/BarWidget.qml`, its decisions in `shell/status.js`).
  The mark in the bar's foreground at rest, the accent with the unread
  count, the urgent colour when the count can't be trusted; a first
  download shows its percent in place of the count; `style: Minimal` shows
  only unread mail or a warning. With attention (docs/attention.md "The
  bar": `attention` in the file) the number and Minimal's mark go by
  `attention.now` plus `attention.today`, the threads that want you now
  or today, and the accent only by `now`: today alone draws the count in
  the bar's foreground. The tooltip's count line names now's senders
  (`3 for now · Ann, Bo`, from `nowSenders`), a second line says today's
  (`6 for today`, or `Nothing for today`), a third the unread total (`11
  unread in all`); without it, or with it malformed or not adding up to
  `unread`, all of this is the unread count as before. It reads only `status.json`: version 1
  (a server's) or 2 (a client's, docs/client.md). Warning: no readable
  file, this machine's pneu stopped or silent for 20 minutes, an account
  failing, needing re-auth or not set up, and on a client the server out
  of reach (`server.link` down, or `starting` for more than 90s) or
  silent (`server.statusAt` 20 minutes old: the counts are stale even
  though `updated` keeps ticking). A client still connecting just after
  start is neutral: `Connecting to <server>…`. The tooltip lists what's
  wrong: `Can't reach <server> since 2:02 PM · <server> is offline` (the
  reason in local words), `No word from <server> since 2:02 PM`, the unread
  line with `(as of 2:02 PM)` when stale, the accounts; on a client the
  commands that fix an account say `on <server>`. Every string from the
  file is drawn as plain text after control and bidi characters are
  dropped. Left click runs `pneu open` (or the `command` setting); right
  click opens the menu: **Open pneu**; **Fix with agent** only when
  there's something to fix (an account failing; on a client also the link
  out, a protocol mismatch, its own daemon stopped or silent, the server
  silent), which runs `pneu agent`; on a client **Update pneu** when
  `server.update` says this machine is older or the builds just differ
  (runs `pneu update` in Omarchy's floating terminal, which asks before
  changing anything) or **Update <server>** when the server is older
  (runs `pneu agent -update`, whose prompt says how to update it from the
  server's own checkout), neither a warning, the tooltip saying which;
  **Reopen pneu (reset done)** for 30
  minutes after a reset this widget started; **Reset window data…**,
  which first says what it does (closes pneu's app windows and deletes
  compose drafts saved in the browser; a pneu tab or popup needs the
  browser quit first) and runs `pneu reset-window` on a second click. Every item runs a fixed argv from `status.js`, never a shell
  line and never anything from the file. A suggested command shows an
  account name only when it is a plain word (`config.ValidName`), else
  `<account>`. *default*

## Index views

Inbox (default), Starred, Sent, All (All Mail), Spam, Trash, and with
attention Later and Noise. Same template, different query. Paginated
(`<`/`>`, 50 threads a page).

- **Inbox, Later and Noise** are all `tag:inbox`, cut by each thread's
  attention (docs/attention.md "Threads and lists"): Inbox shows `now` and
  `today`, Later `later`, Noise `never`, so a thread is in exactly one.
  Only an account whose attention is on and healthy is cut; any other
  gives every inbox thread to Inbox and none to the others, and with no
  account cut Inbox is the plain query it always was. `/later` and
  `/noise` exist with attention off, as empty lists. A cut account's
  inbox is read whole, each thread with its level, into a snapshot kept
  until the database or the account's verdicts change, and all three
  lists page through it. Past 20,000 threads the oldest aren't sorted:
  none of the three shows them, and the last page of each says `Mail
  before <date> isn't sorted here · All has it` (and `>` there says the
  same in place of "No older mail"). Its rows carry `data-attn`, the
  thread's attention, only for an account that is cut, and a thread at
  `now` has its sender in the accent; nothing else about a row changes.
  With an account cut, Inbox is in sections (docs/inbox.md, 2): its
  threads at `now` first, then the rest (`today`, and every thread of an
  account that isn't cut), each newest first, ordered so before the page
  is cut, so a `now` thread is on the first page however old. Each
  section on a page has a header, an `<li>` that isn't a row (its icon
  and name, no count), which keys, the cursor and the pager never see.
  Nothing is drawn under the rows (docs/inbox.md, 6: the fold went):
  Later is reached by its station and its key, and its count is the
  station's; on the phone by the capsule at the bottom left of Inbox,
  whose right half carries the same count (docs/inbox.md "As built:
  6B"). After an archive, an undo or a correction, done or
  put back, a sectioned Inbox fetches its list again in place, in every
  layout and on the phone, never reloading (the URL, the toast and its
  Undo, an open or maximized pane stay), once writes, keys and a finger
  are quiet; the cursor stays on its row, by account and thread, else in
  its slot. The plain list patches itself as before. On any list, a row
  whose write failed goes back only into the list and render it left; a
  list paged or fetched since is fetched again instead. The Later station
  keeps its count.
  What puts mail at a level is docs/attention.md "Deciding"; for
  GitHub's notices (docs/inbox.md, 1): an event with no words of its own
  (merged, closed, reopened, assigned, unassigned) is Noise, a bot's
  notice is `today` at most and never interrupts, under your rule too,
  and a person's is `now` only as before (a mention, review request or
  assignment in a repository whose owner you named).
  Its `data-oldest` is empty, so its pager shows the span without the
  timeline. A page past 10,000, on any list, is past the end: empty,
  with only a way back.
- **Later and Noise say why** (docs/inbox.md, 5). Each row there carries
  a why-line from the one verdict that placed its thread (the one the
  chooser's `data-attn-by` names): the kind in a word when the verdict
  has one (`person`, `transactional`, `notification`, `bulk`, `noise`),
  then who decided, `model`, `rule`, `your rule` or `you`; a row your
  rule placed is in the accent. Fixed words from the server, never the
  mail's. On the desk it is a column before the date; the phone's
  Later and Noise have none, and its Inbox's Now rows carry it as a line
  under the preview. No other list has it.
- **The sweep**, on Later and Noise only: `A` on the desk, a button
  above the rows on the phone while the page has any. Noise's is
  **Trash all**: every thread the page drew goes to Trash. Later's is
  **Clear**: each thread goes the way it usually does, the server's word
  on the row (`data-usual`, `usualOf`, the same as the thread strip's
  mark), a starred one to Archive. The phone's button says what it will
  do: Trash all or Archive all when every row goes one way, else Clear
  with the split under it (`18 to Trash · 5 to Archive`), its icon the
  larger part's; a star changed on a row redraws it. Never by itself and
  with no confirmation: one ordinary `POST /tag` per account and action,
  in the order the rows first name them, one after the other, each with
  its rows' message ids. The id cap (5,000 on the desk, 500 on the
  phone) is checked on the page for every write before anything is
  sent; over it, nothing is sent and the status line says how many and
  to sweep in smaller pieces. So is a sweep of more than 20 writes,
  more than one undo can take back. A part behaves as an ordinary trash
  or archive does on `locked` (the one retry the server asked for, which
  wrote nothing), and is never sent again after a failed or uncertain
  write. The toast says the split (`Trashed 18 · archived 5`) and, a write at a time, only what is known: done; nothing
  to do; not done, and why (refused, nothing written); or may have been
  done (no answer, or the server couldn't say). One that succeeded stays
  with its undo, and nothing is retried by itself. On the desk a long
  line wraps, its Undo beside it. While it runs, a second
  `A` or tap, the triage keys, the chooser and undo say `Trashing all…`,
  `Archiving all…` or `Clearing…` and do nothing, and a held `A` never
  starts another. However it ends, the page fetches its list again in
  place, never reloading.
  A correction on Later or Noise, its undo, or a rule made there, fetches
  the list again in place, so the why-line is the server's.
A paged list's `main.list` carries `data-paged` and `data-oldest`, the
view's oldest message date (RFC 3339 in the server's zone, as the rows'
`<time datetime>`, empty when unknown): one notmuch search
per account (`--sort=oldest-first --limit=1`, the list's exclusions),
the oldest across accounts, cached per query until the view generation
moves (searches too, the last 16 queries). An account that fails makes
it unknown and uncached. An unpaged list never asks.

- **The pager row**, on every list at the top of the list pane (sticky),
  always the same height, so switching between a paged and an unpaged
  view never moves a row (2026-10-04). On a list that fits one page it
  is empty: its background and bottom rule only. A paged list's: `<`
  newer on the left and older `>` on the right, each with its key drawn
  as a small keycap, dimmed at either end; between them, in dates, not
  counts:
  - *The page's span*, newest to oldest, from its first and last rows'
    own dates (`<time datetime>`): `Sep 23 – Aug 14`; a year other than
    this one once at the end, `Dec 30 – Nov 2, 2024`; across years both,
    `Jan 3, 2025 – Dec 12, 2024`; a page within one day, `Sep 23`.
    Months as the rows'; tabular figures. Days and years are read off
    the server's datetimes, so they agree with the rows wherever the
    browser runs (a client in another zone).
  - *A timeline*: `now` at its left end and the year of the view's oldest
    message at its right (muted, 11px), the track between mapping time
    linearly from now back to that date. An accent segment spans this
    page's dates (at least 4px, so a dense page shows); a dot sits at
    the cursor row's date and glides as the cursor moves (160ms). With the
    oldest date unknown the timeline hides and the span stays.
  The span and segment follow the rows: an archive or undo that changes
  the page's first or last row, or new mail, moves them. A click on `<` or
  `>` is the key (the split swaps the pane). Reduced motion: no
  transitions. Theme tokens only.

- **Merged stream.** Both accounts in one list sorted by date. No per-row
  account marker; the account shows on the thread page only.
- **One line per thread:** `authors · subject · count · date`. Authors and
  subject truncate; date is right-aligned and fixed width. The authors column
  scales with the viewport (`clamp(14ch, 22vw, 28ch)`). Count renders as a
  small bordered pill after the subject, only for threads with more than
  one message; on unread rows it takes an accent wash. A thread with an
  attachment (notmuch's index-time `attachment` tag, any message) shows a
  paperclip ahead of the date, in the date's muted tone.
- **Authors** show the account's own `user.name` (or address) as `me`, once,
  as Gmail does. Sent shows `To: …` instead: the recipients of the thread's
  newest sent message, `me` for the account's own address.
- **Row states:** unread (bold + accent), starred (glyph before authors),
  cursor (background), selected (checkbox glyph + background), for now
  (sender in the accent, above), all combinable.
- **Dates:** time if today, weekday if this week, `Mon D` this year, else
  `YYYY-MM-DD`. Full timestamp on hover. *default*
- **Star toggle** is the glyph; clickable and `s`.
- **Spam and Trash** add an `Empty` button in the header. Empty is confirmed
  once, then the messages are removed locally and pushed; Gmail purges.
  (Engine question: verify lieer pushes a local delete, otherwise Empty is
  `-spam`/`-trash` plus Gmail's 30-day purge.)
- **Search** is the same view with the query shown on the tube's search
  station.
- **Motion** (`web/static/motion.js`; the timings are the approved
  mock's). Small, quick, and never in the way: the state changes on the
  key and motion only catches up; the next key ends any row still
  opening or closing (and the cursor moving with it) and acts on the end
  state, while a glide is retargeted and a star or a wash plays out. With
  `prefers-reduced-motion` none of it runs: every change is what it was
  before (the cursor jumps; a removed row keeps its 120ms fade). Colours
  are the theme's tokens.
  - *The cursor glides.* One element under the rows carries the cursor
    row's look (selection background, accent rail, muted rail in the pane
    without the keys) and moves to the cursor row, measured (rows needn't
    share a height): 110ms, `cubic-bezier(.2,.7,.3,1)`, on `j/k`, `g/G`
    and a click. A press mid-glide retargets from where it is, so holding
    `j` never lags. A list rendered or re-rendered (a load, paging, a
    refresh, a resize) places it still. At rest it looks exactly as the
    row's own `.selected` look did.
  - *A removed row closes its gap.* Archive, trash or spam slides the row
    28px right as it fades, then its height closes (280ms in all); the
    rows below move up, so the next row moves into the cursor, which stays
    put. From the last row the cursor moves up in step. Undo is the
    reverse, shorter (240ms): the gap opens, the row fades in from the
    right.
  - *The star pops.* Starring (`s`, the thread pane's `s` on its row, an
    undo) scales the star 0 → 1.35 → 1 while it turns −30° → 8° → 0
    (360ms), six 3px accent sparks burst about 11px from it and fade
    (420ms after 70ms), and the subject slides over as the star's width
    opens (150ms). Unstarring shrinks it out (160ms). At rest the star is
    the same glyph as before. The thread page's stars (one per message)
    don't pop.
  - *New mail opens in.* A refresh of the same list (a `view` or `hello`;
    not a first load, another view or page) opens each row it didn't have
    before, by account and thread, from nothing to its height (240ms,
    `cubic-bezier(.2,.8,.2,1)`), then washes it with the accent at 20%,
    fading over 1.6s after 240ms. The cursor stays on its thread and moves
    down in step. More than ten new rows at once (a first pull filling the
    list) is a bulk change and renders still. A narrow list refreshes by
    reloading, so it keeps the rows it showed across the reload
    (sessionStorage, for 15s) to tell what's new.
  - *Key scrolling eases.* `j/k` on a thread, `n/p`, and the stacked
    list keeping its cursor centered move the pane by an exponential
    approach (time constant 45ms, so it settles within ~200ms of the last
    press at any frame rate). A press moves the target, not the start, so
    a held key is one continuous glide; a wheel or drag meanwhile wins and
    the glide stops. Opening a thread lands at once.
  - *A thread slides in.* One replacing another in the pane (a click, a
    key, moving on after a removal) comes in from where it lies in the
    list, 10px from below or above, fading up (180ms, its first blocks
    12ms apart); the pane's sheet and title band stay put.
  - *An emptied list draws its mark.* Triaging the last row away draws
    the watermark's stroke (1.3s, `cubic-bezier(.45,0,.2,1)`), a little
    brighter than at rest; a list that loads empty shows it still. No
    words with it.

## Thread page

- **Header:** subject, account, thread count. Actions are keys; a small
  action strip repeats them for the mouse. `Open in Gmail` lives here.
  A sorted thread shows its attention at the title's right end, small and
  muted as `n of N` is (`later · by you`, `today · not judged yet`; `now`
  in the accent).
- **Messages:** newest expanded, everything already read collapses to one
  line (`from · date`). `j/k` scroll the thread three lines and `Space`
  pages it (the thread holds focus while it has the keys, so arrows and
  PageDown work too); `n/p` move the message cursor, expanding the
  message they land on and putting it at the top (the first at the very
  top, subject and all; one near the end only as far as the thread
  scrolls), and leave the one they left open; `Enter` folds or unfolds
  the cursor message. *default*
- **Message chrome:** flat, no indentation by depth. Each message is a card
  with a 3px left rail: border color at rest, `--fg` when unread, `--accent`
  under the cursor. Header shows `n of N` on the right.
- **Days:** a divider over the first message and where the day changes,
  naming a silence before it. The phone has none: a card's time carries
  its day there, as the list writes it (`Oct 7, 7:28 AM`), unless that is
  today.
- **Expanded message:** from, to/cc, date, then the body in the sandboxed
  frame (HTML) or a `<pre>` (text). Attachments as a list under the body.
  A remote image never loads from its own host: only from pneu's image
  cache, which the server's fetcher fills (docs/trackers.md, step 4). For
  mail older than the cache the page asks for a body's images by itself;
  otherwise, and always in spam and trash, "Load N images" asks.
- **Quote fold.** As Gmail trims content, a reply's trailing copy of what
  it answers folds behind a `···` pill, closed; a click or `.` (the cursor
  message's, all of them) opens it. Never the thread's first message (a
  forward, or a reply to mail that isn't here, shows whole), never a quote
  with the reply's text after it (inline replies), a body that is all
  quote, or a forward ("Forwarded message", "Begin forwarded message",
  Subject: Fwd:). Text (textbody.go): the last `>` run with only blank
  lines after it, with its "… wrote:" line, or an Outlook-style copy from
  "-----Original Message-----", an underscore rule or a From:/Sent: block
  to the end. HTML (mailframe.js, after sanitizing): the first top-level
  marker with nothing after it, `.gmail_quote`, `blockquote[type=cite]`
  (with Thunderbird's `.moz-cite-prefix`), `.yahoo_quoted`,
  `.protonmail_quote`, or Outlook's `#appendonsend`/`<hr>`/`#divRplyFwdMsg`
  to the end of their container, wrapped in a `<details>`, which toggles
  without script. Matching quotes against earlier messages' text (Gmail's
  marker-less trim) is not done. A fold's state outlives a repaint and a
  refetch.
- **Attachments.** Each is a link to its `/part` URL: images, PDFs, audio
  and video open in a tab, everything else downloads (on the phone each
  opens in the viewer, with Share for Download: docs/phone-native.md). What pneu can show
  gets a viewer: `f` opens the cursor message's first (else the thread's
  first), a plain click the one clicked (a modified click keeps the link's
  own behaviour). It is a
  near-fullscreen modal in the help overlay's dress: a title row with the
  name, `i of N` and Previous / Next (disabled at the ends) / Download /
  Open in tab / Close, the attachment below.
  `n`/`p` (`→`/`←`, unless a player has focus) step through every viewable
  attachment in the thread in document order; `d` downloads, `o` opens in a
  tab (only what `/part` serves inline), `Esc`/`q` close and give the keys
  back to the thread. Keys work from inside its frames too, except
  Chromium's PDF viewer, which keeps them: a PDF shows a hint, and a click
  anywhere in the dialog outside a control takes the keys back. The server
  decides the kind (`data-view`) from the declared type, or the filename
  when the type is generic (`application/octet-stream` and kin; a
  `text/plain` `.csv`/`.md`/`.ics` is refined too):
  - *image* (png, jpeg, gif, webp, avif, bmp, svg): an `<img>`, on a
    checkerboard. SVG only ever as an image.
  - *pdf*: Chromium's viewer in an `<iframe>`.
  - *video*, *audio*: the native player (`/part` answers ranges).
  - *text* (plain, json, logs, patches, source): a `<pre>`, decoded by the
    part's charset. Over 2 MB: a note and Download.
  - *csv* (csv, tsv): a table, first row as its header, at most 2000 rows,
    200 columns and 200,000 cells; a note says what was cut.
  - *markdown*: rendered (marked, GFM) into a mail frame at a reading
    width. *html*: the source rendered in a mail frame. Both are sanitized
    and sandboxed like a mail body, remote images only through the image
    cache and only on a click of "Load N images".
  - *ics*: the first event's title, times, place, organizer and details. A
    TZID time shows as written with its zone named; a UTC time in local time.
  - *zip*: the archive's listing (name, size, modified), 1000 entries and
    256 KB of names at most. An archive of more than 20,000 entries or an
    8 MB central directory (read from its end record, zip64 too) isn't
    parsed: "Too many entries to list (N)" and Download. No per-entry
    download.
  - Anything else (docx, xlsx, heic…) only downloads. *default*
- **Drive files.** Docs, Sheets, Slides, Forms, Drawings, files and folders
  linked anywhere in the thread show as chips under the newest message's
  attachments (it is always expanded), once each in order of first mention,
  titled from the anchor text. The link is rebuilt from kind and file id with
  `authuser` set to the account.
- **Body colors.** Plain text renders in app colors. HTML bodies render in
  app colors too unless the sanitized document declares its own background
  or text color anywhere (inline style, `<style>`, `bgcolor`), in which case
  the frame keeps a light sheet: `#f2f2ef`, not pure white, inset with a
  `1ch` margin and a border so it reads as a document lying on the desk.
  mailframe.js decides per message and sets the frame's `html{}` rule and
  `color-scheme` accordingly; the theme's `--bg`/`--fg` are passed in as the
  frame's colors. This touches the sanitizer's prepended style, so it runs
  against the hostile corpus before merge.
- **Unsubscribe** (`X`) acts on the cursor message (or the one whose frame
  has the keys), from its `List-Unsubscribe` header only, never a body
  link: one-click (RFC 8058, DKIM-verified by pneu, posted by the server),
  else the sender's first mailto or web option. A confirmation shows the
  exact destination, or the whole message for a mailto, and `y` confirms.
  Design and security contract: docs/actions.md.
- **Primary link** (`o`): a message whose HTML declares exactly one
  schema.org JSON-LD action (GitHub's "View Pull Request" is the common
  one) gets a chip in its header, `o  <name> → <destination>`, the
  destination derived from the URL that opens (`(redirect)` for known
  click-trackers). `o` on the expanded cursor message, or from inside its
  frame, or a click on the chip opens it in the browser; the chip is the
  preview, so an `o` with it scrolled out of view brings it into view and
  a second `o` opens. The URL is checked again as it opens. Without a declared
  action, a button heuristic may guess one visible, button-like link: the
  chip is dashed and tagged `guess`, the link is outlined over the frame,
  and `o` opens it only if it is still there, visible and pointing where it
  did when picked. A plain-text body gets the same guess chip from the
  words around its links (the one link left after footers, or the one
  whose line says "verify", "sign in" and the like), the link outlined in
  place. The phone has no chip, declared or guessed: a tap on the link in
  the body does it. docs/actions.md.
- **Blocked images.** An HTML body whose frame dropped receipt pixels (a
  read-receipt tool's host, or a remote image too small or hidden to be
  read) says so in its header, after the `o` chip, when a service it
  dropped is named: up to three names, the rest as a count, `blocked ·
  Substack pixel`, `blocked · Mailtrack, Yesware and Klaviyo pixels + 2
  more`. Images dropped on unnamed hosts are never on the line, and a
  body that dropped only those has no chip. It says what pneu did,
  never what the sender is; names come
  only from pneu's own table (web/static/trackers.js). Hovering or
  focusing it lists every service, then every unnamed hostname with its
  count. Not a control: no key, nothing to click. Held mail (spam,
  trash) shows it too. The phone doesn't show it. docs/trackers.md.
- **Cleaned links.** A link in an HTML body loses its `utm_*` parameters,
  and one through Amazon's, Amazon SES's or Barracuda's click wrapper
  points at the destination the wrapper names, if that destination is a
  link the frame would keep anyway; otherwise the link is exactly as the
  message wrote it. The declared `o` action is cleaned the same way.
  Plain-text bodies aren't. Open in Gmail has the original.
  docs/trackers.md.
- **Link hints** (`L`): labels over every visible http(s)/mailto link in the
  message's body, drawn by the app over the frame. Typing a label selects it
  and shows the full destination on the status line; `Enter` opens it (a
  mailto as a body click does), `Esc` closes; scrolling, resizing or moving
  the cursor closes them. docs/actions.md.
- **Actions** (`a` `#` `!` `s`) apply to the whole thread and return to the
  list at the same cursor position. "The whole thread" is the messages the
  page rendered (a row's `data-thread-ids`, the thread page's
  `data-msgids`), never the thread as it is when the write lands: a reply
  that arrived since is left as it is. A key typed in the thread pane of
  the split takes the pane's messages, at the keypress, not its row's.
  Star takes the newest of them; unstar every flagged one. One action is
  one request and one `z`: the desk sends up to 5,000 ids (the phone 500),
  and past that, or for a row that doesn't list its whole thread, sends
  nothing and says so. `POST /tag` refuses a thread without ids. The
  server reads those ids' tags first (Spam and Trash counted); if the
  action would change none, it writes nothing and offers no `z`.
  Otherwise it writes the action's whole move to every id the account
  holds, in one batch: archive `-inbox`, trash `+trash -inbox -spam`,
  spam `+spam -inbox -trash`, star `+flagged`; unstar `-flagged` only to
  the ids the read found flagged, so its replay after a sync can't clear
  a star a pull brought in on another message. A
  message already so is left untouched (notmuch skips it), and whatever
  a pull changed since the page rendered, the message ends in one of
  inbox, spam or trash. `z` puts back what the read said the action
  changed, message by message (a sent reply archived with its thread
  stays out of the inbox; trash from Spam goes back to Spam), and only on
  a message still as the action left it: every tag it added still there,
  every tag it removed still gone, and, where it puts mail back in a
  mailbox, in no other. notmuch judges that inside the write, so a
  message moved meanwhile is skipped, never resurrected. Once that write
  succeeds it is noted for the sync replay at once, for every message it
  was given; a read after it decides only what the answer names: what
  was restored, and if nothing was, the `z` is spent and the page says
  "Nothing left to undo there: that mail has changed since" and fetches
  again. Known limits: a write that lands between the read and ours can
  make the undo record slightly off (it then restores a little less, or
  skips a message), though the write itself is never off; and a pull
  that changes a message between the undo's write and its replay can
  see the replay apply the undo again, as before this change.
  A write that fails is read back. If none of its changes holds, it is
  a plain failure (`locked`, retried once, when a pull held the
  database). If some hold, ours or another writer's, or the read fails,
  it is `uncertain`: no `z`, no sync replay, an unnamed `view`, and the
  page says the action may have partly applied, fetches again and never
  retries. An undo that fails that way is dropped; one that failed plainly
  stays for `z` again. A write naming more threads than a `view`
  carries (1,000, or 60 KiB) sends an unnamed one, which every page
  takes as "anything may have changed".
- **Reply** is an inline box under the last message: `r` (all) or `R` (sender) opens it with the
  quote prefilled, `Ctrl+Enter` sends, `Esc` discards with confirmation if
  non-empty. Sending pulls, and the sent message appears in the thread.
- **Spam** is `+spam -inbox -trash`, undone by putting back what it
  changed. Gmail's classifier takes the signal; there is no block (the
  API has none, and a filter needs a scope lieer doesn't ask for). Use
  `Open in Gmail` to block.
- **Trash from the Spam view, and spam from the Trash view,** move the
  mail on the desk (trash takes `spam` off, spam takes `trash`), and `z`
  moves it back. The phone's page still refuses them.

## Compose page

Reached by `c`. Plain text. Fields: from (account picker, defaults to the
account of the current view's last-opened thread), to, cc, subject, body.
Same send/discard keys as inline reply. *default*

**The thread beside a reply** (the desk). A reply shows the thread it
answers, to read while writing. In the split the draft takes the list's
place, on the left, and the thread stays on the right as it stood when `r`
was pressed: the same messages open, at the same place. The draft is `84ch`
wide, room for a quoted line, while that leaves the thread `72ch`, and the
list's width otherwise. In a portrait window nothing being read moves: the
list and the thread's top stay where they are, and the draft rises from the
bottom (300ms) to two fifths of the window, the thread getting shorter.
The thread scrolls only when the draft would cover the message answered,
and only as far as shows it. There the draft's fields are one line (`to
Kai cc Owen Pryce from …`, and `edit`), which opens them; they are open
already with no recipient, a changed subject or a refused send. Discarding
takes the draft down and the thread back to where it was. Both ways the
panes of the page left stay drawn until the next page's are ready, 800ms
at most, and under Reduce Motion the draft is simply there or gone.
Where there is no room for two, the page shows the
draft and `Ctrl+.` swaps it for the thread and back. The message answered
has the accent's edge, and the thread's title says `replying to Kai · 8 of
8`.
`Ctrl+.` moves the keys between the draft and the thread (Tab walks the
fields, as anywhere); a click does too. In the thread `j/k`, `n/p`,
`Enter`, `.`, `o`, `L`, `f` and `v` work as on its own page, and nothing
that writes or leaves for another message does, so a stray key can't act
on mail or drop the draft. `Esc`, `u` and `h` there go back to the field
that had the focus, never discarding: only `Esc` outside the thread and
the fields does that. New mail in the thread comes in as it arrives, and
isn't marked read. A thread that can't be loaded leaves the draft the
window. A new message, and the phone, have no thread beside them.

**Forward** (`F` on a thread, the phone's More sheet) opens the compose page
on the selected message: To empty, `Fwd:` and the subject, and the message's
text, whole and unquoted, under a "Forwarded message" block of its From,
Date, Subject, To and Cc. A message shown as HTML goes as the text of what
was shown, never its HTML (PLAN.md, 7). Its files come along as chips, each
removable; the server copies them out of the mail, so the browser never
fetches one to send it back. It names no In-Reply-To, so it starts a thread
of its own, and From can be changed. Its draft is its own, apart from a
reply to the same message; one left untouched isn't kept.

**Files.** The paperclip beside Send opens the file picker; each file is a
chip under the body with its name, size and a remove button, a thumbnail
when it is a PNG, JPEG, GIF or WebP, and its progress while it uploads, one
at a time. Files are part of the draft: it restores with them, one holding
only a file is a draft, and discarding it drops them. They are kept 30 days
from their last use. A message goes only with every file it shows: Send is
refused, with the file named, while one is uploading, failed (its chip says
why and has Retry), didn't finish before the window closed, or is no longer
on the server; removing it, or attaching it again, unblocks the send. A draft
already sent once goes to the server even with a file gone: if Gmail took
it, that is the answer. A
draft's files are at most 18 MB together and 100 in number; a message over
Gmail's 25 MB is `Not sent`, and can be sent once a file is removed. Removing
or adding a file edits the draft, so one already sent is refused as below.
If the browser doesn't store a change to the draft's files (one attached,
uploaded or removed, an image's line deleted or brought back), the page says
so once, and to keep the window open.
On the phone, the card's files are chips under the subject; the picker
takes any file, and a pasted or dropped image is attached, never put in
the text (below). Design: docs/compose-files.md.

**Images in the text.** A PNG, JPEG, GIF or WebP dropped on the body or
pasted into it goes at the caret as a line of its own, `[image: shot.png]`,
and shows there in the message; its chip says it is in the text. The line is
the image: delete it, or use the chip's remove, and it is neither shown nor
sent, and Ctrl+Z has it back. Moved, it moves; twice, it shows twice; quoted,
or with anything else on its line, it is only text. Anything else dropped on
the body, and anything at all dropped elsewhere on the page, is attached, and
while a file is held over the page a dashed line and a word beside the
buttons say which it would be. A folder is refused, and while a dialog is
open a drop does nothing. A paste that has text pastes the text.

**The draft** is the one for the account compose was opened under, or the
message replied to, and stays that one when From changes. It restores with
the From that was picked, if that account can still send; a changed From
alone isn't a draft. Going Back to a compose page shows the draft as last
saved, whichever page saved it; a page whose draft was since sent or
discarded goes to the inbox.

**Sending is never repeated.** A draft keeps one id from its first render
until it is sent, stored with the draft in the browser, so a resubmit, or
the same draft reopened after the window closed, is the same send. The
server writes each send's reservation to disk before handing the message
to lieer and its result after; a repeat is answered from that record.
What the page says when a send doesn't simply go out:

- **Not sent: …** — lieer failed before Gmail had the message (it never
  started, or failed before its send call). Fix and send again.
- **Sent, but the local copy failed** — Gmail has it; lieer couldn't store
  its copy. Never sent again; a pull follows.
- **May have been sent: check Sent in Gmail** — lieer failed at or after
  its send call (whatever error it reports) without showing that Gmail
  took it, or the server stopped mid-send. pneu won't send that draft again; to send it anyway, copy the
  text, discard the draft and start again.
- A draft already sent (or that may have been) and then edited is refused
  with the same advice.
- **Not sent again** — the draft was first sent, or may have been, 29 days
  ago or more (or in the future, by a clock since set back), and the
  server's record, kept 30, may be gone. The page refuses it before
  anything is posted, with the same advice: without the record it would be a
  new send.
- **Not sent: you sent this message at 2:02 PM, or it may have gone. Change
  something to send it again.** — the account sent the same message (the
  same recipients, subject, references, body as typed and files) from
  another draft, or may have, in the last 24 hours; "yesterday at 2:02 PM"
  past midnight, in the server's zone. Edited, it goes. On the desk and
  the phone alike (docs/phone-compose.md, section 5).
- **Not sent: this draft was settled; send it again** — a phone that lost
  sight of a send asked the server to settle the draft (`POST
  /send/settle`, which answers from the record and never sends), and with
  nothing sent under its id the server closed that id for good; the
  draft goes on under a new one.

On a client, a send the link fails gets the client's own page in place of
the form's answer, and the draft stays saved in the browser: `Not sent:
can't reach <server>` (nothing left this machine; go back and send again
once it's back), or `<server> didn't answer` (it may have been sent: check
Sent; sending the same draft again is answered from the server's record,
never sent twice). Its one button goes back to the draft; it never
reloads, which would post the form again.

If the browser can't save the draft before sending, the send is blocked
with a message: without the saved id a reopened draft could send twice.
A sent-but-unresolved draft keeps its id until discarded, and past 29 days
from its first send isn't sent again; records are kept 30 days from the
last send attempt, and a never-sent draft older than that gets a new id. A mailto unsubscribe follows the same rules: once sent (or
maybe sent), previewing it again never sends it again.

Known limit: lieer's HTTP library itself resends a send whose connection
dropped mid-request, so on a flaky network one send can, rarely, arrive
twice. That happens inside lieer, beyond what pneu can see.

**On the phone** (docs/phone-compose.md, sections 4, 8 and 9). Compose is
a card of its own: no bar and no strip, a top bar of Cancel, the title (New
Message, or the subject on a reply or a forward), a paperclip and Send (the accent
arrow, off with no recipient, while a file uploads, and while a send or a
check is out); then To, a folded "Cc/Bcc, From: <address>" row a tap opens
(opened when Cc or Bcc has something), Subject, and the body, which grows.
Suggestions are rows, the name over the address. A list's glass button at
the bottom right (and the local inbox's) opens a new message; the thread's
strip has one Reply for the message `r` answers, which opens its card at a
tap: Reply All where that would reach anyone Reply wouldn't, else Reply. Its
More sheet starts with Reply, when the strip's is Reply All, and Forward. Only Send's tap sends: no Enter, no Ctrl+Enter, no Escape.
Cancel leaves at once when the draft is empty or unchanged, else asks:
Delete Draft or Save Draft. The card rises from the page that opened it
and falls back onto where it leaves for, with no motion under Reduce
Motion. While a send is out the fields are still and a toast says
`Sending…`, its ring turning about Send's arrow, as the desk's does; sent, the
arrow leaves, the ring closes on a tick, and the card goes
to the reply's thread or the last list with "Sent" for 2.5s. A send that
didn't go takes the toast away, and its words stay on the draft. The send is a fetch
whose answer is one of the states above; the draft records it as
pending before it goes, and a draft whose answer was lost (the app
killed, the network gone) opens still, "Checking whether this was
sent…", while every online phone page asks the server what became of it
(`/send/settle`, never a send); a list or thread says the answer in a
toast that opens the draft.
