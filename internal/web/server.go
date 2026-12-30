// Package web is pneu's HTTP front: auth, routes, templates, SSE.
package web

import (
	"context"
	"embed"
	"html/template"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jmckible/pneu/internal/attention"
	"github.com/jmckible/pneu/internal/contacts"
	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/gmi"
	"github.com/jmckible/pneu/internal/imgstore"
	"github.com/jmckible/pneu/internal/notmuch"
	"github.com/jmckible/pneu/internal/unsub"
)

//go:embed templates
var templateFS embed.FS

// Syncer is what the tag handler pokes after a change, /status reads and
// /send sends through; *gmi.Engine satisfies it.
type Syncer interface {
	RequestPush(account string) error
	NoteWrite(account string, changes, ids []string)
	SyncNow(account string) error
	Status(account string) (gmi.Status, error)
	PollDelay(account string) (time.Duration, error)
	Send(ctx context.Context, account string, rfc822 io.Reader) (gmi.Result, error)
}

// Attention is what pages read of attention; *attention.Engine satisfies
// it.
type Attention interface {
	On(account string) bool
	// Health is the account's state; lists and the bar sort by verdicts
	// only for an account that is On and HealthOK (attnActive).
	Health(account string) attention.Health
	// Model is the configured model, "" for the rules alone.
	Model(account string) string
	// ModelStatus is the model's state (attention.ModelState) and reason
	// (a model.Code), for the account view.
	ModelStatus(account string) attention.ModelStatus
	// Notes is whether the account's model reads the owner's notes.
	Notes(account string) attention.Notes
	// Snapshot is the account's verdicts in one read: whether it is
	// sorted, its generation (the inbox and unread scans are cached
	// against it), and each thread's level.
	Snapshot(account string) attention.Snapshot
	// Kick asks for a pass: a write that returned mail to the inbox.
	Kick(account string)
	// Quiet marks messages about to be returned to the inbox by a write of
	// pneu's own, so their first verdict records no arrival. Memory only:
	// it never waits on the verdict store and never fails.
	Quiet(account string, ids []string)
	// Verdict is one message's, if it has one: who decided a thread's
	// level (data-attn-by) and the preview's current verdict.
	Verdict(account, id string) (attention.Verdict, bool)
	// BuzzCheck is a mail notification's check at its send: the account
	// sorted and healthy, the verdict Buzzes, judged from exactly files
	// and under the current rules (attention.Engine.BuzzCheck).
	BuzzCheck(account, id string, files []string) bool
	// The corrections (correct.go): the user's verdict on messages a page
	// rendered, the preview a rule is made from and the rule, and undoing
	// either.
	SetUser(account string, ids []string, level attention.Level) (attention.Inverse, error)
	Preview(ctx context.Context, account, id string) (attention.Preview, error)
	// Recent is the mail claiming a message's sender, beside its preview
	// (attention.Engine.Recent).
	Recent(ctx context.Context, account, id string) ([]attention.RecentMail, error)
	CreateRule(p attention.Preview, level attention.Level) (attention.Inverse, error)
	Apply(inv attention.Inverse) (attention.Undone, error)
}

