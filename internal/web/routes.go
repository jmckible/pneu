package web

import (
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Route is one entry of the route table: a method and ServeMux pattern and
// the response contract every answer on it must meet. The server registers
// its handlers from the table and nowhere else, and the client proxy
// (docs/client.md, "Routing") matches requests and checks responses against
// the same entries, so matching and policy are one piece of code in both.
type Route struct {
	Method, Pattern string
	// Handler is the server's handler for the route.
	Handler func(*Server) http.Handler
	// Local routes are answered by the client daemon itself, never
	// forwarded: its own launch, theme and event stream. The peer listener
	// doesn't serve them, unless Upstream.
	Local bool
	// Upstream: a Local route the client daemon itself reads from the
	// server over the link (/events, its one upstream stream), so the peer
	// listener serves it; the client still never forwards a browser's.
	Upstream bool
	// PeerOnly routes exist only on the peer listener (/peer/hello).
	PeerOnly bool
	// ClientOnly routes exist only on a client daemon (/client/*: its link
	// state, retry, and the error page's assets); both of a server's
	// listeners leave them out. They're Local, with no server Handler.
	ClientOnly bool
	// Phone routes are served on the phone listener too (docs/phone.md,
	// "Requests" and "As built: step 3b"). Affirmative: a route added
	// without it doesn't exist there, and each one that has it is a
	// choice the doc names.
	Phone bool
	// PhoneOnly routes exist only on the phone listener: its pairing.
	// Loopback, the peer listener and a client daemon leave them out.
	PhoneOnly bool
	// Pairing routes are served on the phone listener to a paired node
	// that holds no session yet; every other phone route needs one.
	Pairing bool
	// HomeScreen is what the phone's system reads itself when the user
	// adds the page: the icon and the launch images (docs/phone.md, "As
	// built: the Home Screen icon" and "As built: launch"). Pairing
	// routes whose GET may come with no Sec-Fetch-Site, or with none,
	// and are still never served to another site's request; the phone
	// handler exempts only PhoneIconPath and PhoneLaunchPath, whatever
	// else carries the flag.
	HomeScreen bool
	// Versioned: an answer the handler marks pinned (pinResponse, a URL
	// naming its file's hash) goes out CachePinned in place of Cache.
	// Only /static/ and the shell's files (shellAsset).
	Versioned bool
	// Worker is a service worker script on the phone: the push worker
	// (PhoneWorkerPath; docs/phone.md, "As built: step 5a") and the
	// shell's (PhoneShellWorkerPath; docs/phone-local.md, "As built: 1a").
	// Only these routes answer a request carrying Service-Worker, and
	// they answer nothing else. Every other route, on every listener,
	// refuses one (routed), and WorkerGate names the two paths itself, so
	// the flag on a third route lets nothing in.
	Worker bool
	// Types are the policy classes the route may answer with, each with
	// the parsed media types allowed under it. anyInert is any type /part
	// may serve (never an active one; SVG only per Dest).
	Types       map[Policy][]string
	Disposition DispRule
	Dest        DestRule
	Location    LocRule
	Cache       CacheRule
	// Wait is how long the client proxy waits for the answer's headers
	// (0: DefaultWait). Longer only where the server does slow work before
	// answering: a timeout there would make a send's outcome unknown.
	Wait time.Duration
}

// DefaultWait is the client proxy's response-header timeout (R14).
const DefaultWait = 10 * time.Second

// DispRule says whether a response may carry Content-Disposition.
type DispRule int

const (
	DispNone DispRule = iota // never
	// DispPart: a part class always carries it, inline only for a type
	// the browser may show (partInline: inlineTypes, on the phone never a
	// PDF), with a filename; nothing else does.
	DispPart
)

// DestRule constrains responses by the request's Sec-Fetch-Dest.
type DestRule int

const (
	DestAny DestRule = iota
	// DestSVGImage: image/svg+xml only to an image destination, where it
	// runs no script (read.go part).
	DestSVGImage
	// DestImage: an answer below 400 is exactly a 200 under part-sandbox
	// with one of the four raster types, to a request whose one
	// Sec-Fetch-Dest is image, with no Content-Range; data answers only its
	// errors (GET /img, img.go; docs/trackers.md R10; and the composer's
	// thumbnails, outbox.go). The handler refuses
	// any other destination before it reads a file, and Check holds a
	// client's upstream to the same.
	DestImage
)

// LocRule says where a redirect may point.
type LocRule int

const (
	LocNone  LocRule = iota // no redirects
	LocLocal                // on the app's own origin (localLocation)
	LocGmail                // the account's message in Gmail (validGmailURL)
)

// CacheRule is the route's Cache-Control, set on every response.
type CacheRule string

const (
	// CacheNoStore: pages, mail, parts, JSON. The --app window shares the
	// daily browser's profile and its disk cache.
	CacheNoStore CacheRule = "no-store"
	// CacheRevalidate: /static/. Stored, but checked on every use against
	// its ETag, so a repaired file replaces a bad one at the next load.
	CacheRevalidate CacheRule = "no-cache"
	// CachePinned: a /static/ or shell file's answer to a URL naming the
	// file's current hash (Route.Versioned). Pages are no-store and name each file's
	// hash, so a repaired file is a new URL at the next load, which is
	// what CacheRevalidate's revalidation was for.
	CachePinned CacheRule = "max-age=31536000, immutable"
)

// anyInert in Types allows any media type /part may serve.
const anyInert = "*"

var (
	pageTypes    = map[Policy][]string{PolicyApp: {"text/html"}, PolicyData: {"text/plain"}}
	composeTypes = map[Policy][]string{PolicyCompose: {"text/html"}, PolicyData: {"text/plain"}}
	jsonTypes    = map[Policy][]string{PolicyData: {"application/json", "text/plain"}}
	partTypes    = map[Policy][]string{PolicyPart: {anyInert}, PolicyPDF: {"application/pdf"}, PolicyData: {"text/plain"}}
	// POST /send's own: the form's, and JSON to the phone's fetch
	// (sendJSON), so /compose and /reply don't widen.
	sendTypes = map[Policy][]string{PolicyCompose: {"text/html"}, PolicyData: {"application/json", "text/plain"}}
	// An HTML redirect body: http.Redirect writes one for GET.
	redirectTypes = map[Policy][]string{PolicyApp: {"text/html"}, PolicyData: {"text/plain"}}
	// The phone's pages, and its gate's (phoneGate).
	phonePageTypes = map[Policy][]string{PolicyPhonePair: {"text/html"}, PolicyData: {"text/plain"}}
	// The local inbox's shell, its one document.
	phoneShellTypes = map[Policy][]string{PolicyPhoneShell: {"text/html"}, PolicyData: {"text/plain"}}
	// What the image proxy keeps (DestImage): our type for the bytes, never
	// the remote's, and never SVG.
	imgTypes    = map[Policy][]string{PolicyPart: rasterTypes, PolicyData: {"text/plain"}}
	rasterTypes = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}
	// A contact's photo (avatar.go): the JPEG the contacts sync drew.
	avatarTypes = map[Policy][]string{PolicyPart: {"image/jpeg"}, PolicyData: {"text/plain"}}
)

