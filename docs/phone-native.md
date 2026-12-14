# The phone, at home on iOS

Design, 2026-12-14. Chosen by the owner from mock-ups; nothing is built.
The running phone still looks as [the phone design](phone.md) left it, and
[its working rules](agents/phone.md) bind every change here. This changes
the phone's look and some of its touch behaviour. The desk doesn't change.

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
  iOS tints (Undo, the link chip's name, the tick on the current view),
  the unread dots, Now's bell and pneu's mark beside the sync line. No
  coloured grounds: the owner found a tinted card too much in light.
  Trash and Spam are iOS's red. A star is iOS's orange.
- **A list** opens with the view's name as a large title, the sync line
  under it with the mark, and gives way to a small centred title once
  scrolled. The band under the status bar stays opaque (docs/phone.md "The
  status bar and the safe areas").
- **Rows** are three lines: senders, count and date; the subject on one
  line; two lines of the message. The cursor isn't drawn.
- **Now is notices.** Each thread that wants you now is a card of its
  own, as a notification is, and carries a line saying why it is there
  (the kind and who decided, as Later and Noise say it). Today is a plain
  list under its own heading. Structure sets Now apart, not colour.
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
  address. The link chip is a button: the link's name, then where it
  goes, no key. The actions float in a capsule at the bottom. Search and
  Sync aren't on a thread.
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

## Where it lands

- **The list** is drawn once, in the local inbox's shell
  (docs/phone-local.md "The row's fields"), not also in `app.css`. Its
  rows keep `list.html`'s names, so `native.css`'s list rules carry over,
  and its snapshot carries the snippet, the why on every sorted row and
  its own time. Until that shell is the phone's list, `list.html` has no
  snippet and no why on a Now row; whether the online list is restyled in
  the meantime is to settle with that build.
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

Only the iPhone shows these: the type and weights in the system font; the
floating controls against the home indicator and under a scrolling list;
the blur's cost while scrolling; the small title's swap; the status bar's
band; the fades in both appearances; and every gesture above.
