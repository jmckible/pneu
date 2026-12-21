# Contacts: photos and the address book, from Google

Design, 2026-12-17; built 2026-12-18 (steps 1 to 6 of "Build order",
each reviewed after building, the rulings on each review written into
the sections they changed). What waits is the owner's trial ("Where it
stands", at the end). The
owner asked for sender photos on the phone, as Gmail and iOS Mail show
them, and ruled that reading them from Google is worth one more consent:
"think long term." This reopens two things: PLAN.md's "no contacts", and
the rule that pneu talks to Google only to learn when to sync (AGENTS.md
"Shape", docs/agents/push.md). "Changes to the contract" below says what
each one becomes.

## Why

The phone draws a grey monogram on every message (docs/phone-native.md,
"The monogram"), because pneu has no photo to draw. The photos people
recognise are their Google profile photos and the ones saved in Google
Contacts. Nothing else gives them without a cost pneu won't pay:

- **Gravatar or Libravatar** would send every sender's address, as an
  easily reversed hash, to a third party on every new sender: a record of
  who writes to you. The image proxy (docs/trackers.md) exists to stop
  exactly this kind of leak.
- **A contact store of pneu's own** would drift from the phone's and
  Gmail's, and needs an editor. Google Contacts already is the owner's
  address book, edited wherever he edits it.

So Google Contacts becomes pneu's address book, read-only: photos for the
phone, and saved contacts in the address suggestions. pneu never writes
a contact.

## Shape

```
Google Contacts ──people.googleapis.com (account's contacts token)──▶ server: contacts worker, per account
                                                                         │ every 6 h: full list
photo hosts ──GET ?sz=128 (no token)──▶ decode, re-encode ──▶ $XDG_CACHE_HOME/pneu/contacts/<account>/
                                                                  index.json, photos/<sha256>.jpg
                                                                         │
                       thread page ── DKIM-verified sender? ── <img src=/avatar/<account>/<sha256>>
                       /addresses ── saved contacts after sent recipients
```

## Decisions

### C1. The push project, a grant of its own per account

Contacts uses the push project's Desktop client (docs/push.md D1), with
the People API enabled there (console, once). `pneu push init` is
therefore a prerequisite; push being on for an account is not.

Each account gets a **contacts grant**, separate from its push mailbox
grant, with exactly these scopes:

`openid email https://www.googleapis.com/auth/contacts.readonly https://www.googleapis.com/auth/contacts.other.readonly`

- **Separate, not added to the mailbox grant.** Push checks each token's
  scope set exactly (D2), and that check is what keeps a grant from
  quietly carrying more than it should. Two grants keep both exact. Push
  and contacts also turn on and off independently. The owner's live
  trial confirms that two grants on one client refresh side by side.
- **Identity, at consent**: the ID token's `email` must be the account's
  configured address with `email_verified` true, and `iss`, `aud`,
  `exp` and the nonce are checked as the owner's are in D2. Its `sub` is
  stored. **On refresh**, an ID token in the answer must carry the stored
  `sub`, or the refresh is an error (`identity`); an answer with no ID
  token is accepted, since Google needn't send one.
- **Revocation**: Google revokes a user's grants for the whole project
  at once. Removing pneu at the permissions page ends that account's
  push and contacts together, and if the account is also push's owner,
  every mailbox's push. pneu never revokes; both `pneu account contacts
  --off` and `pneu account push --off` say this where they point to the
  page.
- **A Workspace account's admin** may need to trust the push client for
  the contacts scopes (Admin, Security, API controls), as for
  `gmail.metadata`. INSTALL.md says so.
- Contacts scopes are not on Google's restricted list; `gmail.metadata`,
  which push already holds, is.

### C2. State and the command

Contacts' grants live in a file of their own, `push/contacts.json`, not
in `state.json`. push's parser refuses a key it doesn't know, so a
`contacts` key there would stop an older pneu (a rollback by `pneu
update`) from loading push at all.

```json
{"version":1,"generation":3,"client":"<client id>",
 "accounts":{"personal":{"state":"on","address":"…","sub":"…","refresh":"…","granted":"…"}}}