// listRoute is an index view, on the phone too: reading is what it is for.
func listRoute(pattern, view, title, fixed string) Route {
	return Route{Method: "GET", Pattern: pattern, Phone: true, Types: pageTypes, Cache: CacheNoStore,
		Handler: func(s *Server) http.Handler { return s.list(view, title, fixed) }}
}

func handler(f func(*Server, http.ResponseWriter, *http.Request)) func(*Server) http.Handler {
	return func(s *Server) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f(s, w, r) })
	}
}

// Routes is the route table. A new route goes here with its classes, or
// it doesn't exist: New registers nothing else.
//
// Not on the phone (docs/phone.md, "As built: step 3b"): /open, whose
// nonce launch is the desk's; the reauth routes, whose consent ends at the
// server's own port 8080; unsubscribe (a mailto one is a send), /gmail and
// /status, which no control on the phone reaches; /theme.css, the desk's
// theme where the phone keeps its own light and dark. Compose, reply,
// /send, its settle, /outbox and /addresses are on it since
// docs/phone-compose.md.
var Routes = []Route{
	{Method: "GET", Pattern: "/open", Local: true, Types: redirectTypes, Location: LocLocal, Cache: CacheNoStore,
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.Auth.Open) }},
	{Method: "GET", Pattern: "/static/", Phone: true, Versioned: true, Cache: CacheRevalidate,
		Types:   map[Policy][]string{PolicyData: {"text/css", "text/javascript", "application/javascript", "text/plain"}, PolicyStaticSVG: {"image/svg+xml"}},
		Handler: func(s *Server) http.Handler { return s.static }},
	// On the phone, the server's hub itself: no client daemon between.
	{Method: "GET", Pattern: "/events", Local: true, Upstream: true, Phone: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyData: {"text/event-stream", "text/plain"}}, Handler: handler((*Server).events)},
	{Method: "GET", Pattern: "/theme.css", Local: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyData: {"text/css", "text/plain"}}, Handler: handler((*Server).theme)},
	// Inbox, Later and Noise are tag:inbox cut by attention (attnViews):
	// Later and Noise exist with attention off, and are empty.
	listRoute("/{$}", "inbox", "Inbox", inboxQuery),
	listRoute("/later", "later", "Later", inboxQuery),
	listRoute("/noise", "noise", "Noise", inboxQuery),
	listRoute("/starred", "starred", "Starred", "tag:flagged"),
	listRoute("/sent", "sent", "Sent", "tag:sent"),
	listRoute("/spam", "spam", "Spam", "tag:spam"),
	listRoute("/trash", "trash", "Trash", "tag:trash"),
	// Gmail's All Mail: everything but spam and trash. Fixed queries run
	// verbatim (list never combines them with ?q=), so no outer parens.
	listRoute("/all", "all", "All Mail", "not tag:spam and not tag:trash"),
	listRoute("/search", "search", "Search", ""),
	{Method: "GET", Pattern: "/t/{account}/{thread}", Phone: true, Types: pageTypes, Cache: CacheNoStore, Handler: handler((*Server).thread)},
	{Method: "GET", Pattern: "/gmail/{account}/{thread}", Types: redirectTypes, Location: LocGmail, Cache: CacheNoStore, Handler: handler((*Server).gmail)},
	// {msgid} is one path segment: callers url.PathEscape it ('/' is legal in a Message-ID).
	{Method: "GET", Pattern: "/body/{account}/{msgid}", Phone: true, Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).body)},
	{Method: "GET", Pattern: "/part/{account}/{msgid}/{n}", Phone: true, Types: partTypes, Disposition: DispPart, Dest: DestSVGImage, Cache: CacheNoStore, Handler: handler((*Server).part)},
	{Method: "GET", Pattern: "/part/{account}/{msgid}/{n}/zip", Phone: true, Types: jsonTypes, Cache: CacheNoStore, Wait: time.Minute, Handler: handler((*Server).partZip)},
	// The image proxy (img.go; docs/trackers.md, 4b): a generation's
	// cached image, which never fetches, and the POST that loads a
	// message's own images into it ({msgid} as for /body). On the phone
	// since prefetch (4d), as on the desk: its frames have the desk's one
	// image policy (docs/phone.md "As built: step 3b").
	{Method: "GET", Pattern: "/img/{account}/{gen}/{n}", Phone: true, Types: imgTypes, Dest: DestImage, Cache: CacheNoStore, Handler: handler((*Server).img)},
	{Method: "POST", Pattern: "/img/{account}/{msgid}", Phone: true, Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).imgLoad)},
	// A sender's photo on the phone's thread card (avatar.go;
	// docs/contacts.md C5): /img's rules, and no-store, so a photo the
	// index stops naming is gone from every cache at once.
	{Method: "GET", Pattern: "/avatar/{account}/{hash}", Phone: true, Types: avatarTypes, Dest: DestImage, Cache: CacheNoStore, Handler: handler((*Server).avatar)},
	// Waits on the Xapian lock up to notmuch.TagTimeout.
	{Method: "POST", Pattern: "/tag", Phone: true, Types: jsonTypes, Cache: CacheNoStore, Wait: 30 * time.Second, Handler: handler((*Server).tag)},
	{Method: "POST", Pattern: "/sync", Phone: true, Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).syncNow)},
	{Method: "GET", Pattern: "/status", Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).status)},
	// Compose, reply, /send and its settle, the outbox and /addresses are
	// on the phone by docs/phone-compose.md: the phone writes as the desk
	// does, through the same send log.
	{Method: "GET", Pattern: "/reply/{account}/{msgid}", Phone: true, Types: composeTypes, Cache: CacheNoStore, Handler: handler((*Server).reply)},
	{Method: "GET", Pattern: "/forward/{account}/{msgid}", Phone: true, Types: composeTypes, Cache: CacheNoStore, Handler: handler((*Server).forward)},
	{Method: "GET", Pattern: "/compose", Phone: true, Types: composeTypes, Cache: CacheNoStore, Handler: handler((*Server).compose)},
	// Answers with the re-rendered form, or a bodiless redirect to the sent
	// message; the phone's fetch, JSON (sendJSON). SendWait for the account
	// lock, then gmi's own PushTimeout. On the phone listener its deadlines
	// are this Wait (phoneLongRoute).
	{Method: "POST", Pattern: "/send", Phone: true, Types: sendTypes, Location: LocLocal, Cache: CacheNoStore, Wait: 5 * time.Minute, Handler: handler((*Server).send)},
	// What the send log holds for a draft as it stands, never a send
	// (docs/phone-compose.md, section 2).
	{Method: "POST", Pattern: "/send/settle", Phone: true, Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).settle)},
	// The composer's files (outbox.go; docs/compose-files.md): a file's
	// upload, its raw body timed by Wait as it goes up (on the phone
	// listener, its deadlines too); the ids a draft holds; its discard;
	// and a chip's thumbnail, under /img's rules.
	{Method: "POST", Pattern: "/outbox/{draft}", Phone: true, Types: jsonTypes, Cache: CacheNoStore, Wait: 10 * time.Minute, Handler: handler((*Server).outboxPut)},
	{Method: "POST", Pattern: "/outbox/{draft}/part/{account}/{msgid}/{n}", Phone: true, Types: jsonTypes, Cache: CacheNoStore, Wait: time.Minute, Handler: handler((*Server).outboxCopy)},
	{Method: "GET", Pattern: "/outbox/{draft}", Phone: true, Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).outboxHeld)},
	{Method: "POST", Pattern: "/outbox/{draft}/discard", Phone: true, Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).outboxDiscard)},
	{Method: "GET", Pattern: "/outbox/{draft}/{id}", Phone: true, Types: imgTypes, Dest: DestImage, Cache: CacheNoStore, Handler: handler((*Server).outboxFile)},
	{Method: "GET", Pattern: "/addresses", Phone: true, Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).addresses)},
	// {msgid} as for /body. The literal "result" segment wins over {account}.
	{Method: "GET", Pattern: "/unsubscribe/{account}/{msgid}", Types: jsonTypes, Cache: CacheNoStore, Wait: 30 * time.Second, Handler: handler((*Server).unsubPreview)},
	{Method: "GET", Pattern: "/unsubscribe-result/{token}", Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).unsubResultGet)},
	{Method: "POST", Pattern: "/unsubscribe", Types: jsonTypes, Cache: CacheNoStore, Wait: 5 * time.Minute, Handler: handler((*Server).unsubExecute)},
	// Attention's corrections (correct.go): the user's verdict on a thread,
	// a sender's preview ({msgid} as for /body; DNS and a body read, as
	// unsubscribe's), and the rule made from its token.
	{Method: "POST", Pattern: "/attention", Phone: true, Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).attnSet)},
	{Method: "GET", Pattern: "/attention/{account}/{msgid}", Phone: true, Types: jsonTypes, Cache: CacheNoStore, Wait: 30 * time.Second, Handler: handler((*Server).attnPreview)},
	{Method: "POST", Pattern: "/attention/rule", Phone: true, Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).attnRule)},
	{Method: "POST", Pattern: "/accounts/{account}/pull", Phone: true, Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).retryPull)},
	{Method: "POST", Pattern: "/accounts/{account}/reauth", Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).reauth)},
	{Method: "POST", Pattern: "/accounts/{account}/reauth/cancel", Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).reauthCancel)},
	{Method: "GET", Pattern: "/peer/hello", PeerOnly: true, Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).peerHello)},
	// A client daemon's own (docs/client.md, "Unreachable, mismatch,
	// unknown outcomes"): read-only link state, a retry with no input, and
	// the error page's embedded assets. Nothing else under /client/ exists.
	{Method: "GET", Pattern: "/client/link", Local: true, ClientOnly: true, Types: jsonTypes, Cache: CacheNoStore},
	{Method: "POST", Pattern: "/client/retry", Local: true, ClientOnly: true, Types: jsonTypes, Cache: CacheNoStore},
	{Method: "GET", Pattern: "/client/static/", Local: true, ClientOnly: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyData: {"text/css", "text/javascript", "text/plain"}}},
	// The phone listener's own (docs/phone.md, "Pairing" and "As built:
	// pairing by QR"; phone.go): the pairing form's two posts, the
	// handoff's exchange, their stylesheet and their script. The pairing form
	// itself and the one-tap page are the gate's, at whatever path a
	// navigation without a session asked for.
	{Method: "POST", Pattern: "/phone/pair", PhoneOnly: true, Pairing: true, Types: phonePageTypes, Cache: CacheNoStore, Handler: handler((*Server).phonePair)},
	{Method: "POST", Pattern: "/phone/pair/continue", PhoneOnly: true, Pairing: true, Types: phonePageTypes, Location: LocLocal, Cache: CacheNoStore,
		Handler: handler((*Server).phoneContinue)},
	{Method: "POST", Pattern: PhoneHandoffPath, PhoneOnly: true, Pairing: true, Types: phonePageTypes, Location: LocLocal, Cache: CacheNoStore,
		Handler: handler((*Server).phoneHandoff)},
	{Method: "GET", Pattern: "/phone/pair.css", PhoneOnly: true, Pairing: true, Types: map[Policy][]string{PolicyData: {"text/css", "text/plain"}}, Cache: CacheNoStore,
		Handler: handler((*Server).phoneCSS)},
	{Method: "GET", Pattern: "/phone/pair.js", PhoneOnly: true, Pairing: true, Types: map[Policy][]string{PolicyData: {"text/javascript", "text/plain"}}, Cache: CacheNoStore,
		Handler: handler((*Server).phonePairJS)},
	{Method: "GET", Pattern: PhoneIconPath, PhoneOnly: true, Pairing: true, HomeScreen: true, Types: map[Policy][]string{PolicyData: {"image/png", "text/plain"}}, Cache: CacheRevalidate,
		Handler: handler((*Server).phoneIcon)},
	{Method: "GET", Pattern: PhoneLaunchPath, PhoneOnly: true, Pairing: true, HomeScreen: true, Types: map[Policy][]string{PolicyData: {"image/png", "text/plain"}}, Cache: CacheRevalidate,
		Handler: handler((*Server).phoneLaunch)},
	// Notifications (notify.go; docs/phone.md, "As built: step 5a"): the
	// worker script, under its own class, and the page's state,
	// subscribe and unsubscribe, outside the worker's scope.
	{Method: "GET", Pattern: PhoneWorkerPath, PhoneOnly: true, Worker: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyPhoneWorker: {"text/javascript"}, PolicyData: {"text/plain"}}, Handler: handler((*Server).phoneWorker)},
	{Method: "GET", Pattern: "/phone/notify/state", PhoneOnly: true, Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).notifyState)},
	{Method: "POST", Pattern: "/phone/notify/subscribe", PhoneOnly: true, Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).notifySubscribe)},
	{Method: "POST", Pattern: "/phone/notify/unsubscribe", PhoneOnly: true, Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).notifyUnsubscribe)},
	// The local inbox's shell (shell.go; docs/phone-local.md, "As built:
	// 1a"): its page, mail-free; its files (shellFiles), only at the URL
	// naming their hash; the manifest, read by Safari before a session
	// exists, with no Home Screen exemption; and its worker script.
	{Method: "GET", Pattern: phoneShellPattern, PhoneOnly: true, Types: phoneShellTypes, Cache: CacheNoStore, Handler: handler((*Server).phoneShell)},
	{Method: "GET", Pattern: PhoneShellPath + "attn.js", PhoneOnly: true, Versioned: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyData: {"text/javascript", "text/plain"}}, Handler: shellAsset("attn.js")},
	{Method: "GET", Pattern: PhoneShellPath + "dialog.js", PhoneOnly: true, Versioned: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyData: {"text/javascript", "text/plain"}}, Handler: shellAsset("dialog.js")},
	{Method: "GET", Pattern: PhoneShellPath + "phone-sheets.css", PhoneOnly: true, Versioned: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyData: {"text/css", "text/plain"}}, Handler: shellAsset("phone-sheets.css")},
	{Method: "GET", Pattern: PhoneShellPath + "phone-tokens.css", PhoneOnly: true, Versioned: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyData: {"text/css", "text/plain"}}, Handler: shellAsset("phone-tokens.css")},
	{Method: "GET", Pattern: PhoneShellPath + "resume.js", PhoneOnly: true, Versioned: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyData: {"text/javascript", "text/plain"}}, Handler: shellAsset("resume.js")},
	{Method: "GET", Pattern: PhoneShellPath + "shell-act.js", PhoneOnly: true, Versioned: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyData: {"text/javascript", "text/plain"}}, Handler: shellAsset("shell-act.js")},
	{Method: "GET", Pattern: PhoneShellPath + "shell-list.js", PhoneOnly: true, Versioned: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyData: {"text/javascript", "text/plain"}}, Handler: shellAsset("shell-list.js")},
	{Method: "GET", Pattern: PhoneShellPath + "shell.css", PhoneOnly: true, Versioned: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyData: {"text/css", "text/plain"}}, Handler: shellAsset("shell.css")},
	{Method: "GET", Pattern: PhoneShellPath + "shell.js", PhoneOnly: true, Versioned: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyData: {"text/javascript", "text/plain"}}, Handler: shellAsset("shell.js")},
	{Method: "GET", Pattern: PhoneShellPath + "toast.js", PhoneOnly: true, Versioned: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyData: {"text/javascript", "text/plain"}}, Handler: shellAsset("toast.js")},
	{Method: "GET", Pattern: PhoneShellPath + "touch.js", PhoneOnly: true, Versioned: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyData: {"text/javascript", "text/plain"}}, Handler: shellAsset("touch.js")},
	{Method: "GET", Pattern: PhoneShellPath + "triage.js", PhoneOnly: true, Versioned: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyData: {"text/javascript", "text/plain"}}, Handler: shellAsset("triage.js")},
	{Method: "GET", Pattern: PhoneManifestPath, PhoneOnly: true, Pairing: true, Cache: CacheRevalidate,
		Types: map[Policy][]string{PolicyData: {"application/manifest+json", "text/plain"}}, Handler: handler((*Server).phoneManifestFile)},
	{Method: "GET", Pattern: PhoneShellWorkerPath, PhoneOnly: true, Worker: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyPhoneShellWorker: {"text/javascript"}, PolicyData: {"text/plain"}}, Handler: handler((*Server).phoneShellWorker)},
	// The shell's check-in (checkin.go; docs/phone-local.md, "As built:
	// 1c"), outside the worker's scope. Pairing: a phone without a session
	// is answered that it has none, in words.
	{Method: "GET", Pattern: PhoneCheckinPath, PhoneOnly: true, Pairing: true, Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).phoneCheckin)},
	// The local inbox's snapshot (snapshot.go; docs/phone-local.md, "As
	// built: 2a"): Inbox's first page as the shell keeps it, to the
	// session alone, outside the worker's scope.
	{Method: "GET", Pattern: PhoneSnapshotPath, PhoneOnly: true, Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).phoneSnapshot)},
}