type Server struct {
	Accounts []notmuch.Account // display/merge order
	Auth     *Auth
	Hub      *Hub
	Syncer   Syncer // nil in tests that don't care
	// Sends is the send log (SendLog); POST /send refuses without one.
	Sends *SendLog
	// Outbox holds the composer's files (outbox.go); nil: its routes answer
	// 404 and a message with files isn't sent.
	Outbox    *Outbox
	PerPage   int    // threads per list page; each account is asked for enough to fill it
	ThemePath string // override for tests; default ThemePath()
	// TagTimeout bounds a tag write's wait on the Xapian lock; 0 means
	// notmuch.TagTimeout. Past it POST /tag answers 503.
	TagTimeout time.Duration
	// SendWait bounds a send's wait for the account lock; 0 means SendWait.
	SendWait time.Duration
	// SyncInterval is the engine's sync period, for the status line's
	// staleness threshold; 0 leaves the page its default.
	SyncInterval time.Duration
	// Push is an account's push sync health (the push manager's
	// PushState); nil: no push manager, every account off. Quick, and
	// never calls back into the server: the account view and status file
	// read it under their locks.
	Push func(account string) control.PushState
	// ContactsHealth is an account's contacts health (the contacts
	// holder's, docs/contacts.md C9: one of control.ContactsStates); nil:
	// no contacts, every account off. Quick and never calls back into the
	// server, as Push.
	ContactsHealth func(account string) string
	// Attention is the attention engine (docs/attention.md); nil when it
	// is off on every account.
	Attention Attention
	// Images is the image proxy's ledger and cache (docs/trackers.md,
	// 4b); nil: both /img routes answer 404 and /body sends no image
	// fields. A client daemon has none.
	Images *imgstore.Store
	// Contacts is the daemon's contacts book (docs/contacts.md):
	// /avatar's photos and /addresses' saved contacts read it. Nil-safe:
	// nil, or an account off, has none. A client daemon has none.
	Contacts *contacts.Book

	byName map[string]notmuch.Account
	order  map[string]int
	pages  map[string]*template.Template // "base", "list", "thread"
	now    func() time.Time
	undo   undoRing
	// phoneSyncs spaces a phone's sync requests per account (sync.go).
	phoneSyncs phoneSpacing
	// userNames caches each account's user.name for the list's "me".
	userNames sync.Map
	// oldest caches each paged list query's oldest date at a view
	// generation (viewOldest).
	oldest   oldestCache
	addrBook composeState
	handler  http.Handler
	static   http.Handler // /static/ (staticHandler)
	// RunStatus's wakeups, cap 1 so pending requests collapse.
	statusNow, statusTags chan struct{}
	marks                 accountMarks
	// pubStatus is the last status doc, for hello (statusfile.go).
	pubStatus statusPub
	// Unsubscribe: preview tokens and the network side. Tests replace
	// unsubDKIM's resolver and unsubHTTP's resolver, dialer and policy.
	unsubTokens unsub.Store[unsubAction, unsubResult]
	unsubDKIM   *unsub.Verifier
	unsubHTTP   *unsub.Client
	// unsubSlots bounds concurrent unsubscribe previews (DKIM is CPU work)
	// server-wide.
	unsubSlots chan struct{}
	// onUnsubSlot runs as a preview goes to wait for a slot; tests only.
	onUnsubSlot func()
	// attnTokens binds attention's sender previews to the rule a POST
	// makes from one (correct.go). attnSlots bound attention's previews as
	// unsubSlots do unsubscribe's, apart so neither starves the other;
	// attnQueue bounds the previews waiting for one.
	attnTokens unsub.Store[attnRuleAction, struct{}]
	attnSlots  chan struct{}
	attnQueue  chan struct{}
	// view is the view generation (view.go).
	view viewGen
	// sendGate admits sends until shutdown and joins them (compose.go).
	sendGate sendGate
	// scans caches each sorted account's inbox and unread inbox by
	// attention (attention.go).
	scans scans
	// snippets keeps the phone's snapshot's snippets (snapshot.go).
	snippets snippetCache
	// senders remembers whose photo a message may show, and passes
	// verifies them (avatar.go); checkTime bounds one check.
	senders   senderMemo
	passes    senderPasses
	checkTime time.Duration
	// onLabel runs right after a page reads its label; tests only.
	onLabel func()
	// statusReadTimeout (statusfile.go), snapshotWait (checkin.go),
	// snapshotMax and previewWait (snapshot.go) are the constants of those
	// names. Only a test sets others, on its own server.
	statusReadTimeout, snapshotWait, previewWait time.Duration
	snapshotMax                                  int
	// shell is the local inbox's shell the phone listener serves
	// (shell.go): the embedded one, stored by New. Only a test stores
	// another.
	shell atomic.Pointer[shellSet]
	// previewReads are the reads previews started; it may return before
	// they end. onPreviewRead runs as each begins; tests only.
	previewReads  sync.WaitGroup
	onPreviewRead func()
}

// New wires the route table (routes.go). host is the exact Host header to accept
// ("pneu.localhost:7317"); token is the install token.
func New(accounts []notmuch.Account, host, token string) (*Server, error) {
	pages, err := parsePages()
	if err != nil {
		return nil, err
	}
	static, err := staticTable()
	if err != nil {
		return nil, err
	}
	shell, err := embeddedShell()
	if err != nil {
		return nil, err
	}
	s := &Server{
		Accounts: accounts,
		Auth:     NewAuth(host, token),
		Hub:      NewHub(),
		PerPage:  PerPage,
		byName:   map[string]notmuch.Account{},
		order:    map[string]int{},
		pages:    pages,
		now:      time.Now,

		statusNow:  make(chan struct{}, 1),
		statusTags: make(chan struct{}, 1),
		unsubDKIM:  unsub.NewVerifier(),
		unsubHTTP:  unsub.NewClient(),
		unsubSlots: make(chan struct{}, unsubPreviews),
		attnSlots:  make(chan struct{}, attnPreviews),
		attnQueue:  make(chan struct{}, attnQueued),
		view:       viewGen{epoch: newEpoch()},
		passes:     senderPasses{wake: make(chan struct{}, 1)},
		checkTime:  avatarCheckTime,
		scans:      scans{bound: snapBound, chunk: snapChunk, timeout: snapTimeout},
		snippets:   snippetCache{max: snippetKeep},

		statusReadTimeout: statusReadTimeout,
		snapshotWait:      snapshotWait,
		previewWait:       previewWait,
		snapshotMax:       snapshotMax,
	}
	s.shell.Store(shell)
	for i, a := range accounts {
		s.byName[a.Name] = a
		s.order[a.Name] = i
	}
	// Every account's backfill twice over: arrivals don't push out what a
	// backfill checked (docs/contacts.md C7).
	s.senders.max = 2 * avatarBackfill * max(1, len(accounts))

	s.static = staticHandler(static)
	s.handler = s.Auth.Middleware(s.serveRoutes())
	return s, nil
}