```

- It follows `state.json`'s rules exactly: in the 0700 `push/` dir, 0600,
  `O_NOFOLLOW`, size-capped, parsed by token, written only by the CLI
  under `push.lock` (read, modify, generation+1, temp + fsync + rename +
  fsync dir), read only by the daemon.
- `client` must equal `state.json`'s; a file naming another client is
  refused whole.
- The daemon applies a generation on a new control command,
  `contacts-reload <gen> <hash>` (`ok` | `stale` | `mismatch`, workers
  cancelled and joined and caches deleted before `ok`; an apply that
  couldn't finish both within the reload's deadline answers an error,
  which the CLI reports as pending, and the next reload of that
  generation or the next start finishes it), and reports with
  `contacts-state <account>`. An older daemon refuses both commands. Turning contacts on
  then fails with "update pneu"; turning it off succeeds, since an older
  pneu runs no contacts and a newer one reads the file when it starts.
- **The daemon fails closed.** A `contacts.json` it refuses (another
  client, damaged, wrong permissions, no `state.json`, or with accounts
  on a `client.json` missing, damaged or another client's) means no contacts
  at all: every worker stops and every account's cache is deleted, as
  for an account turned off, and `contacts-state` answers `failing`
  until a file it accepts is applied. A missing file is plain off.
- **Generation 0 is the missing file.** `contacts-reload 0 <the SHA-256
  of no bytes>` makes the daemon reread a missing file and apply it
  whatever generation it held; only this command takes 0.
- **A load error names the file and one of four fixed reasons**, never
  the parser's text: a damaged key could otherwise be a refresh token.
  `state.json` is held to the same rule.
- **`pneu push init --replace`** is refused while any account has
  contacts on, as it already is while any has push on; once it runs, it
  rewrites `contacts.json` under `push.lock` with the new client and no
  accounts and reloads it, so no file names the old client. A contacts
  consent whose commit finds `client.json` changed since it began is
  refused. INSTALL.md's
  uninstall, which deletes the push project and its state, first turns
  contacts off on every account.

`pneu account contacts <name> [--reconsent | --off]` mirrors `pneu
account push`: from a client it runs on the server over SSH (remote verbs
`contacts`, `contacts-off`), with consent through the same relay. A
working stored grant is reused unless `--reconsent`.

**`--off`**, under `push.lock` throughout: the entry is removed, a new
generation written, then `contacts-reload`. The daemon owns the cache and
deletes it (C4), so the CLI deletes nothing and has nothing to retry. No
ack means "pending: the daemon applies it when it next answers or
starts", never "done"; with no daemon (the CLI holds `daemon.lock`) the
next start applies it. Turning contacts back on for the account before
the daemon has applied `--off` simply writes the next generation; the
daemon only ever acts on the file's latest one.

### C3. The sync

A worker per account that's `on`, in the server's daemon, beside push's.
It runs at start (after a jittered delay of up to a minute) and every six
hours:

1. List `people/me/connections` and `otherContacts`, both with
   `sources=READ_SOURCE_TYPE_CONTACT` **and** `READ_SOURCE_TYPE_PROFILE`
   (a profile is where most people's photo is), fields
   `names,emailAddresses,photos,metadata`, every page followed.
2. Build the new index. Every email address (parsed as exactly one
   mailbox by `net/mail`, a display name or quoting allowed, else
   dropped; keyed by the parsed address lowercased) maps to a name,
   whether it is **saved**, and a photo URL. Saved means a connection
   whose address comes from a `CONTACT` source; an address that only a
   profile or an other-contact names isn't saved. A photo is taken only
   with `default: false` (Google's lettered placeholder is never taken).
   Among several candidates, the order is fixed: a saved contact over
   anything else (an other contact, or a connection naming the address
   only from a profile), a field Google marks `metadata.primary` over one
   it doesn't, a `CONTACT` source's photo over a `PROFILE`'s (the owner
   chose it), then the smaller resource name. Among one person's photos,
   the same: primary first, then a `CONTACT` source's.
3. **Commit the list.** Write the index (temp + rename), swap it into
   memory. A failed list keeps the previous index whole; nothing is
   half-replaced. Photos come after, and never hold a list back.
4. Fetch photos (C4) for entries whose photo is missing or due.

A full pass every time, no sync tokens: a pass is a handful of requests
(up to 1,000 people a page), a sync token expires seven days after its
full sync anyway, and a full pass makes deletion free (an entry missing
from the pass is gone).

Bounds: 20,000 people a pass, both lists together and people with no
address counted; past that the pass stops, keeps the old index, and the
account's health is `too-many`. A person keeps their first 10 addresses
in Google's order: one contact with more shouldn't cost every photo. A list page
body is capped at 4 MiB (`internal/google` caps its other ops at 64 KiB;
this op gets its own cap, with `pageSize` lowered if measured pages need
it).

**At start**, the daemon loads each `on` account's index from disk only
if the index records the same address and `sub` as `contacts.json`;
otherwise it is deleted and the first pass rebuilds it.

### C4. Photos

- Requested at `?sz=128`: the phone's monogram is 40pt, 120px at 3x.
- Fetched through `internal/google`'s client, the boundary: https, no
  redirects, no environment proxy, no token (photo URLs are public), and
  only from a fixed list of photo hosts. The People API documents
  `lh3.googleusercontent.com` as its example, and the list starts as
  exactly that host. A URL on any other host is never fetched; it is
  counted under a closed label (`lhN.googleusercontent.com` rebuilt from
  its digits when the host has that shape, else `other`), so the owner's
  trial shows which hosts real URLs name without a URL reaching anything,
  and the list grows from that.
- Body capped at 256 KiB, `Content-Type` `image/jpeg` or `image/png`,
  decoded by the standard library, both sides at most 512 px, then
  re-encoded as JPEG. Re-encoding drops whatever the file carried besides
  pixels, so what pneu serves is pixels it drew.
- At most 4 downloads at once, every account's together, and 500 a
  pass, least recently tried first; the rest wait for the next pass. A
  photo that fails (refused, too large, won't decode, any status but
  200 and 404 or 410) leaves its entry with no photo and is tried again
  next pass, behind the ones not tried since. The cache is capped at
  64 MiB an account, a photo fetched again counting the file it
  replaces as freed; past it, that photo waits, the rest are still
  fetched, and health says `full`.
- **URLs aren't promised to be permanent**, by Google's docs. The index
  maps each URL to its file and when it was fetched; a changed URL is a
  new fetch, and a photo older than 30 days is fetched again (within the
  500). A 404 or 410 drops it, and that URL isn't asked again for 30
  days; a new URL for the same person is fetched at the next pass.
- Stored as `photos/<sha256 of the JPEG>.jpg` in
  `$XDG_CACHE_HOME/pneu/contacts/<account>/` (dir 0700, files 0600,
  `Lstat`, no symlink). A pass deletes files no entry names.
- **The daemon owns the cache.** At start and at each generation it
  applies, it deletes the cache directory of every account that isn't
  `on`, and drops that account's index from memory. Deleting the cache
  by hand costs one pass.

### C5. Serving: `/avatar/{account}/{hash}`

A table route: `GET /avatar/{account}/{hash}`, 64 hex digits,
`image/jpeg`, `Dest: image`, `Phone: true`, in `/img`'s class and with
its `CacheNoStore`: a photo stops being served the moment the account's
index stops naming it (contacts off, a contact removed), and no browser
cache keeps it. It answers only a hash the named account's current index
names, else 404, so a page can't probe the cache. The client daemon
proxies it like any table route.

The URL carries no address, so neither the page nor a log says whose
face it is.

### C6. Where a photo shows, and when it doesn't

- **The phone's thread cards.** The monogram's span keeps its initials
  and gains an `<img alt="">` over them when C7 says the message may
  have a photo: the message's own account's index first, then any other
  account's. If the image fails to load (a photo removed between the
  render and the request), the initials underneath show. Still
  decoration, `aria-hidden`.
- **No view-generation bump for photos.** A pass changes no list or
  thread (AGENTS.md: only a write that changes what they show bumps
  it); the next render picks the photo up.
- **The user's own messages** show the user's photo when they are the
  user's own sent mail: From exactly the account's own address and the
  `sent` tag (Gmail's SENT label, which only mail sent from the account
  carries). The stored sent copy has no DKIM signature, so C7 can't
  apply; the photo is the one the contacts indexes hold for the address
  (that account's first, then any other), with no check and no lookup,
  and the passes skip such mail. From one of the user's addresses
  without the label may be forged, and mail from the user's other
  account isn't this account's sent mail: both are checked as any
  sender is. Ruled ("Ruled", 5).
- **The desk** draws no avatars: its list and thread are keyboard-first
  and have none to replace. Ruled: no ("Ruled", 1).
- **The phone's list** belongs to the local inbox's shell
  (docs/phone-local.md); whether its rows carry photos is decided there.

### C7. A photo only for a sender whose signature verifies

A forged `From:` with a colleague's address would otherwise carry the
colleague's real face, which makes a phish more convincing than its
initials would. A message (the user's own sent mail aside, C6) gets a
photo only when its sender is **verified** as attention verifies one
(docs/attention.md, "Who sent it"), or by Workspace's default signature
(below):

- headers and DKIM signatures read from the message's files through
  `unsub.Open`, `unsub.ReadHeader` and `internal/unsub`'s verifier, the
  copies of a duplicate agreeing on headers and on signatures;
- From is exactly one mailbox, the address the card shows;
- a signature verifies, covers From, and its `d=` is aligned with From's
  domain: the domain itself or a parent no higher than its registrable
  domain, never a public suffix (docs/attention.md, "Who sent it"). The
  same rule as attention's, since a photo asks the same question: does
  the domain's owner stand behind this From line.

**Google Workspace's default signature counts too, for photos only.**
A Workspace domain with no DKIM key of its own has its mail signed by
Google as `d=<From's domain, each '.' a '-'>.<8 digits>.gappssmtp.com`
(`hollisfield.org` as `hollisfield-org.20260707.gappssmtp.com`), which Gmail
accepts for the sender's photo and attention's rule above doesn't. A
signature that verifies and covers From qualifies for a photo when its
`d=` is exactly that form for From's own domain (compared lowercased;
a parent's form, as alignment would allow above, never counts), and
only when From's domain is plain letters, digits and dots, no `-` in any
label: then the mapping is one-to-one and no other domain names the same
signer, where `a-b.c` and `a.b-c` would share `a-b-c`. Its key is looked
up under that `d=` at Google's `gappssmtp.com`, the one name this adds.
Attention's meaning of verified doesn't change
(`attention.VerifiedPhotoSender` is the photos' entry; `VerifiedSender`
stays attention's). Ruled ("Ruled", 4).

Gmail's `Authentication-Results` is not consulted, for the reason
docs/actions.md gives: nothing in the message proves Gmail wrote it, and
a message can reach a mailbox without passing Gmail's checks (the Gmail
API's `insert`). As attention accepts, DKIM authenticates a domain, so
on a shared domain any mailbox can wear a colleague's photo; the user's
own mail client trusts a From line no more than that.

**Verification never happens when a thread is opened.** It costs a DNS
lookup of `<selector>._domainkey.<From's domain>` (or its Workspace
signer's), and the selector is
the message's own: a sender running their own DNS would learn when the
message was first opened, the open tracking docs/trackers.md closes for
images. So, as images are prefetched, senders are verified when mail
arrives, never when it is read:

- **At arrival**: a pass of its own, kicked where the image prefetch is
  kicked after a sync lands, verifies new messages whose sender has a
  photo in some account's index. It is not part of the prefetch pass.
  **What makes a message new is when its file was written, never a tag
  change**: a pass takes a message only if its oldest file's mtime is
  after the moment the previous pass began, when it read the revision
  it listed to, less 15 minutes (in memory). The slack is because lieer
  dates a file by Gmail's internalDate, earlier than the pull, so mail
  Gmail received while the previous sync ran is still taken; a message
  an arrival pass has taken is never taken by one again (a set of the
  ids taken, dropped once their mtime falls out of the window, so a tag
  write inside it selects nothing). The slack never reaches before the
  start, the moment the start's backfill read its revision, so the
  first pass after start has none and a tag write on mail just older
  than the start selects nothing. Each account's first sync after start
  queues one backfill of that account after its arrival pass, so mail
  received while pneu was down, which that sync pulls with mtimes before
  the start, is checked within a sync; the trigger is a sync landing,
  never a user action. Changes since the last pass (spam and trash
  included) are only where it looks for candidates. A read, a star, an
  archive, a move out of spam, a label change pulled from Gmail: none
  rewrites the file, so none can select a message, across restarts too.
  A failed check gets at most three retries, from its own list, spent
  only by a lookup that ran; then it waits for the backfill.
- **Backfill**: when an account's index changes (a pass commits), at
  start and after each account's first sync since start, messages in
  the inbox and from the last 30 days, newest first,
  at most 2,000 an account, whose sender has a photo and no verdict yet,
  are verified in the background.
- **The verdict** is remembered by account, message id, the message's
  files and the sender's address (in memory, verdicts only, bounded to
  cover the backfill; a restart re-runs the backfill). An error isn't a
  verdict and is retried by the next pass, not by a render.
- **A render only reads verdicts.** No verdict yet means initials; the
  render never waits on a check and never starts one.

Lookups at most 4 at once, each bounded at 20 seconds, as before.

### C8. Names and suggestions

- **Suggestions** (`/addresses`) merge before they filter: every
  account's sent recipients (summed counts) and every account's saved
  contacts become one entry per address, then the query matches the
  merged entry, then ranking (sent count, then saved contacts never
  written to, alphabetically) and the cap. This also fixes the present
  code, which filters before it sums.
- **A saved contact's name** is used where the sent mail's header gave
  none, or for an address only saved contacts name. Where two accounts'
  saved contacts disagree, the first account in config order wins; a
  saved name never replaces a sent name with an empty one.
- **What goes to the page**: each suggestion is `displayAddr` of a name
  and an address that parsed as one mailbox (C3), so a name with a comma
  or quote is quoted and an address that isn't one mailbox never
  reaches the editable field.
- **Other contacts aren't suggested.** Google makes them from any
  interaction (Drive sharing among them), and the ones from mail are
  already sent recipients; the rest is noise in a To field.
- **Messages keep the name the sender's header gives.** Gmail shows your
  saved name instead; ruled not to, for now ("Ruled", 2).

### C9. Health and failure

Contacts' health is a closed enum per account: `off`, `starting` (no
pass has finished since start or since on), `ok`, `consent`
(`invalid_grant`), `identity` (C1), `api-disabled`, `too-many`, `full`,
`failing`. It goes where push's goes, through the same paths: the
account view and its change marker, the status writer, and the client
daemon's sanitizers for both, each of which takes only the enum. It
never feeds `sick`: mail works without photos.