// onLoopback and onPeer say which of a server's listeners serves a
// route; onClient, which routes a client daemon answers or proxies;
// onPhone, which the phone listener serves.
func onLoopback(rt *Route) bool { return !rt.PeerOnly && !rt.ClientOnly && !rt.PhoneOnly }
func onPeer(rt *Route) bool     { return !rt.PhoneOnly && (rt.PeerOnly || !rt.Local || rt.Upstream) }
func onClient(rt *Route) bool   { return !rt.PeerOnly && !rt.PhoneOnly }
func onPhone(rt *Route) bool    { return rt.Phone || rt.PhoneOnly }

// routeMux builds a ServeMux from the table, each route served by h(route).
// The client proxy builds its matcher the same way, so matching (escaped
// segments, {$}, GET-implies-HEAD) is the same code on both sides.
func routeMux(table []Route, keep func(rt *Route) bool, h func(rt *Route) http.Handler) *http.ServeMux {
	mux := http.NewServeMux()
	for i := range table {
		rt := &table[i]
		if keep(rt) {
			mux.Handle(rt.Method+" "+rt.Pattern, h(rt))
		}
	}
	return mux
}

// serveRoutes is the server's loopback mux, and peerRoutes the peer
// listener's: each table handler, told its route so the response gets the
// route's cache rule and is checked against it.
func (s *Server) serveRoutes() *http.ServeMux { return s.routesFor(onLoopback) }
func (s *Server) peerRoutes() *http.ServeMux  { return s.routesFor(onPeer) }
func (s *Server) phoneRoutes() *http.ServeMux { return s.routesFor(onPhone) }