// Mark is pneu's drawn mark (base.html's "mark": the paths, stroked in
// currentColor) for a page built outside this package, inside an
// <svg viewBox="0 0 15 15">: the client's error page.
var Mark = sync.OnceValue(func() template.HTML {
	var b strings.Builder
	t := template.Must(parseTemplate("base.html"))
	if err := t.ExecuteTemplate(&b, "mark", nil); err != nil {
		panic(err)
	}
	return template.HTML(b.String())
})

// parsePages gives each page its own set: every page redefines "content".
func parsePages() (map[string]*template.Template, error) {
	base, err := parseTemplate("base.html")
	if err != nil {
		return nil, err
	}
	pages := map[string]*template.Template{"base": base}
	for _, name := range []string{"list", "thread", "compose"} {
		t, err := template.Must(base.Clone()).ParseFS(templateFS, "templates/"+name+".html")
		if err != nil {
			return nil, err
		}
		pages[name] = t
	}
	// The phone's pages stand alone: no app script, no base. base.html is
	// parsed in for phone-launch, which both include.
	phone, err := parseTemplate("base.html", "phone.html")
	if err != nil {
		return nil, err
	}
	pages["phone"] = phone
	return pages, nil
}

// parseTemplate parses template files into one set, with the templates'
// funcs registered.
func parseTemplate(names ...string) (*template.Template, error) {
	paths := make([]string, len(names))
	for i, n := range names {
		paths[i] = "templates/" + n
	}
	return template.New(names[0]).Funcs(templateFuncs).ParseFS(templateFS, paths...)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.handler.ServeHTTP(w, r) }

// account resolves the {account} path value; the database is the identity.
func (s *Server) account(r *http.Request) (notmuch.Account, bool) {
	a, ok := s.byName[r.PathValue("account")]
	return a, ok
}

// Page is what base.html needs; every page's data embeds it.
type Page struct {
	Origin string
	Title  string
	Query  string // the search stop's text on a search page
	View   string // the index view, for the tube; "" on thread and compose pages
	// Accounts is the #accounts strip's data-accounts attribute: every
	// account's onboarding and sync state, which app.js renders (the strip
	// and the sync status) and SSE keeps current.
	Accounts template.HTMLAttr
	// SyncEvery is the sync period in seconds (0: unknown), the status
	// line's stale threshold.
	SyncEvery int
	// Label is the view generation the page was rendered at, read before
	// its query (viewLabel); app.js compares it with hello and `view`.
	Label viewLabel
	// Attention: some account has attention on, so the tube shows Later
	// and Noise.
	Attention bool
	// LaterThreads and LaterMore are the Later station's count: the last
	// status doc's laterThreads and laterMore (0 and false without them).
	// tube.js keeps it from hello and SSE `status`. LaterUnread, its
	// laterUnread, is the phone's alone.
	LaterThreads int
	LaterMore    bool
	LaterUnread  bool
	// Phone: the page is the phone listener's (docs/phone.md, "As built:
	// step 3b"). It keeps the phone's own light and dark (app.css's, no
	// desk theme), comes back from a suspension through resume.js, and
	// names the server for what only the server's terminal can do.
	Phone bool
	// Compose: the page is compose's, which on the phone is the card
	// (docs/phone-compose.md, section 8): no bar and no strip.
	Compose bool
	// Launch: the phone's GET of / that the user started (Sec-Fetch-Site
	// none; only a page with the session renders), which resume.js sends
	// on to the shell when it is the Home Screen app: an old icon, whose
	// start page is / (docs/phone.md, "As built: pairing by QR").
	Launch bool
}