Failures are `*google.Error{Op, Code}`; the build adds the People list
and photo ops to its closed vocabulary, and `pushwords.go` gains
contacts' remedies (enable the People API, consent again, ask the
Workspace admin), which its present push and mailbox remedies don't
cover. The daemon logs op and code only.

## Changes to the contract

When this is built:

- **AGENTS.md, "Shape"**: pneu talks to Google for push and for
  contacts: push learns when to sync, contacts reads the address book.
  Never mail.
- **docs/agents/push.md** becomes the Google boundary's file for both:
  the host list grows from three to `oauth2`, `gmail`,
  `pubsub.googleapis.com`, `people.googleapis.com` and the fixed photo
  hosts; `contacts.json` is held to `state.json`'s rules; and "nothing
  Google wrote reaches a page" gains one exception, stated exactly: a
  contact's name and address reach pages through `html/template` and
  `/addresses`' JSON, and a photo reaches them only re-encoded, through
  `/avatar`. Nothing from contacts reaches a log, a terminal or
  status.json.
- **PLAN.md**: "contacts" leaves "What deliberately doesn't"; a pointer
  here goes in "Later".
- **INSTALL.md**: a section beside "Instant mail" (enable the People API
  in the push project, `pneu account contacts <name>`, the Workspace
  admin note), and Uninstall turns contacts off before deleting push's
  project and state. Unnumbered, so `scripts/rehearse` doesn't run it,
  but Uninstall must still pass on an install without it.