func (s *Server) routesFor(keep func(*Route) bool) *http.ServeMux {
	return routeMux(Routes, keep, func(rt *Route) http.Handler { return routed(rt, rt.Handler(s)) })
}

// ClientRoutes is the client daemon's mux (docs/client.md, "Routing"):
// every route a browser may ask for, all but PeerOnly, each served by
// h(route) and told its route as the server's handlers are. Anything else
// is the mux's own 404, answered locally.
func ClientRoutes(h func(rt *Route) http.Handler) *http.ServeMux {
	return routeMux(Routes, onClient, func(rt *Route) http.Handler { return routed(rt, h(rt)) })
}

// RouteOf is the route the client's mux would match r to, nil for none
// (tests check every answer against it).
func RouteOf(r *http.Request) *Route {
	_, pat := clientMatcher.Handler(r)
	for i := range Routes {
		if rt := &Routes[i]; onClient(rt) && rt.Method+" "+rt.Pattern == pat {
			return rt
		}
	}
	return nil
}

var clientMatcher = routeMux(Routes, onClient, func(*Route) http.Handler { return http.NotFoundHandler() })

// HTMLPolicy is the class rt answers HTML under, if it may: app, or
// compose on the form's routes. A client daemon's error page goes out
// under it in place of the page the route would have served.
func HTMLPolicy(rt *Route) (Policy, bool) {
	for _, p := range []Policy{PolicyApp, PolicyCompose} {
		if slices.Contains(rt.Types[p], "text/html") {
			return p, true
		}
	}
	return "", false
}