// NavLink is one station on the tube, the left column.
type NavLink struct {
	Key, View, Name, Href string
	Bin                   bool // below the drop (Spam, Trash), not the main line
	// Attn: only while some account has attention on (Later, Noise).
	Attn   bool
	Active bool
	// Count is the station's count, every thread it holds, drawn when
	// above zero or with More (an inbox was past the snapshot's bound):
	// Later's alone. Unread: one of them is unread, for the phone's sheet.
	Count  int
	More   bool
	Unread bool
}

// navViews is the tube top to bottom: the main line, then the bins below
// the drop. The keys are fixed: with attention off Later and Noise aren't
// there and 2 and 3 do nothing (docs/inbox.md, 6). app.js VIEWS binds
// 1..8 to the same hrefs and HELP lists them; tube.js STATIONS names
// their order.
var navViews = []NavLink{
	{Key: "1", View: "inbox", Name: "Inbox", Href: "/"},
	{Key: "2", View: "later", Name: "Later", Href: "/later", Attn: true},
	{Key: "3", View: "noise", Name: "Noise", Href: "/noise", Attn: true},
	{Key: "4", View: "starred", Name: "Starred", Href: "/starred"},
	{Key: "5", View: "sent", Name: "Sent", Href: "/sent"},
	{Key: "6", View: "all", Name: "All", Href: "/all"},
	{Key: "7", View: "spam", Name: "Spam", Href: "/spam", Bin: true},
	{Key: "8", View: "trash", Name: "Trash", Href: "/trash", Bin: true},
}

// Shown is the station's count as drawn, and LaterShown Later's, with
// thousands separators as triage.js count writes them.
func (l NavLink) Shown() string   { return commas(l.Count) }
func (p Page) LaterShown() string { return commas(p.LaterThreads) }

// Nav is the tube with the current view marked.
func (p Page) Nav() []NavLink {
	out := make([]NavLink, 0, len(navViews))
	for _, l := range navViews {
		if l.Attn && !p.Attention {
			continue
		}
		l.Active = l.View == p.View
		if l.View == "later" {
			l.Count, l.More, l.Unread = p.LaterThreads, p.LaterMore, p.LaterUnread
		}
		out = append(out, l)
	}
	return out
}

// MainLine and Bins are Nav above and below the drop.
func (p Page) MainLine() []NavLink {
	return slices.DeleteFunc(p.Nav(), func(l NavLink) bool { return l.Bin })
}
func (p Page) Bins() []NavLink {
	return slices.DeleteFunc(p.Nav(), func(l NavLink) bool { return !l.Bin })
}

// Searching: the page is a search with a query, so the search station
// shows it.
func (p Page) Searching() bool { return p.View == "search" && strings.TrimSpace(p.Query) != "" }

// Here is the view the phone's bar names: the active station, or a
// search by its query.
func (p Page) Here() NavLink {
	for _, l := range p.Nav() {
		if l.Active {
			return l
		}
	}
	if p.Searching() {
		return NavLink{View: "search", Name: p.Query}
	}
	return NavLink{View: "search", Name: "Search"}
}

// page is base.html's data for r; at is the label read before the page's
// query. Origin is the request's (Server.origin): a peer's pages run in the
// client's origin, a phone's in the phone listener's.
func (s *Server) page(r *http.Request, title, query string, at viewLabel) Page {
	_, phone := phoneOf(r)
	p := Page{Origin: s.origin(r), Title: title, Query: query, Accounts: s.accountsJSON(), SyncEvery: int(s.SyncInterval / time.Second), Label: at,
		Attention: s.attnAny(), Phone: phone}
	p.LaterThreads, p.LaterMore, p.LaterUnread = s.laterCount()
	p.Launch = phone && r.Method == http.MethodGet && r.URL.Path == "/" && r.URL.RawQuery == "" &&
		r.Header.Get("Sec-Fetch-Site") == "none" && Navigation(r) && s.currentShell() != nil
	return p
}

// laterCount is the last status doc's laterThreads, laterMore and
// laterUnread: 0 and false without a doc or without the field.
func (s *Server) laterCount() (int, bool, bool) {
	s.pubStatus.mu.Lock()
	defer s.pubStatus.mu.Unlock()
	if d := s.pubStatus.last; d != nil && d.LaterThreads != nil {
		return *d.LaterThreads, d.LaterMore, d.LaterUnread
	}
	return 0, false, false
}

func (s *Server) render(w http.ResponseWriter, status int, page string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.pages[page].ExecuteTemplate(w, "base", data); err != nil {
		log.Printf("render %s: %v", page, err)
	}
}