## Rejected

- **Gravatar, Libravatar**: a third party learns who writes to you (Why).
- **Gmail's `Authentication-Results` as the sender check**: unprovable
  (C7).
- **BIMI logos for companies**: a different source with a different
  risk. A logo is trustworthy only when its trademark certificate (VMC)
  is checked, and without that check a lookalike domain shows a real
  brand's logo. Worth its own design if wanted; not part of this one.
- **Contacts scopes added to the mailbox grant**: one consent fewer, but
  push's exact scope check would stop meaning one thing (C1).
- **A `contacts` key in `state.json`**: breaks an older pneu's push (C2).
- **Immutable caching of photos**: a browser would keep a face after
  contacts is off (C5).
- **Sync tokens**: a weekly full pass is needed anyway, and full passes
  handle deletion by replacement (C3).
- **Directory photos for a Workspace account** (colleagues you've never
  written to): `directory.readonly` and the directory listing. Possible
  later for the work account; not needed for people you correspond with.

## Ruled

The owner, 2026-12-17, taking each recommendation:

1. **No photos on the desk.** It has no monogram to replace, and its
   look is Omarchy's.
2. **Messages keep the sender's header name**, not a saved contact's;
   revisit after living on it.
3. **Contacts needs `pneu push init`.** Splitting the Google project out
   of push waits until someone wants photos without instant mail.