// Navigation reports whether r is a top-level page load (Fetch metadata):
// a window's document, not a script's fetch or a frame.
func Navigation(r *http.Request) bool {
	return r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document"
}

// routed tells the middleware's writer which route answers, for its cache
// rule and the check. A request carrying Service-Worker (a browser
// fetching a worker script, or updating one) is refused on every route
// but a worker's, which answers only that: a page's script can make
// itself a worker only from a URL that answers one (docs/phone.md, "The
// service worker"). Every listener's routes come through here; the mux's
// own 404 and 405 answer one for any path outside the table.
func routed(rt *Route, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if pw := findPolicyWriter(w); pw != nil {
			pw.route = rt
		}
		if hasWorkerHeader(r) != rt.Worker || rt.Worker && !WorkerGate(r, true) {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// WorkerGate is the first check on every listener, ahead of any
// shortcut, gate page, auth or the mux's redirects: a request carrying
// Service-Worker goes on only on the phone listener, as a GET of exactly
// PhoneWorkerPath or PhoneShellWorkerPath as sent (origin-form: no
// scheme, host or userinfo in the request target; no query, not even an
// empty one) with one Service-Worker header saying "script". A worker is
// keyed by its script URL, so an alias (a query, another spelling of the
// path) would be another script a page could register. False is answered
// 404. The header is all the gate reads: a page's own fetch can set it,
// and gets the script, which is public code; what the gate holds is the
// other direction, that nothing else answers a worker fetch.
func WorkerGate(r *http.Request, phone bool) bool {
	if !hasWorkerHeader(r) {
		return true
	}
	u := r.URL
	p := u.EscapedPath()
	return phone && r.Method == http.MethodGet && u.Scheme == "" && u.Host == "" && u.User == nil && u.Opaque == "" &&
		(p == PhoneWorkerPath || p == PhoneShellWorkerPath) &&
		u.RawQuery == "" && !u.ForceQuery && workerScript(r)
}

// hasWorkerHeader: r carries Service-Worker, with any value.
func hasWorkerHeader(r *http.Request) bool {
	_, ok := r.Header["Service-Worker"]
	return ok
}

// workerScript reports whether r is a browser's fetch of a service
// worker script: exactly one Service-Worker header, "script".
func workerScript(r *http.Request) bool {
	v := r.Header.Values("Service-Worker")
	return len(v) == 1 && v[0] == "script"
}

// ImageDest: r's one Sec-Fetch-Dest is image (an <img>, CSS, a favicon):
// what DestImage answers, and nothing else.
func ImageDest(r *http.Request) bool {
	v := r.Header.Values("Sec-Fetch-Dest")
	return len(v) == 1 && v[0] == "image"
}

// singleRange drops a multi-range request's Range, so it gets the whole
// file as a 200: a multipart/byteranges answer is one more type every
// route would have to allow, and nothing of ours asks for one.
func singleRange(r *http.Request) {
	if strings.Contains(r.Header.Get("Range"), ",") {
		r.Header.Del("Range")
	}
}

// ---- checking a response against its route ---------------------------------

// Checker validates responses against the route table: what the client
// proxy runs on every upstream answer before re-applying its class, and
// what the server's tests run on every handler's.
type Checker struct {
	Origin string // "http://pneu.localhost:7317"
	// Email is an account's address, for LocGmail.
	Email func(account string) (string, bool)
	// Phone: the answers are the phone listener's, where a route's app
	// and compose classes answer as their twins (phoneTwin), only
	// phoneClass answers, and so never part-pdf. Off the phone the twins,
	// the pairing class, the shell's and the workers' never answer.
	Phone bool
}

// classTypes is the media types rt allows under the answer's class p, as
// the listener c checks answers for: on the phone a twin stands for its
// desk class.
func (c Checker) classTypes(rt *Route, p Policy) ([]string, bool) {
	switch {
	case c.Phone && !phoneClass(p):
		return nil, false
	case c.Phone && p == PolicyPhoneApp:
		p = PolicyApp
	case c.Phone && p == PolicyPhoneCompose:
		p = PolicyCompose
	case !c.Phone && (p == PolicyPhoneApp || p == PolicyPhoneCompose || p == PolicyPhonePair || p == PolicyPhoneWorker ||
		p == PolicyPhoneShell || p == PolicyPhoneShellWorker):
		return nil, false
	}
	allowed, ok := rt.Types[p]
	return allowed, ok
}

// unrouted is the contract for a response no route answered: the
// middleware's refusals and the mux's 404 and 405; unroutedRedirect, the
// mux's trailing-slash redirect ("/static" to "/static/").
var (
	unrouted         = Route{Types: map[Policy][]string{PolicyData: {"text/plain"}}, Cache: CacheNoStore}
	unroutedRedirect = Route{Types: redirectTypes, Location: LocLocal, Cache: CacheNoStore}
	// phoneGate is the contract for the phone gate's own pages, answered
	// at any path to a navigation without a session: the pairing form and
	// the one-tap page (phone.go).
	phoneGate = Route{Pattern: "(phone gate)", Types: phonePageTypes, Cache: CacheNoStore}
)

// RedirectStatus: the statuses Fetch follows. Any other 3xx but 304 is
// refused: a browser renders its body.
func RedirectStatus(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// Untyped reports whether a response with status may go without a
// Content-Type: 204, 304 and redirects, and then only without a body, so
// nothing is left for net/http to sniff (it sniffs even under nosniff).
func Untyped(status int) bool {
	return status == http.StatusNoContent || status == http.StatusNotModified || RedirectStatus(status)
}

// corsGrant begins every CORS response header that grants something.
const corsGrant = "Access-Control-Allow-"

// Check reports why a response with status and headers h, answering r on
// route rt (nil: unrouted), breaks the route's contract.
func (c Checker) Check(rt *Route, status int, h http.Header, r *http.Request) error {
	if rt == nil {
		rt = &unrouted
		if RedirectStatus(status) {
			rt = &unroutedRedirect
		}
	}
	if status >= 300 && status < 400 && status != http.StatusNotModified && !RedirectStatus(status) {
		// 300 and the rest aren't redirects to Fetch: their body would
		// render as the document.
		return fmt.Errorf("status %d", status)
	}
	for k := range h {
		if len(k) >= len(corsGrant) && strings.EqualFold(k[:len(corsGrant)], corsGrant) {
			return fmt.Errorf("%s: no route grants another origin anything", k)
		}
	}
	pv := h.Values(PolicyHeader)
	if len(pv) != 1 {
		return fmt.Errorf("%d %s values", len(pv), PolicyHeader)
	}
	p := Policy(pv[0])
	allowed, ok := c.classTypes(rt, p)
	if !ok {
		return fmt.Errorf("class %q not allowed on %s", p, rt.Pattern)
	}
	cts := h.Values("Content-Type")
	mt := ""
	switch len(cts) {
	case 0:
		// A redirect, a 304, or a 204 may have no body to type; they
		// then carry none (Untyped).
		if !Untyped(status) {
			return fmt.Errorf("no Content-Type on a %d", status)
		}
	case 1:
		var err error
		if mt, _, err = mime.ParseMediaType(cts[0]); err != nil {
			return fmt.Errorf("Content-Type %q: %v", cts[0], err)
		}
		mt = strings.ToLower(mt)
		if !typeAllowed(allowed, mt) {
			return fmt.Errorf("%s not allowed as %q on %s", mt, p, rt.Pattern)
		}
	default:
		return fmt.Errorf("%d Content-Type values", len(cts))
	}
	if mt == "image/svg+xml" && p == PolicyData {
		return errors.New("SVG without a sandbox")
	}
	if _, form := rt.Types[PolicyCompose]; form && mt == "application/json" && !c.Phone {
		// A form's route answers JSON only to the phone's fetch (POST
		// /send, docs/phone-compose.md section 3): the desk's form and a
		// client daemon's never see it.
		return fmt.Errorf("JSON on %s off the phone", rt.Pattern)
	}
	if r != nil && status < 400 && (hasWorkerHeader(r) != rt.Worker || rt.Worker && !WorkerGate(r, c.Phone)) {
		return errors.New("a Service-Worker request answered off the worker route, or the worker route answered another")
	}
	if p == PolicyPhoneWorker && (!rt.Worker || rt.Pattern != PhoneWorkerPath || mt != "text/javascript") {
		return errors.New("the push worker's class off its route")
	}
	if p == PolicyPhoneShellWorker && (!rt.Worker || rt.Pattern != PhoneShellWorkerPath || mt != "text/javascript") {
		return errors.New("the shell worker's class off its route")
	}
	if mt == "image/svg+xml" && rt.Dest == DestSVGImage && r.Header.Get("Sec-Fetch-Dest") != "image" {
		return errors.New("SVG outside an image destination")
	}
	if rt.Dest == DestImage && status < 400 {
		switch {
		case status != http.StatusOK:
			return fmt.Errorf("a %d on an image route", status)
		case p != PolicyPart || !slices.Contains(rasterTypes, mt):
			return fmt.Errorf("%s as %q on an image route", mt, p)
		case r == nil || !ImageDest(r):
			return errors.New("an image to a destination that isn't one")
		case len(h.Values("Content-Range")) > 0:
			return errors.New("a range of an image")
		}
	}
	if rt.Dest == DestImage && status >= 400 && (p != PolicyData || mt != "text/plain") {
		// An error is the handler's text, never an image.
		return fmt.Errorf("a %d as %s under %q on an image route", status, mt, p)
	}
	if p == PolicyData && rt.Disposition == DispPart && status < 400 {
		return errors.New("a part as data: only its errors are")
	}
	if err := checkDisposition(rt, p, status, mt, h, c.Phone); err != nil {
		return err
	}
	_, err := c.location(rt, status, h, r)
	return err
}

func typeAllowed(allowed []string, mt string) bool {
	if slices.Contains(allowed, mt) {
		return true
	}
	// SVG is XML, which neuter catches: DestSVGImage is its rule.
	return slices.Contains(allowed, anyInert) && strings.Contains(mt, "/") && (!neuter(mt) || mt == "image/svg+xml")
}

// phone: the phone's answer, where inline is partInline's (never a PDF).
func checkDisposition(rt *Route, p Policy, status int, mt string, h http.Header, phone bool) error {
	ds := h.Values("Content-Disposition")
	bodiless := status == http.StatusNotModified || status == http.StatusNoContent
	part := rt.Disposition == DispPart && (p == PolicyPart || p == PolicyPDF) && !bodiless
	if !part {
		if len(ds) > 0 {
			return errors.New("unexpected Content-Disposition")
		}
		return nil
	}
	if len(ds) != 1 {
		return fmt.Errorf("%d Content-Disposition values on a part", len(ds))
	}
	disp, params, err := mime.ParseMediaType(ds[0])
	if err != nil {
		return fmt.Errorf("Content-Disposition %q: %v", ds[0], err)
	}
	switch disp {
	case "attachment":
	case "inline":
		if !partInline(mt, phone) {
			return fmt.Errorf("%s inline", mt)
		}
	default:
		return fmt.Errorf("Content-Disposition %q", disp)
	}
	if params["filename"] == "" {
		return errors.New("Content-Disposition without a filename")
	}
	return nil
}

// location checks a response's Location against the route's rule and
// returns what may be sent on: "" when there is none, the local target
// resolved against the origin, or the account's Gmail URL as validated.
func (c Checker) location(rt *Route, status int, h http.Header, r *http.Request) (string, error) {
	ls := h.Values("Location")
	redirect := RedirectStatus(status)
	if !redirect || rt.Location == LocNone {
		if len(ls) > 0 {
			return "", errors.New("unexpected Location")
		}
		if redirect {
			return "", fmt.Errorf("%d on a route that doesn't redirect", status)
		}
		return "", nil
	}
	if len(ls) != 1 {
		return "", fmt.Errorf("%d Location values", len(ls))
	}
	switch rt.Location {
	case LocGmail:
		email, ok := "", false
		if c.Email != nil {
			email, ok = c.Email(r.PathValue("account"))
		}
		if !ok || !validGmailURL(ls[0], email) {
			return "", fmt.Errorf("Location %q isn't the account's Gmail", ls[0])
		}
		return ls[0], nil
	default:
		base, err := url.Parse(c.Origin)
		if err != nil {
			return "", err
		}
		base = base.ResolveReference(&url.URL{Path: r.URL.Path, RawPath: r.URL.RawPath})
		return localLocation(ls[0], base)
	}
}

// gmailPrefix is gmailURL's fixed part for an account.
func gmailPrefix(email string) string {
	return "https://mail.google.com/mail/?authuser=" + url.QueryEscape(email) + "#all/"
}

// validGmailURL reports whether u is exactly what gmailURL produces for
// email: the fixed prefix and a hex message id, nothing else. A string
// comparison, so case, userinfo, ports, extra parameters or an encoded
// variant all fail.
func validGmailURL(u, email string) bool {
	if email == "" {
		return false
	}
	id, ok := strings.CutPrefix(u, gmailPrefix(email))
	return ok && gmailIDRE.MatchString(id)
}

// localLocation resolves a redirect's Location against base (the local
// origin and the request's path) and returns it if it stays on that
// origin. The raw value is held to more than the resolution: no scheme, no
// authority, no backslash, no control, space or non-ASCII byte, and no
// encoded slash or backslash, since browsers and URL parsers disagree on
// all of these at the edges.
func localLocation(loc string, base *url.URL) (string, error) {
	bad := func(why string) (string, error) { return "", fmt.Errorf("Location %q: %s", loc, why) }
	if loc == "" {
		return bad("empty")
	}
	for i := 0; i < len(loc); i++ {
		if c := loc[i]; c <= ' ' || c >= 0x7f || c == '\\' {
			return bad("backslash, space, control or non-ASCII byte")
		}
	}
	if low := strings.ToLower(loc); strings.Contains(low, "%2f") || strings.Contains(low, "%5c") {
		return bad("encoded slash")
	}
	if strings.HasPrefix(loc, "//") {
		return bad("authority")
	}
	u, err := url.Parse(loc)
	if err != nil {
		return bad(err.Error())
	}
	if u.Scheme != "" || u.Opaque != "" || u.User != nil || u.Host != "" {
		return bad("scheme or authority")
	}
	// A colon before the first slash would read as a scheme to a browser
	// even where url.Parse saw a path.
	if i := strings.IndexAny(loc, ":/?#"); i >= 0 && loc[i] == ':' {
		return bad("scheme")
	}
	out := base.ResolveReference(u)
	if out.Scheme != base.Scheme || out.Host != base.Host || out.User != nil {
		return bad("leaves the origin")
	}
	return out.String(), nil
}
