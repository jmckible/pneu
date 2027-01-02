# The phone, at home on iOS

Design, 2026-12-14. Chosen by the owner from mock-ups. Everything outside
the list is built ("The build" below is its design, "As built" what was
taken); the list waits on the local inbox's shell
([docs/phone-local.md](phone-local.md)). [The phone's working
rules](agents/phone.md) bind every change here. This changes the phone's
look and some of its touch behaviour. The desk doesn't change.

## Why

The phone's pages are the desk's design at a phone's width, and the desk's
design comes from Omarchy and from being keyboard-first. On an iPhone that
reads as a port: monospace everywhere, a cursor bar on the first row with
no keyboard to move it, a key hint on the message's link chip, read mail
dimmed (grey text is disabled text on iOS), uppercase section labels, a
boxed count, a square dialog. The launch lab's invented inbox
(docs/phone-local.md, step 0) was set in the system font and felt more at
home; the owner's ruling is that the phone takes its cues from iOS, not
from the desk.

## The mock-ups

`docs/mockups/phone-native/`, drawn over the real phone pages on the
fixture mail by injecting stylesheets and a little script into the phone
preview (`TestPhonePreview`). They show intent, not pixels; where this
text and a mock-up differ, the text wins.

| File | What it is |
|---|---|
| `before-inbox-dark.webp` | the phone today |
| `inbox-light.webp`, `inbox-dark.webp`, `inbox-scrolled.webp`, `empty-light.webp` | the list as chosen |
| `thread-light.webp`, `thread-dark.webp`, `sheet-light.webp` | a thread, a long thread, a held row's actions |
| `type.css` | type and colour: the system font, iOS's sizes and system colours, sheets as grouped lists |
| `native.css` | the layout: large title, three-line rows, floating controls, cards, inset sheets |
| `now.css`, `notices.css` | Now's cards and the accent |
| `ideas.css` | the why-line on a Now card, the empty inbox, the views button |
| `native.js`, `why.js`, `empty.js`, `bottom.js` | stand-ins for markup the build writes in templates: snippets, monograms, the small scrolled title, the why-line, the empty line, the views button |

Each stylesheet is layered on the ones above it and written as overrides
(`html body[data-phone] …`), so it shows what changes; the build folds the
result into the phone's rules, it doesn't ship the overrides. `MARK_URL`
is a placeholder the render rig filled with `brand/mark.svg`. They were
rendered in desk Chromium with Inter standing in for the system font; the
owner judged the type on his iPhone from still copies of the pages.

## What was chosen

- **The system font**, at iOS's text sizes: 17/22 for a sender and for
  controls, 15/20 for a subject and a snippet, 13/18 for footnotes, 20
  bold for a section, 22 bold for a thread's subject, 34 bold for the
  large title. Unread is a semibold sender and a dot; read mail is
  regular weight and not dimmed. Monospace stays only where a command is
  shown (`pneu phone confirm`).
- **iOS's grounds**: white and true black, iOS's label opacities, hairline
  separators inset to the text, a grouped grey behind a thread's cards.
  Drawn so; the owner hasn't ruled between these and pneu's off-white and
  blue-black.
- **One accent, petit bleu** (`brand/README.md`): `#2a6a96` on white, where
  it has to carry text, `#86aecb` on black. It is on the controls that
  iOS tints (Undo, the tick on the current view),
  the unread dots, Now's bell and pneu's mark beside the sync line. No
  coloured grounds: the owner found a tinted card too much in light.
  Not the brand's stamp red either: he turned it down as the accent, a
  reddish brown on the phone.
  Trash and Spam are iOS's red. A star is iOS's orange. Everything the
  accent may say is SPEC.md's table, "What the accent says".