The owner, 2026-12-18, after a contact's mail showed initials in pneu
where Gmail showed the photo:

4. **Google Workspace's default signature verifies a sender for a
   photo** (C7), only for a From domain with no `-`; attention's rule is
   unchanged.
5. **The user's own sent mail shows the user's photo** (C6), from the
   contacts indexes with no check; the rule that kept the user's own
   messages to their monogram is gone.

## Build order

Each step depends on the one before it.

1. `internal/google`: the two People lists, the photo fetch, the ID-token
   email and `sub` checks, the new error ops; fakes for each in
   `googletest`.
2. `contacts.json`, its control commands, `pneu account contacts` with
   its remote verbs and relay consent, and the `push init --replace`
   refusal.
3. The daemon's worker, the index, the photo cache and health.
4. `/avatar`, C7's verification and memo, and the phone's thread card.
5. `/addresses`' merge with saved contacts.
6. The contract changes above, INSTALL.md, and the owner's trial on the
   iPhone.

## Where it stands

Built, and through the owner's trial on 2026-12-18. What the trial
showed:

- The People API has to be enabled in the push project itself; enabled
  in another project, the first pass answers `api-disabled` and the
  next try is six hours off (a restart retries at once).
- The Workspace account's consent went through with no admin step.
- Every photo URL named `lh3.googleusercontent.com`, so the host list
  stays as it is.
- Photos showed on the iPhone. A contact whose small Workspace domain
  has no DKIM key of its own showed initials until Workspace's default
  signature was accepted (C7, "Ruled" 4); the owner's own sent mail now
  shows his photo ("Ruled" 5).

Two grants on one client refreshing side by side (C1) is confirmed once
both accounts' passes still answer `ok` a day on.