- **A list** opens with the view's name as a large title, the sync line
  under it with the mark, and gives way to a small centred title once
  scrolled. The band under the status bar stays opaque (docs/phone.md "The
  status bar and the safe areas"). In the shell since 2026-12-21 the
  small title is a 44px navigation row's, the large title starts in
  that row, and the mark is at its right end, not beside the line
  ("Ruled").
- **Rows** are three lines: senders, count and date; the subject on one
  line; two lines of the message. The cursor isn't drawn.
- **Now is notices.** Each thread that wants you now is a card of its
  own, as a notification is, and carries a line saying why it is there
  (the kind and who decided, as Later and Noise say it). Today is a plain
  list under its own heading. Structure sets Now apart, not colour.
  The cards went on 2026-12-31 ("Ruled"): Now is a plain list too, first
  and under its bell.
- **Later and Noise** fold into one inset card under the rows.
- **An empty inbox** is the screen a kept-empty inbox shows most: the
  mark, a line ("Nothing wants you", the owner's to reword), then Later
  and Noise.
- **The bottom of a list** floats three controls above the home
  indicator: a round button that opens the views (it shows the current
  view's icon), the search field's capsule, and Sync. The title is then
  only a title. The page fades out under them.
- **A thread** has Back as a round button floating at the top left, the
  subject as a title with the level as a chip under it, each message a
  card with a monogram, the sender's name, "to" and the time, and no
  address. There is no link chip and no `blocked` line (Jordan,
  2026-12-21 and 22: a guessed link, then a declared one, wasn't worth
  the space over a link the body has). The actions float in a capsule at
  the bottom. Search and Sync aren't on a thread.
- **Sheets** float inset from the screen's edges with a grabber; a tap
  outside closes one, so its Cancel row goes. The attention chooser and
  unsubscribe take an alert's shape, the current level filled.

## Liked, not yet specified

The owner said yes to each of these as an idea. Each needs its own design
before it is built, and the ones marked with a rule name the rule they
reopen.

- **Page transitions**: a push from list to thread and a pop back, by
  cross-document view transitions if WebKit's hold up on these pages.
- **Swipe left on a row to archive.** docs/phone.md chose a hold over
  swipes because they fight the scroll and the back gesture. The back
  gesture starts at the left edge, so a right-to-left swipe doesn't meet
  it; whether it fights the scroll is for the phone to say.
- **Archive from a thread opens the next thread**, not the list.
- **Pull down to sync**, the mark drawing itself as the indicator. It
  must keep `/sync`'s once per `PhoneSyncGap`.
- **Unwrap hard-wrapped plain text** on the phone.
- **The phone's accessibility settings**: the floating controls go solid
  under Reduce Transparency, and the type follows Text Size if the owner
  says so (recommended, not ruled).

## The build

Design, 2026-12-14, for everything outside the list. Session `ios-design`
builds it in a worktree; the list is `pwa-assessment`'s, in the local
inbox's shell.

### Ruled

The owner, 2026-12-14:

- **Grounds**: iOS's white and true black, as drawn.
- **The empty inbox has no line.** The mark, then Later and Noise, as the
  desk's empty list is the mark alone.
- **The type follows the phone's Text Size setting.**
- **Built now**: page transitions, archive opening the next thread,
  unwrapping plain text, solid controls under Reduce Transparency.
- **Built on the shell's list**: swipe left to archive, pull to sync.

The owner, 2026-12-20:

- **The shell's Sync button goes; a pull is the one way to sync there.**
  The button came with the chosen list (the three floating controls,
  above) and the pull after it, as a way to tap it; asked why both, he
  had it out. VoiceOver can't pull, and that is accepted: no hidden
  button stands in for it. The online list at `/` kept its Sync in the
  bar, since it had no pull (reversed 2026-12-22, below).
- **The pull's motion is pneu's mark alone.** Asked for something in
  the spirit of the desk's last-message-cleared draw, he saw two motion
  prototypes and chose "the mark alone": only the lettermark moves. The
  other, a capsule the mark sat in, was prototyped and not chosen. The
  mark traces its walls from the stem's foot as the page is pulled and
  pops where the pull is a Sync; while the sync is out it retraces
  (erasing from the foot, then drawing again), ending only where it is
  whole; new mail pops it once, and a toast says what came (`2 new`,
  `No new mail`; "The toast folds").
  On an empty inbox the big mark is the indicator and moves with the
  page, which he had found weird when only the heading dragged. Built in
  docs/phone-local.md "As built: 3c".

The owner, 2026-12-21, his iPhone on the shell for the first time:

- **The list's foot goes.** He saw "Erase this phone's copy" and "Open
  the inbox online" under the list and called them two edges to smooth.
- **"More in the inbox"** is the list's last row, in the rows' own look,
  only when Inbox holds more threads than the phone does; it goes to the
  online Inbox's second page. With no rows, or nothing more, nothing is
  drawn.
- **Erase this phone's copy** is the views sheet's last row, in iOS's
  red, the shell's alone, shown where the foot's was. Its question is
  asked in the sheet, which a tap on the row doesn't close: Cancel goes
  back to the sheet, Erase closes it and erases. Built in
  docs/phone-local.md "As built: the foot smoothed".
- **The large title goes below a 44px navigation row.** The top of
  "Inbox" sat in the band iOS 26's glass blurs under the status bar
  ("the glass effect at the top of the page we keep fighting"). The
  shell takes iOS's own geometry: a navigation row under the status bar,
  as the large-title navigation bar, clear at rest and opaque with the
  small title and its hairline once scrolled, and the large title below
  it.
- **Then back up into the row**, the same day: the shell got an edge that
  has iOS leave the blur out (docs/phone.md "The status bar and the safe
  areas"), he saw it sharp on his iPhone, and the empty inbox's title had
  looked low. The large title starts at the inset; the row and the small
  title stay.
- **One mark, at the row's right end.** With rows, a pull showed two
  marks: one over the title, which seemed pinned to the drag and gone at
  the pull point, and a small one beside the sync line, awkward under
  the title. He asked whether it should live top right. It does, where
  iOS puts a bar button: a pull draws it, a Sync retraces it, and it
  ends whole and fades; at rest nothing of it is drawn, so it never
  reads as a button. The line keeps its words and loses its mark. An
  empty inbox's big mark stays its indicator, and the row's stays
  undrawn there. Built in docs/phone-local.md "As built: the navigation
  row".

The owner, 2026-12-22:

- **The online lists are made consistent with the shell.** Every list
  (Inbox, Later, Noise, Starred, Sent, All, Spam, Trash, a search) has the
  shell's navigation row and large title, its three floating controls and
  its pull. The bar with its views, search and Sync buttons is gone, and
  with it 2026-12-20's "the online list at `/` keeps its Sync in the bar".
  A pull is the one way to sync there by touch, and as in the shell
  VoiceOver has no way to pull. Built in docs/phone-local.md "As built:
  the online lists' top".
- **Their rows and swipe are the shell's too**: the subject on one line,
  two lines of the message, Now's cards (until 2026-12-31), and a swipe left that archives.
  Built in docs/phone-local.md "As built: the online lists' rows and
  swipe".
- **A swipe does what the mail usually gets**, Trash or Archive, by the
  strip's rule: Today held GitHub's notices, which he reads and then
  deletes, beside people's mail, which he archives, and the swipe
  archived both. "The swipe, by the mail".

The owner, 2026-12-31:

- **Now is plain rows, not cards.** One message at Now, then Noise with
  two: the card made it feel like going to something else. A switch
  fades one list into another in place, and a card's sender stood 18px
  right of a row's and 6px above Noise's first, its surface dissolving
  into full-width rows. The bell in the accent, the heading and coming
  first set Now apart. A grey ground under plain Now rows was drawn and
  not taken: it reads as a selected row, and still flashes in the fade.
  Cards in every list would make Noise look as wanted as Now.
- **One strip under the title** in Inbox, Later and Noise: Inbox's first
  heading, or the sweep's button, `--lead` tall whatever it says, a
  hairline under it. So the first row stands in one place in all three
  and only words change. A list with neither (Starred, Sent) has no
  strip: an empty one would be space for nothing.
- **The sweep's button is drawn as the heading**, the same day: a 17px
  word in a grey box at the right was another size and another place, so
  a switch had one fade out at the left and one in at the right. Trash
  all and Clear stand where Now does, in its type, their icon the bell's
  size, no box; the accent on all of it says it is pressed. Clear's split
  is at the strip's right end, in the dates' grey. Only the icon and the
  word take a press. Not taken: a heading there too ("2 threads") with
  the action a plain word at the right, a count nobody asked for and no
  place for the split.
- **No why-line on Now's rows** ("person · rule"), the same day, as Later
  and Noise lost theirs on 2026-12-26: the phone draws none anywhere. The
  desk's Later and Noise keep theirs.

2027-01-01:

- **A section's last row takes its heading with it**, in the one motion
  its gap closes in: Now fades and shuts while Today rises into the strip,
  taking the strip's height and hairline on the way. Before, Now stood
  over nothing until the rows were drawn again (200ms in the shell, two
  seconds and a fetch online), then went in one frame, and every row under
  it jumped. It is CSS alone, by the rows still standing
  (`phone-sheets.css`), so a row put back brings its heading back, and the
  redraw that follows finds everything where it goes.
- **Two columns down a list**: the headings' icons and the unread dots
  centred in one, the headings' words and the rows' in the other. The dot
  stood 10px left of the bell, in the same blue, and a sender 12px left of
  "Now". The rows moved and not the headings, whose icon stands at the
  title's own edge; it costs a row 12px of its width.
- **A heading's icon is centred on its capitals**, 1px up from the line's
  middle, and the bell 2px, whose drawing is low in its box.

### What is whose

Settled with `pwa-assessment`, 2026-12-14. The online list (`list.html`
at `/`) keeps its markup and its two-line rows until the shell draws the
phone's list: it takes the new type and colour, and none of the list's
new shapes (large title, scrolled title, floating bottom controls, Now's
cards, snippet). Those are the shell's stylesheet's. Since 2026-12-22
all of them are the online lists' too, in `phone-sheets.css` ("Ruled").

### The tokens

`web/static/phone-tokens.css`, linked by the phone's page after `app.css`
and by the shell at its own hashed URL. Declarations only: no `@import`,
no `url()` (the shell's policy is `style-src 'self'` and its worker hashes
the file). Its selector is `:root[data-phone]`, so the phone's `<html>`
carries `data-phone` as its `<body>` does (the desk's bytes don't change:
the attribute is under `{{if .Phone}}`). The root and not the body,
because `app.css` derives `--muted`, `--border`, `--bar`, `--raised` and
`--accent-hot` on `:root` from `--bg` and `--fg`, and `frameTheme`
(app.js) reads `--bg`, `--fg` and `--accent` off the root for a themed
mail body. The file sets every one of those rungs itself, in plain
values.

Colour, light then dark. `--bg`, `--fg`, `--accent` and `--card` stay
`#rrggbb`: the mail frame takes them.

| Token | Light | Dark | Is |
|---|---|---|---|
| `--bg` | `#ffffff` | `#000000` | the page |
| `--fg` | `#000000` | `#ffffff` | label |
| `--accent` | `#2a6a96` | `#86aecb` | petit bleu: tinted controls, dots, the bell |
| `--l2` | `rgb(60 60 67 / 0.6)` | `rgb(235 235 245 / 0.6)` | secondary label; `--muted` is this |
| `--l3` | `rgb(60 60 67 / 0.3)` | `rgb(235 235 245 / 0.3)` | tertiary: chevrons, the grabber |
| `--sep` | `rgb(60 60 67 / 0.29)` | `rgb(84 84 88 / 0.65)` | hairlines; `--border` is this |
| `--fill` | `rgb(120 120 128 / 0.12)` | `rgb(120 120 128 / 0.24)` | chips, fields, pressed controls |
| `--selection` | `#e5e5ea` | `#2c2c2e` | a pressed row |
| `--group` | `#f2f2f7` | `#000000` | behind a thread's cards |
| `--card` | `#ffffff` | `#1c1c1e` | a message; `--raised` is this |
| `--sheet` | `#f2f2f7` | `#1c1c1e` | a sheet, an alert |
| `--cell` | `#ffffff` | `#2c2c2e` | a row in a sheet, a choice in an alert |
| `--red` | `#ff3b30` | `#ff453a` | Trash, Spam; `--accent-hot` is this |
| `--orange` | `#ff9500` | `#ff9f0a` | a star |
| `--glass` | `rgb(255 255 255 / 0.8)` | `rgb(54 54 58 / 0.78)` | a floating control's tint |
| `--glass-edge` | `rgb(0 0 0 / 0.07)` | `rgb(255 255 255 / 0.14)` | its edge |

`--bar` is `--bg`. `--font` and `--prose` are the system font
(`-apple-system, system-ui, sans-serif`), so every rule of the desk's
that names them is in it on the phone; `--mono` is
`ui-monospace, Menlo, monospace`, for a command.

Type follows Text Size by the root: `font-size: 17px`, then under
`@supports (font: -apple-system-body)` the root's `font` is
`-apple-system-body`, which WebKit sizes by the setting (17px at the
default, 14 to 23 across the ordinary sizes, to 53 at the accessibility
ones) and other engines ignore. Nothing else sets a size on the root.
Each text size is a token in rem with a floor and a cap, so the layout
holds at the accessibility sizes and nothing is drawn under 11px:

| Token | At default | Value | Line height |
|---|---|---|---|
| `--t-large` | 34 | `clamp(31px, 2rem, 40px)` | 1.21 |
| `--t-title2` | 22 | `clamp(19px, 1.2941rem, 28px)` | 1.27 |
| `--t-title3` | 20 | `clamp(17px, 1.1765rem, 26px)` | 1.25 |
| `--t-body` | 17 | `clamp(14px, 1rem, 23px)` | 1.29 |
| `--t-sub` | 15 | `clamp(12px, 0.8824rem, 21px)` | 1.33 |
| `--t-foot` | 13 | `clamp(11px, 0.7647rem, 19px)` | 1.38 |

A field that takes typing is `max(16px, var(--t-body))`: under 16px iOS
zooms the page on focus. Controls keep their sizes in px (44px to touch,
the strip's height, an icon's box); text inside them wraps or is cut, it
doesn't push them.

Shapes the shell shares are tokens too: `--r-card: 20px`, `--r-sheet:
34px`, `--r-cell: 20px`, `--r-chip: 12px`, `--float: max(env(safe-area-inset-bottom) - 10px, 12px)`
(a floating control's distance from the bottom), `--blur: blur(24px)
saturate(180%)`, `--float-shadow` (a floating control's shadow and
edge), `--lead` (the strip under a list's title: "Ruled",
2026-12-31).

### The thread, the sheets, the toast, the dialogs

As "What was chosen" says and the mock stylesheets draw, folded into
`app.css`'s phone block as rules of its own: no `html body[data-phone]`
prefix, no `!important`, sizes from the tokens. Where the stylesheets
disagree with each other the last one layered wins (`notices.css` over
`now.css` over `native.css` over `type.css`), and this text over all.
What the stylesheets leave open:

- **The monogram** is markup, under `{{if $.Phone}}` in `thread.html`: a
  span the server fills with the sender's initials (the first letters of
  the first two words of the name shown, upper-cased; the address's
  first letter when there is no name; never empty). Decoration,
  `aria-hidden`.
- **A sender with no name** shows its address as the name on the phone,
  where the address isn't otherwise drawn.
- **The level** isn't drawn under the subject (its chip came off,
  2026-12-23; "The strip, for the thumb"). The sheet's Attention item is
  in the accent.
- **A star** is `--orange` where it marks a starred thread or message
  (the list's row, a message's header); a sheet's Unstar draws its star
  filled, in ink. Trash and Spam are `--red` in a sheet, ink on the
  strip.
- **The band and the fades.** The status bar's band is opaque in the
  page's ground (`--group` on a thread). Above the strip the page fades
  into that ground. Under the band it fades over 12px and no more
  (Jordan, 2026-12-30: a fade as deep as Back hid the top of the mail).
- **A bottom sheet's Cancel** isn't drawn; it stays in the markup for
  VoiceOver and a keyboard, hidden as `.sr-only` is. Search's Cancel is
  drawn.
- **A sheet drags down** (the owner's ruling, 2026-12-19: the grabber
  promised it). A finger down a bottom sheet takes it along; let go past
  40% of its height, or flicked down (past 64px at 0.5px a ms, the row
  swipe's numbers), it slides off and closes, else it springs back. A
  tap on the backdrop slides it off the same way; a pick, Esc and a
  key's Cancel still close at once. It is touch.js `armed` (`Drag`, the
  pure half), by touch events: WebKit hands a pointer to the scroll with
  a pointercancel, and only a touchmove's `preventDefault` keeps it. A
  sheet whose content scrolls gives the finger to its scroll when it
  isn't at its top or the finger goes up first, as iOS's. Only down
  drags: a finger that leaves the slop sideways or up is nothing, and
  no lift that moved past it picks an item. The backdrop dims as it was
  while the finger drags and fades as the sheet leaves; the transform
  is the one style set, so the shell's harness pins no second one.
  Under Reduce Motion the sheet still follows the finger and closes or
  rests at once.
- **A bottom sheet slides up as it opens** (the owner's ruling,
  2027-01-01: it slid off but appeared at once), over the closing's 250ms
  and curve, the backdrop fading in with it. It is CSS alone
  (`@starting-style`), so an engine without it, and Reduce Motion, open
  the sheet at once. Search still does: its field takes the focus and the
  keyboard as it opens.
- **The sheet, the toast and the chooser** each keep their rules in one
  contiguous block that selects on the component's own names
  (`dialog.sheet`, `#status`, `dialog#attn`), not on what `base.html`
  puts around them: the shell's list needs the three at its step 3, and
  they move to a second shared file then.
- **The cursor** comes off the phone in app.js: the phone's list never
  gets `cursored` and draws no `.cursor`, so no rule has to fight the
  desk's `!important`. The selection stays as state (a held row's sheet
  acts on it). `/` on a hardware keyboard still opens search.
- **The other dialogs** (sync details, the viewer) take the alert's
  ground and radius and are otherwise as they are, but for the viewer's
  controls (2026-12-22): Close, Previous, Next and Share, under the stage.
  Every attachment opens in it on the phone, and pneu starts no download
  there: in a Home Screen app a download replaces the page with iOS's own
  file page, which has no way back (webkit.org/b/236943, Apple's, open
  since iOS 15). What has no preview, a PDF included, is its name and
  Share (`data-view="file"`), which gives the fetched file to the share
  sheet (viewer.js `sharer`). Nor does it open a tab: whether one has the
  app's cookie isn't known.

### Reduce Transparency

WebKit doesn't report it: `prefers-reduced-transparency` is in Chromium
and Firefox, not Safari (webkit.org/b/175497, open). The floating
controls go solid (`--glass` a cell's colour and `--blur: none`, both in
the tokens file, so a control only ever names the two tokens) under `(prefers-reduced-transparency: reduce)`, for the day WebKit
does, and under `(prefers-contrast: more)`, which is iOS's Increase
Contrast and which WebKit does report. On today's iPhone only the
second does anything.

### Page transitions

Cross-document view transitions, on the phone only; the desk's
(`tube-cap`) are untouched. `app.css` already opts every page in and
turns navigation transitions off under Reduce Motion.

- tube.js's `pageswap` and `pagereveal` handlers skip any transition
  that isn't the tube's own, a thread's included. On the phone's page
  (the root's `data-phone`, there before any script runs) both return
  at once and leave the transition to touch.js; on the desk they are as
  they were.
- `main` is the page's part (`view-transition-name: page`, under
  `data-phone`, and only where the page has one `main`: the split has
  two). The bar, the strip and the toast are each a part of their own
  (`bar`, `strip`, `toast`) that doesn't move: the old one is gone at
  once and the new one shown at once, its group above the page's
  (`z-index`), so a page sliding in or out never passes over them.
- The type is set by the page being revealed, in a `pagereveal` listener
  touch.js registers from the head (a deferred script can run after the
  first frame), from two records in sessionStorage, each read as data
  and checked. The handoff is copied as the head is parsed, before
  app.js can run and `claimOpened` take it; a later reveal (a restore
  from the back-forward cache) reads the tab as it is then.
  - **push**: the page revealed is a thread (`tri.threadPath` of its
    path, below; the body isn't parsed yet) and the list's tap, or an
    advance to the next thread, left its handoff for exactly this path
    within `tri.FROM_MS`.
  - **pop**: the page revealed is a list, a thread that hid within the
    last 5 seconds named this list's URL as the one it was opened from,
    and the reveal came by a traversal: a document's first reveal only
    when its navigation's type is `back_forward` (an engine that doesn't
    say is not one), a later reveal always. A thread writes that record
    (`{at, list}`) on `pagehide`; a thread with no list writes none. The
    same list opened anew (a key, a link, the views) has no type.
  - **switch** (2026-12-29): the page revealed is a list, not come to
    by a traversal, and a tap on another list left a note naming exactly
    this URL within `tri.FROM_MS` (`touch.viewNote`, `{at, view}` in
    `pneu:from`: the capsule's half, a view in the sheet, a search, More
    in the inbox; only a list leaves one, never for the view it is on).
    `start` takes the note out of the tab as the page is parsed, so a
    reload or a restore finds none, and a shell that stayed takes its
    own back as it does a thread's handoff.
  - Anything else (a forward traversal, a view opened from a thread, a
    list opened anew, a reload) has no type and the listener skips the
    transition (`skipTransition`, where the engine has it). Every
    reveal removes the pop record.
- `push`: the old page moves a third to the left and dims, the new one
  comes in from the right edge. `pop` is the reverse. 350ms,
  `cubic-bezier(0.32, 0.72, 0, 1)`. The thread's image has the thread's
  ground (`--group`) behind it, so the list doesn't show between its
  cards; a pushed page is always a thread, and so is a popped one.
- `switch`: the old page fades out and the new one in where it was,
  200ms, nothing moving. The views are peers reached from one sheet, so
  none is pushed over another; a slide is depth, and a sideways one
  would promise a swipe between views that a row's swipe already owns.
  (Dragging the controls between them was tried: below.)
  The fade waits while the root has `data-loading` (the shell's, set in
  its head and taken off once its store has answered, or a second is
  up): both pictures are paused, the old one whole and the new one not
  yet shown, and the old bar and controls stay with it, so the list
  that comes is whole in its first frame and never an empty page that
  fills. Only a transition can hold the page left that long: an engine
  that gives none, and Reduce Motion, cut to the unpainted list as
  before.
- **The heading and the mark** (Jordan, 2026-12-30, "Roll" and "Morph"
  of the mockups). On a switch the heading left becomes the one that
  comes: its letters lift out as the new ones rise in, from the left,
  280ms each and 40ms apart. Between two empty lists the mark's lines
  bend into the next one's, 520ms: Later's is its clock and Noise's its
  muted bell, off the icon set (list.html `data-ico`), and every other
  list's is pneu's. Into a list with rows the mark fades.
  - touch.js does it (`swap`, `turn`, `settle`). On `pageswap` the page
    left adds its heading and whether its list is empty to its note
    (`noteFrom`: one of `HEADS`, fixed words, never a query or anything
    of mail) and names both as parts of the transition (`title`, `mark`,
    under the root's `data-switch`). The page that comes lays the old
    letters and lines over its own before its first frame, holds them
    while `data-loading` does, and takes everything off at the end.
  - The new pictures are live, so what moves is the page's own elements,
    and it goes on after the page's 200ms fade has ended.
  - The first frame waits for `#icons` (`rel="expect"`), the last of what
    `turn` reads. An engine without it may draw a frame sooner, and the
    mark then fades, as it does where anything else is missing.
  - A list left scrolled has no whole heading to leave: it fades.
- The slide stays level. The browser moves the page's group from where
  the old `main` was to where the new one is, and a scrolled list's
  `main` starts far above the viewport. touch.js reads the distance
  between the two off the group's own keyframes (`pageDy`), holds the
  group where the new `main` is and puts the old image back by that
  distance (`--page-dy`). Keyframes that don't say (fewer than two, or
  an end without a transform, or one that doesn't parse) are "can't
  tell", never zero: the transition is skipped, and the group is
  cancelled only on a distance read.
- An edge swipe is iOS's own animation; WebKit drops the author's for it
  (seen from Safari 18.4). If the phone shows both, pop is dropped.
  Whether the transition's layer covers the floating controls while it
  runs is for the phone to show.

### Archive opens the next thread

On the phone, Archive, Trash and Spam from a thread open the next
thread of the list it was opened from, and the list after the last.

- **Next** is the row under this thread's in the list as it was drawn
  when the row was tapped. The list's tap already leaves `{list, thread,
  at}` for the thread to claim (`FROM_KEY`, `claimOpened`); on the phone
  it also leaves `next`: the thread paths of the rows under the tapped
  one, in order, 50 at most. `claimOpened` keeps `next` in
  `history.state` beside `fromList`, so a reload of the thread keeps
  both, as it keeps `fromList` today.
- Every path is checked where it is written and again where it is used,
  by `tri.threadPath`: the value itself when it is exactly a thread
  path as the server makes one (the grammar phone-worker.js holds a
  notification's path to), else null. On the phone a row's own path
  passes it before the tap stores or opens anything (a row whose path
  fails opens nothing and says so), and only a page whose own path
  passes it claims a tap's note. A page never navigates to, asks for or
  stores a string that fails it.
- **Not eligible** (no list this entry was opened from, no next path, or
  nothing to undo): the way back to the list. With the undo entry kept
  in the tab (read back) and the toast kept for the list, `leave()` to
  the list, the toast handed over with its Undo; when the tab won't keep
  the one or the other, the thread stays open with its Undo on the page
  and Back is the way on. An Undo is never handed to a page that can't
  find its entry.
- **Eligible**, after the write has succeeded: the toast is said at
  once on this page, Undo and all (the toast the thread would say
  staying), so there is never a moment with nothing shown. While the
  page is advancing, `phoneReload` holds off as it does for a hold, and
  the strip's writes are refused without a word (the toast stays).
- The next paths are asked for in turn by a HEAD, `NEXT_TRIES` at most,
  in one budget of 2 seconds for all of them (each asks with what is
  left). A thread merged or deleted since answers 404 (a bare page,
  which in a Home Screen app has no way back but the edge) and the one
  after it is asked. Before each ask, an entry undone since or a page
  that no longer shows the thread ends the advance where it is.
- At the moment a 200 arrives, at once and with nothing awaited
  (`tri.advanceStep` decides, the first that fails acting):
  1. the write's undo entry still stands (the page's own entries drop it
     the moment an Undo takes it): if not, nothing more is said or done,
     and the Undo's own toast stands;
  2. the page still shows the thread written, narrow: if not, the same;
  3. no finger is down anywhere on the page, and no sheet, search or
     dialog is open (`touchHolds`): if one is, the thread stays, its
     toast and Undo on it;
  4. the page is visible: if it is hidden, the way back to the list,
     never the next thread: opening a thread reads it, and nothing is
     read while the app is in the background;
  5. three writes to sessionStorage all take, each read back: the undo
     entry, the toast for the next page with what is left of its Undo's
     time, and a new handoff for the next thread (the same list, the
     rest of `next`). If any doesn't, whichever of the toast and the
     handoff was written is removed and the thread stays as in 3.
  Then `location.replace(next)`, so the entry under it is still the list
  and Back, the edge swipe and `history.back()` behave as before. If it
  throws, the toast and handoff are removed and the thread stays as in
  3. A page still here 1 second after the replace was asked for removes
  the handoff it wrote (the navigation didn't happen, and a later visit
  to that path mustn't claim it) and ends the advance.
- No next thread answering 200 within the budget, a 200 late by the
  clock included: the way back to the list, after checks 1 to 3. An
  advance takes a held page nowhere, to the list no more than to a
  thread.
- A finger is down from its `pointerdown` to its `pointerup` or
  `pointercancel` (touch pointers only); a tap's click comes after its
  lift, so nothing a tap does is held by its own finger. A first finger
  down starts the count afresh, and a page hidden, left or blurred lets
  every finger go.
- A thread that left the list since it was drawn (archived at the desk
  a minute ago) but still exists is still next: it opens, and is read,
  as a tap on its stale row would have done.
- **Undo** on the next thread's toast takes back its own entry by id, as
  now. The thread returns to its list; the page stays where it is.
- A thread opened from a notification or a link has no next: the list,
  as today. The desk and the split don't change.

### The strip, for the thumb

The owner's ruling, 2026-12-19. He holds a 13 mini in his left hand:
the bottom-left corner is cramped for that thumb and right of the middle
is easy, and seven controls across the strip were 47pt each. Trash,
second from the left, was the one he reached for and missed.

- **Four, in one order on every thread**: More, Archive, Trash, Reply,
  left to right, about 83pt each. More, the one least used, takes the
  cramped corner. They never trade places, whatever the mail: a thumb
  learns places, and a strip that reordered itself by a guess would
  make every misjudged mail a wrong tap. With the order fixed, a
  misjudgement costs only a mark in the wrong place. Reply's place is
  Reply All's where there is anyone else to reach
  (docs/phone-compose.md, 9).
- **The mark** is a filled circle (`--fill`, 44px) behind the icon of
  whichever of Archive and Trash this mail usually gets. Only the mark
  moves. The server says which, as fixed words from attention's enums
  (read.go `usualOf`, `data-usual` on the phone's `main.thread` alone):
  nothing for a thread with no inbox message, since there is nothing to
  file; Archive on an account attention doesn't sort; Trash only when
  every inbox message has a verdict whose kind is transactional,
  notification, bulk or noise, or that is at never whatever its kind (a
  rule or a correction to Noise says nobody needs it, and a rule's
  verdict often has no kind); Archive for anything else (a person's, an
  unjudged one, one with no kind), because Archive loses nothing. The
  page has the last word on one thing: a starred thread is one he keeps,
  so its mark is Archive (touch.js `usual`), drawn again as the star
  changes. Where Archive or Trash is hidden (a thread opened from Trash
  or Spam), it carries no mark. Decoration only: nothing a screen
  reader hears changes.
- **More** holds what left the strip: Star or Unstar, Mark unread, Spam
  where the list it came from allows it, and Attention… with the
  thread's level as its icon while the account is sorted. The sheet
  reads the page as it opens, and its Star does what its item said on
  the messages the page showed then. The level chip under the subject
  came off on 2026-12-23: it did nothing, and Attention…'s icon and
  the chooser say the level. Who decided it isn't drawn on the phone
  (the chooser's words for it are in `.where`, hidden there). The desk
  keeps its mark.

Not built: a held press on Archive to star and archive at once; one
sheet joining attention, unsubscribe and spam.

### The swipe, by the mail

The owner's ruling, 2026-12-22. A level says when to look at a mail and
its kind says what becomes of it after, so one list holds both ends:
Today has a person's note, which is archived, beside a GitHub notice or
a shipping update, which is read and deleted. A swipe that always
archives is wrong for the second, and no rule by list or by level could
be right for both. The row says which.

- **One rule.** A swipe left is the row's sheet's Trash where the mail
  usually gets Trash, and its Archive anywhere else: `usualOf`, the rule
  behind the strip's mark and Later's Clear, unchanged. Trash only when
  every inbox message of the thread is machine mail by its verdict
  (transactional, notification, bulk, noise, or at Noise); Archive for a
  person's, an unjudged one, one of no kind, and on an account attention
  doesn't sort. Every verified GitHub mail is a notification, a person's
  review request at Now included: the mail points at GitHub, where the
  thing itself stays. A starred row is one he keeps, so Archive whatever
  the server said (touch.js `swipeAct`, over `usual`).
- **Where.** On the lists of inbox mail: the shell's inbox, and the
  online Inbox, Later and Noise. Starred, Sent, All and a search archive
  as before (their rows carry no word), and Trash and Spam have no swipe.
- **Why a gesture may guess where the strip may not.** The strip's four
  never trade places, because a control that moved by a guess would make
  a misjudged mail a wrong tap. A swipe has one place, so here the guess
  changes what the gesture does, and three things bound that. The row
  says what it will do before it does it: Archive on the accent, Trash on
  `--red` with the trash icon, from the first pixel, and nothing happens
  short of the limit. The guess errs one way: one doubtful message makes
  it Archive, which loses nothing. And a wrong Trash is the toast's Undo,
  and after that Gmail's Trash for 30 days.
- **What is shown is what is done.** Which of the two is asked once, as
  the swipe begins, and the lift does that one: a row redrawn or a star
  changed under the finger changes nothing.
- **Only a row the page is sure of is trashed.** The star decides, and a
  page can be behind on it: online a star is drawn when its write
  answers, so a row with a star, a read or an Undo asked for and not yet
  answered swipes to Archive until it is (app.js `stirring`). The shell
  draws its own writes as marks over the server's bytes, and an Undo
  gives a star back to a thread whose bytes were adopted without it with
  no mark to say so; so there a row a write or an Undo was asked of
  since its bytes came swipes to Archive until the next bytes are adopted
  (shell-act.js `stirred`, the page's `unsettled`). Both are by thread,
  so clearing one notice after another stays Trash. The Codex review
  found both: a pending Star and an Undo could each trash a starred
  thread.
- **The other one** of Archive and Trash is the held row's sheet, as
  before. Two directions with two fixed meanings would need no guess, and
  were turned down: a choice at every row, where he asked for one easy default per mail, and
  a swipe right begins where iOS's back does. (Right is Spam on Noise
  since 2026-12-31, below: a third act, not this choice.)
- **Right is one step out.** The owner, 2026-12-31, once Spam on Noise had
  shown him that what the desk does by a key the phone should do by a
  motion. The views run Inbox, Later, Noise, and right sends a row one
  further: Inbox's (Now's too) to Later, Later's to Noise, Noise's to
  Spam. Left is done with it, right is it matters less. It is the
  chooser's "just this thread" (`POST /attention`), with its Undo, and
  never a rule about the sender, which stays the chooser's to ask. Only on
  a sorted row; Starred, Sent, All, Trash, Spam and a search have none.
  touch.js `swipeRight` says which. The ground is a middle grey, half ink
  and half page, so the accent stays Archive's and ink Spam's. As Spam's,
  by 40% of the width and never by a flick. This widens "Only on Noise"
  below for these two alone: neither says anything to Gmail.
- **Right is Spam, on Noise.** The owner's ruling, 2026-12-31: he
  clears Noise by the swipe left and often wants its mail marked as spam
  too. Spam is the sheet's own, `+spam -inbox -trash`, and never Trash as
  well: lieer allows only one of the three, and Gmail deletes both after
  30 days. Left stays the one easy default; right is an extra and asks for
  no choice. Only on Noise, where a slip costs
  least: elsewhere it could mark a person as spam. It takes the row at 40%
  of its width and never by a flick, since a wrong Spam teaches Gmail
  about the sender and an Undo may not unteach it. The ground is ink
  (`--fg`), so it is never taken for Trash's red. Which way a swipe goes
  is decided as it begins. A press within 24px of the edge is still never
  a swipe, which is what keeps it from iOS's back: the owner tried it on
  his iPhone the same day, and it stays.
- **The word's way.** The server says it as one of `usualOf`'s fixed
  words: `data-usual` on the phone's Inbox rows (Later's and Noise's had
  it for the sweep; the desk's Inbox is the bytes it was), and `usual` on
  each row of the snapshot, `""` on an unsorted account's and on a row
  with no ids of its own, which is heavy and can't be acted on. The snapshot
  is still version 1 with exact keys, so a shell and a server of
  different builds refuse each other's rows until the shell's worker
  brings the new one, at the next launch: the copy from before is erased
  as one that doesn't read, and fetched again.
- **VoiceOver** hears no difference: the row's Actions button opens the
  same sheet.

### Dragging the controls, tried

2026-12-31, tried on the owner's iPhone and taken out the same day
(b7bd66f, 3b9f446): the floating controls dragged sideways went between
Inbox, Later and Noise, a strip of the names over them going with the
finger. At 80px it was hard to begin. At 48px, or a flick, from anywhere
along the foot, it was still awkward: the foot is a hard place for the
thumb of the hand that holds the phone, and too short a run for the other
hand's finger. A swipe across the page is the rows' (Archive or Trash,
and one step out), and isn't given up for changing lists.

### The empty mark turns

The owner's idea, 2026-12-31, after the controls' drag: an easter egg, the
big mark of an empty list turned by its stem. Tried first as a page of its
own on his iPhone, where a dial in the corner with stops that pulled at the
finger was jumpy and no better than a tap; big, in the middle and free, it
was worth keeping.

- **What it does.** On an empty Inbox, Later or Noise, a finger anywhere on
  the mark turns it. Each third of a turn is a list, clockwise the next one
  and back the one before; past half way the page's heading rolls to that
  list's name and the mark's lines bend into that list's own mark. Let go,
  it is pulled into the nearest and, once at rest there, opens that list.
- **How it moves.** Each list is a groove (touch.js `Dial`). Held, the mark
  is kept back on the way out of one and hurried into the next. Let go, a
  rubber band has it: hardest from between two, a little past, and back, in
  about 0.4s; a flick runs over grooves until one catches it. It is seen at
  rest for 0.1s, and only then does the page go. Before this it followed
  the finger exactly and ran home on a spring with no overshoot, and then
  left while it still turned, which the owner found was quick but never
  landed: "pulled into a groove, not quickly exit before finishing its
  rotation".
- **How it looks.** The names stood around the mark at first ("sort of
  boring"). Of the heading alone, small icons, echoes behind a fast turn and
  the bend, tried on the page of its own, he took the bend. Which line
  becomes which is set by hand (`DIAL_MATES`), or the p's bowl and the bell
  tangle; most of the bend is about half way, so it is nearly always one
  mark or the other.
- **The change of page.** The page left already shows the next one's heading
  and mark, and its note says so, so neither changes again: the mark stays
  where the list is empty and fades where it has rows. With Reduce Motion
  the mark follows the finger and lands at once, and the heading changes
  with no roll.
- **Nothing says so.** No hint, and VoiceOver isn't told: every view is in
  the sheet. It is only there with no mail, so it is never the way to a
  list, only a pleasant one.
- **What it shares.** A pull to sync begins anywhere but on the mark, which
  has the finger to itself (`.dial`, 250px round). It goes the way a tap on
  the view goes, so in the shell with no connection it says so, and the
  page is as it was after 1.5s. The other lists, whose empty mark is
  the p too, aren't on the way round and have none; nor has a phone with
  attention off.

### Unwrapping plain text

On the phone, a text/plain body that was hard-wrapped at a column is
joined back into paragraphs, so it wraps at the phone's width. In Go
(`textbody.go`), on the lines `plainLines` makes, before `linkify`:
every byte still goes through `html.EscapeString` and nothing new
becomes `template.HTML`. The desk's output doesn't change, and
`RenderText` keeps its signature and its behaviour.

- **Which bodies.** Only a message's own top-level text body, where
  mail.go knows whether it is format=flowed, and only when it isn't: the
  option goes from `messageView` through `analyzeFold` to that one
  `renderText` call, and is set only for the phone's page. The format is
  known only when the file's header was read to its end without error
  and holds no Content-Type field, or exactly one that is valid,
  nonempty and text/plain (`flowedParams`); a header cut short, a
  malformed field anywhere in it, an empty Content-Type or two of them
  leave it unknown. An inline text part, a forwarded message's text and
  a body whose format isn't known are left as they are.
- **Lengths** are counted in characters, trailing whitespace left out.
- **The column** W is the longest unquoted line above the fold of at
  most 80 characters, leaving out a line that holds a URL and one with
  no letter or digit (a rule). Nothing is unwrapped unless W is at least
  60.
- **A full line** is an unquoted line at least W - 25 long that the next
  line's first word wouldn't have fitted on (its length, a space and
  that word are longer than W). The word ends at the first Unicode
  white space.
- **A paragraph is unwrapped whole or not at all.** A paragraph is a run
  of unquoted lines that aren't blank, blank as `textPick` in actions.js
  reads it (JavaScript's white space, U+FEFF included). It is joined,
  each line to the next with one space, only if it has at least two
  lines, none longer than 80, every line but its last is full, and no
  line in it is one of these: it starts with whitespace, a list marker
  (`-`, `*`, `+`, `•`, Unicode decimal digits then `.` or `)`), `|`,
  `>` or a reply header's name (`From:`, `Sent:`, `To:`, `Cc:`, `Bcc:`,
  `Subject:`, `Date:`, `Reply-To:`, as mail programs write them); it has
  a tab inside it, or a run of two spaces or more other than exactly
  two after `.`, `!` or `?` and before a letter (a typist's sentence
  spacing; `Name:  value` keeps its line); it has no letter or digit; it
  holds a URL, looked for in the line as `linkify` will see it (the
  app's pick of a message's link reads the words on a link's own line,
  actions.js `textPick`, so a link's line is never changed). Nor is a
  paragraph joined when the next line that isn't blank is an unquoted
  bare link, whose words `textPick` takes from the line above it. So an
  address, a list, verse, code, a table, a reply's headers and a
  sign-off run on under a paragraph keep their lines: one short line in
  the middle leaves the paragraph alone.
- Nothing from the signature delimiter on is joined (`--`, its trailing
  space stripped, so a delimiter that lost it still counts), and no
  quoted line.
- **The fold** (`foldStart`) is found on the lines as they came, and
  nothing from it on is joined: only the part before it is unwrapped,
  and the fold's index is that part's new length.
- A plain-text body is set in the system font at `--t-body` on the
  phone, `pre-wrap` as now. An HTML mail is drawn as its sender set it:
  the frame's own default size (mailframe.js, 14px) doesn't follow Text
  Size. Not ruled; the frame's stylesheet isn't touched here.

Known to get wrong: a one-word sign-off directly under a full last line,
with no blank line between, joins onto that line, and a line broken after
a hyphen joins with a space, as "well- known".

### From the review

Codex, 2026-12-14, on the design before any code; twelve findings.
Taken: not advancing keeps today's stay-and-undo path and advancing
needs the undo entry stored (1); a next thread is checked before the
page goes to it (2); tube.js's handlers stand aside on the phone (3);
nothing advances under a hold or an open sheet (4); a link's line is
never joined (5); a paragraph is unwrapped whole or not at all, judged
on the lines as they came (6); only a body known not to be flowed (7);
a reload keeps `next`, said so (8); push and pop are matched to the
handoff and to the list a thread came from, everything else skipped
(9); the plain-text body takes the type tokens (10); a sender with no
name shows its address on the phone (11); the tokens' selector is an
exception written into docs/agents/phone.md with the build, and "byte
for byte" is `TestHarnessThreadPage`'s comparison, which leaves a
static file's pinned query out: an edit to app.css changes that query
on the desk's page as any edit does (12). Not taken: making the 404 a
thread answers on the phone a page with a way back (2, the race
between the HEAD and the navigation); it is the server's page and the
edge swipe still leaves it. Left open: whether HTML mail follows Text
Size (10).

### Build order

Each a fresh implementer with one brief, in a worktree, verified once.
A first; B and C on top of A, beside each other; D after both; E from
the start, beside A (it shares no file with it).

- **A. Tokens and type.** `phone-tokens.css`, the root's `data-phone`
  and the link, every existing phone rule moved to the tokens, the bar,
  the online list's retune, the cursor.
- **B. The thread.** Cards, the monogram, the level chip,
  Back, the strip, the band and the fades; a themed body checked on a
  card in both appearances.
- **C. Sheets, toast, dialogs.** Inset sheets, the toast, the chooser
  and unsubscribe as alerts, the other dialogs, Reduce Transparency.
- **D. Transitions and the next thread.**
- **E. Unwrapping plain text.**

A template or a served script changes in every piece, so each ends with
the harness pages regenerated and the hostile corpus in both engines.

## As built

2026-12-14, in one day, by session `ios-design`: six pieces, each a fresh
implementer with one brief, three Codex reviews after the build (the
unwrapping; the look; transitions and the next thread) and a fresh
implementer for each review's fixes. Not built: anything of the list's
(the large title, the scrolled title, the floating bottom controls, Now's
cards, the snippet, the empty inbox), which is the shell's;
swipe to archive and pull to sync, which waited on it by the owner's
ruling and are built there (docs/phone-local.md "As built: 3c").

What differs from "The build", and what the reviews changed:

- **The tokens** also name `--float-shadow`, and under Increase Contrast
  raise `--l2`, `--l3`, `--sep` and `--red` to iOS's own high-contrast
  values. At the default they are iOS's, as chosen: `--l2` on white is
  3.4:1 and the red 3.6:1, under the 4.5:1 a checker asks of body text.
- **The launch images** (launch.go) take the tokens' grounds, held to the
  file by `TestLaunchColours`. An icon already on a Home Screen keeps
  the image iOS read when it was added (docs/phone.md "As built:
  launch").
- **The online list** (until 2026-12-22, "Ruled") has the new type and
  colour and nothing else: two
  lines a row, weight for unread, read mail not dimmed, Now's senders
  in the accent. A hardware keyboard's selection is drawn while a key
  moves it (`keyed`), since `j` then `t` on an invisible row would trash
  unseen; a touch takes it off.
- **The thread.** Back's word is in the markup for a screen reader and
  not drawn. The monogram takes each word's first letter or digit and
  skips a word with none, skips invisible letters, and keeps an
  initial's combining marks (three at most). A card clips its body to
  its corners, and a frame in the card's colours keeps 12px under it so
  the corner can't cut the mail. A mail that declares colours sits
  inset on its sheet with a hairline. The floating Back, the grey ground and the fades key on the bar
  holding Back, so a list wide enough to open a thread beside itself
  keeps its bar.
- **Sheets and dialogs.** The current level in the chooser is filled in
  the accent with the page's ground as its text (white in light, black
  in dark: the dark accent is light). The toast places itself
  (`position: fixed`) and holds two lines beside an Undo that is always
  drawn. The search field has no ring: it holds the focus whenever its
  sheet is open, as on iOS. Unsubscribe isn't on the phone at all (no
  route), so its alert shape is unreachable until it is.
- **Transitions.** As written under "Page transitions". Whether WebKit
  reports the keyframes the vertical correction reads is not known: if
  it doesn't, every push and pop is a cut. WebKitGTK 2.54 without a GPU
  ends its web process when a page that opts into view transitions
  navigates within its origin, so the corpus's navigating cases opt
  their page out; that engine never showed a transition here.
- **The next thread.** As written under "Archive opens the next thread",
  after its review reshaped it: the toast at once, one 2-second budget
  for the asks, and the checks at the moment the page would go.
- **Unwrapping.** As written under "Unwrapping plain text".

Not taken from the reviews: a mark on the message Unread acts on (with
several messages open it is the one last touched, and nothing shows
which, since the card has no rail; the owner's to judge on the phone); a
focus ring on the search field; a second Codex pass on transitions and
the next thread (its first found no path around `tri.threadPath`).

Left open for the owner: whether HTML mail follows Text Size (the
frame's default is 14px and isn't touched), and everything under
"Verify on the device". The grabber drags since (above, "A sheet drags
down").

### The list, in the shell

The local inbox's shell now draws Inbox's first page from the copy it
keeps (docs/phone-local.md "As built: 2b"): the large title, the sync
line under it (nothing, its place kept, while the latest
check-in proved the rows within five minutes and they are saved, or
while rows proved that lately wait for their check's answer; whatever it
says shown only once it has been there 400ms; then
how long ago, said again each minute, while that check-in proved them; not
saved on this phone, for rows held in memory; saved copy from when,
with no connection or couldn't check, once the server's word is
another; checking; nothing saved), the small centred title in the navigation
row over the page, opaque once scrolled (since 2026-12-21 the large
title starts below that row: "Ruled"), rows of three parts with the unread dot in
the accent, the sender bold only when unread, and read mail not dimmed,
the star in `--orange` and the attachment mark by the date, Now as
cards (plain rows since 2026-12-31: "Ruled"), with a why-line when the
row has one (until 2026-12-31), Today a plain list under
its heading, Later and Noise in
one inset card (gone since docs/inbox.md "As built: 6B": Later's count
is the capsule's), an empty inbox as the mark alone, and "Erase this
phone's copy" at the foot with its inline ask (since 2026-12-21 the views
sheet's last row, and the foot gone: "Ruled"; under the rows, "More in the
inbox" while Inbox holds more). Every size, colour and
shape is a token. A held row opens the same sheet the online
list's does, with the same chooser and the same toast and Undo, from the
same files (docs/phone-local.md "As built: 3a"); a row an action takes
away closes its gap. A tap on a row slides to its thread, whose Back and
Archive come back to this list, and the floating controls are as drawn
above: the views button (since 6B the capsule, views and Later), the
search capsule and compose (Sync until 2026-12-20, "Ruled"), the page
fading out under them and the toast over them (docs/phone-local.md "As
built: 3b"). A swipe left on a row archives it: the row goes with the
finger over the accent, whose archive icon fills where letting go takes
the row (docs/phone-local.md "As built: 3c"); since 2026-12-22 it
trashes a row whose mail usually gets that, over red ("The swipe, by the
mail"). Pulled down past its top
the page draws the mark at the navigation row's right end (over the
title until 2026-12-21, "Ruled"), whole where the pull is a Sync, the
shell's only one.

## Where it lands

- **The list** is drawn once, in the local inbox's shell
  (docs/phone-local.md "The row's fields"), not also in `app.css`. Its
  rows keep `list.html`'s names, so `native.css`'s list rules carry over,
  and its snapshot carries the snippet, the why on every sorted row and
  its own time. Since 2026-12-22 the online lists draw the same rows, from
  the same rules in `phone-sheets.css` ("Ruled").
- **The sheet, the toast and the chooser** are `phone-sheets.css`, which
  the phone's pages and the shell both link.
- **Everything else** is the phone's own: `app.css`'s phone block,
  `base.html`'s phone bar, sheets and icons, `thread.html`, `touch.js`,
  and `app.js` where it wires them.

## What the build has to respect

- docs/agents/phone.md, whole. Markup under `{{if .Phone}}`, rules under
  `body[data-phone]`, the desk's pages byte for byte
  (`TestHarnessThreadPage`), icons from the one set in `phone-icons`,
  each control calling the function its key calls.
- A template, a served script or a policy changing means the hostile
  corpus in both engines.
- The app page's CSP is not touched. Nothing here needs it.
- The mail frame takes its colours from strictly validated `#rrggbb`
  values off our stylesheet, and a card's own background through
  `surfaceHex` (app.js). The mock-ups' tokens are plain hex for that
  reason; keep them so, and check a themed body on the new cards.
- The cursor is hidden in the mock-ups against an `!important` rule
  (`ol.cursored > .row.selected`). The build takes the cursor off the
  phone properly; a hardware keyboard's `/` still opens search.
- The floating controls are a blur and a tint, not iOS 26's glass. Search
  still drops from the top: a control fixed to the bottom doesn't follow
  the keyboard.

## Verify on the device

Only the iPhone shows these. The look: the type and weights in the
system font, and the layout with Text Size turned up and down; the
floating Back and strip against the status bar and the home indicator,
and the blur's cost while a long mail scrolls under them; the fades in
both appearances; a sheet's corners against the screen's; the search
field with the keyboard up; the solid controls under Increase Contrast.
The behaviour: a push and a pop (a slide, or a cut if WebKit doesn't
report keyframes); the edge swipe back, which should be iOS's animation
alone; whether the bar, the strip and the toast hold still above a
sliding page; Archive opening the next thread, its Undo there, and Back
from it; a wrapped plain-text mail reading as paragraphs; a sheet
dragged down and let go, flicked, and dragged from an item, the views
sheet scrolled when Text Size makes it taller than the screen. The launch
image's ground, after the icon is deleted and added again. The swipe by
the mail: whether red against the accent is told apart at a glance in
both appearances and in daylight, and how often the row's guess is the
wrong one of the two.

## The toast folds (ruled 2027-01-01)

Jordan found the toast dull, and on the phone too wordy. It is now the
action's icon in a ring, one word and Undo, and 1.5s later it folds
toward its Undo into the ring alone: an arrow back whose tail is the time
left. The same on the desk, with `z` in the ring.

- **One drawing.** `web/static/toast.js` draws it for the desk, the
  phone's pages and the shell; app.js and shell-act.js say what it says
  and when it goes. Its icons are clones of the page's `phone-icon-set`
  (the ring is `undo-ring` in it), and its words go in as text.
- **Nothing new is kept.** Whether it is folded, and how much ring is
  left, come from the Undo's `until`, so a toast handed to the next page,
  or a page brought back, shows what it would have by then. The state is
  `data-folded` on `#status`; its class stays `show` or `show error`.
- **Folded it is still the button**: the whole of it, 48px on the phone
  and 36 on the desk, and named Undo.
- **The ring isn't Reply.** It turns counterclockwise, nearly closed, and
  its arrowhead comes only as it folds. Later's icon in it is the clock's
  hands alone.
- **A sweep fills the ring** a write at a time, or turns it when there is
  only one, then says its split for 4s and folds. Partly failed, it stays
  open.
- **The subject** is in the toast for a screen reader alone (`sr-only`).
- **Sending and sync** use the same ring (ruled 2027-01-01). Out, it
  turns: about Send's arrow with `Sending…`, or, on the desk, about
  pneu's mark alone; the phone's pull keeps the mark as its only motion,
  and its toast is only the answer. Done, it closes on a tick: `Sent`,
  `2 new`, `Updated`, `No new mail`, for 2.5s. Nothing there to press, so
  nothing folds. A failure has the alert in its ring and keeps its
  words. Undo for a send is PLAN.md, Later.
