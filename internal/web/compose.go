package web

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"mime"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jmckible/pneu/internal/gmi"
	"github.com/jmckible/pneu/internal/notmuch"
)

const (
	maxSendBody  = 4 << 20
	addressTTL   = 10 * time.Minute
	maxAddresses = 20
	maxRefs      = 20 // References kept on a reply, newest last
	// SendWait bounds a send's wait for the account lock (a sync may hold
	// it for minutes); past it POST /send answers 503 and the draft stays.
	SendWait = 20 * time.Second
)

const (
	msgBusy       = "Sync in progress, try again in a moment."
	msgSentNoCopy = "Sent, but the local copy failed; check Sent in Gmail before retrying."
	// msgMaybeSent: the send log can't say whether Gmail has it (SendLog).
	// pneu never sends this draft id again.
	msgMaybeSent = "May have been sent: check Sent in Gmail. pneu won't send this draft again; to send it anyway, copy the text, discard the draft and start again."
	msgChanged   = "This draft was already sent, or may have been, with different content: check Sent in Gmail."
	msgSending   = "This message is already being sent."
	msgTooBig    = "Not sent: the message is over Gmail's 25 MB. Remove a file and send again."
	// msgClosed: the id was settled (POST /send/settle) with nothing sent
	// under it, and the send log refuses it for good.
	msgClosed = "Not sent: this draft was settled; send it again."
	// msgUnsure: the send log couldn't read every record at open, so it
	// can't tell a duplicate (SendLog.unsure); nothing fresh goes out.
	msgUnsure = "Not sent: pneu couldn't read its send log."
	// msgUnrecorded: the phone's answer when a rejection couldn't be
	// recorded durably: not terminal, the page settles.
	msgUnrecorded = "pneu couldn't record this send's outcome."
)

// ---- state -----------------------------------------------------------------

// composeState is the compose side's process memory: the address cache.
// Sends are the durable SendLog's. The zero value is ready.
type composeState struct {
	mu    sync.Mutex
	addrs map[string]addrCache // account -> recipients of sent mail
}

type addrCache struct {
	at   time.Time
	list []notmuch.AddressEntry
}

// ---- pages -----------------------------------------------------------------

type composeAccount struct {
	Name     string
	Label    string // "Name <email>"
	Addr     string // the address alone: the phone's "Cc/Bcc, From" row
	Selected bool
	ReadOnly bool // first pull still running: can't send yet
}

type composePage struct {
	Page
	Accounts   []composeAccount
	Account    string // selected account
	Locked     bool   // replying: the account is the one the original came from
	To         string
	Cc         string
	Bcc        string
	Subject    string
	Body       string
	InReplyTo  string // "<id>", as notmuch reply gives it
	References string
	MessageID  string // generated at render; POSTed back so a resubmit can't send twice
	Files      string // the manifest (parseManifest) as the form posted it, for a re-render
	QuoteFrom  string // original shown as HTML: /body URL the browser quotes from
	Beside     string // the thread replied to, /t/<account>/<thread>: the desk shows it beside the draft
	Forward    string // a forward's files as JSON ([]forwardFile), which the page copies into its outbox; "" when not a forward
	DraftKey   string // localStorage key: reply:<account>:<msgid>, forward:<account>:<msgid> or compose:<account>, the account it was opened under
	Err        string
}

// identity is the account's From: user.name from its notmuch config and
// its address. Never notmuch reply's From, which picks by the original's
// headers and so answers a cross-account message as the other account.
func (s *Server) identity(ctx context.Context, acct notmuch.Account) mail.Address {
	name, err := acct.UserName(ctx)
	if err != nil {
		log.Printf("compose %s: user.name: %v", acct.Name, err)
	}
	return mail.Address{Name: name, Address: acct.Email}
}

// displayAddr is "Name <addr>" as a person types it (no RFC 2047).
func displayAddr(name, addr string) string {
	if name == "" {
		return addr
	}
	if strings.ContainsAny(name, `()<>[]:;@\,."`) {
		name = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(name) + `"`
	}
	return name + " <" + addr + ">"
}

func (s *Server) composeAccounts(ctx context.Context, selected string) []composeAccount {
	out := make([]composeAccount, len(s.Accounts))
	for i, a := range s.Accounts {
		id := s.identity(ctx, a)
		out[i] = composeAccount{Name: a.Name, Label: displayAddr(id.Name, id.Address), Addr: id.Address, Selected: a.Name == selected, ReadOnly: s.readOnly(a.Name)}
	}
	return out
}

func (s *Server) renderCompose(w http.ResponseWriter, r *http.Request, status int, data composePage) {
	title := "Compose"
	if data.InReplyTo != "" || data.Forward != "" {
		title = data.Subject
	}
	data.Page = s.page(r, title, "", s.viewLabel()) // no list or thread to reconcile; labeled all the same
	data.Compose = true
	data.Accounts = s.composeAccounts(r.Context(), data.Account)
	// The app's no-referrer policy makes Chromium send "Origin: null" on a
	// form-navigation POST, which Auth rightly refuses (sandboxed frames send
	// null too). PolicyCompose's same-origin still sends nothing cross-site
	// and restores the real Origin on POST /send. Only this page is a form.
	usePolicy(w, PolicyCompose)
	data.Locked = data.InReplyTo != ""
	data.Beside = s.besidePath(r, data)
	if data.MessageID == "" {
		data.MessageID = newMessageID()
	}
	if data.DraftKey == "" {
		data.DraftKey = draftKey(data.Account, data.InReplyTo)
	}
	s.render(w, status, "compose", data)
}

// besidePath is the path of the thread a reply answers, which the desk's
// page shows beside the draft (app.js "the thread beside a reply"); "" for
// a new message, on the phone, and when notmuch has no thread to name. The
// reply is whole without it, so a failure is only logged.
func (s *Server) besidePath(r *http.Request, data composePage) string {
	id := strings.TrimSuffix(strings.TrimPrefix(data.InReplyTo, "<"), ">")
	acct, ok := s.byName[data.Account]
	if _, phone := phoneOf(r); phone || !ok || !validID(id) {
		return ""
	}
	thread, err := acct.ThreadOf(r.Context(), id)
	if err != nil {
		log.Printf("compose %s: thread of the original: %v", acct.Name, err)
		return ""
	}
	if !threadIDRE.MatchString(thread) {
		return ""
	}
	return "/t/" + url.PathEscape(acct.Name) + "/" + thread
}

func draftKey(account, inReplyTo string) string {
	if inReplyTo != "" {
		return "reply:" + account + ":" + strings.TrimSuffix(strings.TrimPrefix(inReplyTo, "<"), ">")
	}
	return "compose:" + account
}

// forwardKey is the draft key of a forward of message id: its own, so it
// never takes the place of a reply to that message or of a new one.
func forwardKey(account, id string) string { return "forward:" + account + ":" + id }

// isForwardKey reports whether key is some message's forwardKey under account.
func isForwardKey(key, account string) bool {
	id, ok := strings.CutPrefix(key, forwardKey(account, ""))
	return ok && validID(id)
}

// reply handles GET /reply/{account}/{msgid}[?all=1].
func (s *Server) reply(w http.ResponseWriter, r *http.Request) {
	acct, ok := s.account(r)
	id := r.PathValue("msgid")
	if !ok || !validID(id) {
		http.NotFound(w, r)
		return
	}
	rep, err := acct.Reply(r.Context(), id, r.URL.Query().Get("all") == "1")
	if errors.Is(err, notmuch.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Printf("reply %s/%s: %v", acct.Name, id, err)
		http.Error(w, "notmuch failed", http.StatusInternalServerError)
		return
	}
	if rep.Original.ID != id {
		http.NotFound(w, r)
		return
	}
	h := rep.Headers
	data := composePage{
		Account: acct.Name,
		To:      h.To,
		Cc:      h.Cc,
		Subject: h.Subject,
	}
	data.InReplyTo, data.References = replyRefs(h, id)
	quote, html := quoteOf(&rep.Original)
	data.Body = "\n\n" + attribution(&rep.Original) + "\n" + quote
	if html {
		data.QuoteFrom = "/body/" + url.PathEscape(acct.Name) + "/" + url.PathEscape(id)
	}
	s.renderCompose(w, r, http.StatusOK, data)
}

// replyRefs takes In-Reply-To and References from notmuch reply, keeping
// only well-formed <msg-id> tokens (the original's headers are the sender's
// to mangle; one stray word must not make the reply unsendable), the last
// maxRefs of References. In-Reply-To falls back to the original's id; it is
// never empty, so the page stays locked to the account.
func replyRefs(h notmuch.ReplyHeaders, id string) (inReplyTo, refs string) {
	toks := msgIDTokenRE.FindAllString(h.References, -1)
	if len(toks) > maxRefs {
		toks = toks[len(toks)-maxRefs:]
	}
	inReplyTo = "<" + id + ">"
	if t := msgIDTokenRE.FindString(h.InReplyTo); t != "" {
		inReplyTo = t
	}
	return inReplyTo, strings.Join(toks, " ")
}

// forwardFile is a file of the message a forward carries, as its page is
// given it: From is the part's path, which under the draft's outbox copies
// it there (outboxCopy). Size is about what it will be; the copy's answer
// says.
type forwardFile struct {
	From string `json:"from"`
	Name string `json:"name"`
	Type string `json:"type"`
	Size int64  `json:"size"`
}

// forward handles GET /forward/{account}/{msgid}: a new message with the
// original's text under a header block, unquoted, and its files. It has no
// In-Reply-To, so it starts a thread of its own and From can be changed.
// The files are only named here: the page asks for the copies by POST, once
// it knows it has no draft of this forward already.
func (s *Server) forward(w http.ResponseWriter, r *http.Request) {
	acct, m, ok := s.message(w, r)
	if !ok {
		return
	}
	plain, html := textOf(&m)
	// A header's own line break (an encoded one decodes to it) would end
	// the block early.
	h := map[string]string{}
	for k, v := range m.Headers {
		h[k] = strings.Join(strings.Fields(v), " ")
	}
	data := composePage{
		Account:  acct.Name,
		Subject:  forwardSubject(h["Subject"]),
		Body:     "\n" + forwardHeader(h) + forwardText(plain),
		DraftKey: forwardKey(acct.Name, m.ID),
	}
	base := url.PathEscape(acct.Name) + "/" + url.PathEscape(m.ID)
	if html {
		data.QuoteFrom = "/body/" + base
	}
	files := []forwardFile{}
	for _, a := range analyze(&m).Attachments {
		size := int64(0)
		if p := findPart(&m, a.Part); p != nil {
			if size = p.ContentLength; strings.EqualFold(p.ContentTransferEncoding, "base64") {
				size = size / 4 * 3
			}
		}
		files = append(files, forwardFile{From: "/part/" + base + "/" + strconv.Itoa(a.Part), Name: fileName(a.Name), Type: fileType(a.Type), Size: size})
	}
	b, err := json.Marshal(files)
	if err != nil {
		http.Error(w, "forward failed", http.StatusInternalServerError)
		return
	}
	data.Forward = string(b)
	s.renderCompose(w, r, http.StatusOK, data)
}

var (
	forwardedRE = regexp.MustCompile(`(?i)^fwd?\s*:`)
	repliedRE   = regexp.MustCompile(`(?i)^(?:re\s*:\s*)+`)
)

// forwardSubject is "Fwd: " and the subject, one prefix in all.
func forwardSubject(s string) string {
	if forwardedRE.MatchString(s) {
		return s
	}
	return strings.TrimSpace("Fwd: " + repliedRE.ReplaceAllString(s, ""))
}

// forwardText is the original's text/plain as a forward carries it: whole,
// its signature too, since it is the message and not a quote of it.
func forwardText(s string) string {
	s = strings.TrimRight(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n"), "\n \t")
	if s == "" {
		return ""
	}
	return s + "\n"
}

// replyAllAdds reports whether Reply All to a message with headers h would
// reach anyone Reply wouldn't, by notmuch reply's own rule: of the sender
// (Reply-To, unless it only repeats a recipient, as a list's does; else
// From), To, Cc and Bcc, Reply takes the first that names anyone but me,
// and Reply All takes them all. A list that can't be read counts as more.
func replyAllAdds(h map[string]string, mine []string) bool {
	bad := false
	addrs := func(k string) []string {
		if strings.TrimSpace(h[k]) == "" {
			return nil
		}
		as, err := mail.ParseAddressList(h[k])
		if err != nil {
			// "undisclosed-recipients:;" is an empty group, and nobody.
			bad = bad || strings.Contains(h[k], "@")
			return nil
		}
		out := make([]string, len(as))
		for i, a := range as {
			out[i] = strings.ToLower(a.Address)
		}
		return out
	}
	to, cc := addrs("To"), addrs("Cc")
	sender := addrs("Reply-To")
	if len(sender) == 0 || len(sender) == 1 && (slices.Contains(to, sender[0]) || slices.Contains(cc, sender[0])) {
		sender = addrs("From")
	}
	var reply []string
	for _, list := range [][]string{sender, to, cc, addrs("Bcc")} {
		list = slices.DeleteFunc(list, func(a string) bool {
			return slices.ContainsFunc(mine, func(m string) bool { return strings.EqualFold(m, a) })
		})
		if reply == nil && len(list) > 0 {
			reply = list
			continue
		}
		if slices.ContainsFunc(list, func(a string) bool { return !slices.Contains(reply, a) }) {
			return true
		}
	}
	return bad
}

// compose handles GET /compose[?account=name].
func (s *Server) compose(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("account")
	if _, ok := s.byName[name]; !ok && len(s.Accounts) > 0 {
		name = s.Accounts[0].Name
	}
	s.renderCompose(w, r, http.StatusOK, composePage{Account: name})
}

// attribution is the line above the quote, in Gmail's form
// "On <date> Name <addr> wrote:", the one clients look for.
func attribution(m *notmuch.Message) string {
	name, addr := splitAddress(m.Headers["From"])
	who := "someone"
	switch {
	case name != "" && addr != "":
		who = name + " <" + addr + ">"
	case addr != "":
		who = "<" + addr + ">"
	case name != "":
		who = name
	}
	return "On " + longDate(time.Unix(m.Timestamp, 0).Local()) + " " + who + " wrote:"
}

// quoteOf quotes the original's text/plain body. html says the original is
// shown as HTML: a reply quotes what was shown, and a sender's text part can
// be something else (markdown, escapes, notes of every link), which also
// keeps Gmail from folding the quote. The server has no HTML parser, so the
// browser quotes from the sanitized DOM in place of this text, which stays
// when it can't.
func quoteOf(m *notmuch.Message) (quote string, html bool) {
	plain, html := textOf(m)
	return quoteText(plain), html
}

// textOf is the original's text/plain body, "" for none, and whether it is
// shown as HTML.
func textOf(m *notmuch.Message) (text string, html bool) {
	var plain *notmuch.Part
	var walk func(parts []notmuch.Part)
	walk = func(parts []notmuch.Part) { // multiparts only: never into an embedded message
		for i := range parts {
			p := &parts[i]
			if plain != nil {
				return
			}
			switch ct := lowerType(p); {
			case strings.HasPrefix(ct, "multipart/"):
				walk(p.Children)
			case isAttachment(p):
			case ct == "text/plain" && p.HasContent:
				plain = p
			}
		}
	}
	walk(m.Body)
	if b := chooseBody(m.Body); b != nil {
		html = lowerType(b) == "text/html"
	}
	if plain == nil {
		return "", html
	}
	return plain.Content, html
}

func quoteText(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	if i := strings.Index(s, "\n-- \n"); i >= 0 {
		s = s[:i]
	} else if strings.HasPrefix(s, "-- \n") {
		s = ""
	}
	s = strings.TrimRight(s, "\n \t")
	if s == "" {
		return ""
	}
	var b strings.Builder
	for line := range strings.SplitSeq(s, "\n") {
		line = dropPhoneNotes(strings.TrimRight(line, " \t")) // format=flowed soft breaks become hard
		if line == "" {
			b.WriteString(">\n")
		} else {
			b.WriteString("> " + line + "\n")
		}
	}
	return b.String()
}

// phoneNoteRE is an HTML-to-text converter's note of a tel: link's target,
// as Gmail writes it: "651-379-2240 <(651)%20379-2240>".
var (
	phoneNoteRE = regexp.MustCompile(`\s*<(?:tel:)?[-+().\d]*(?:(?:%20|\s)[-+().\d]*)*>`)
	phoneTailRE = regexp.MustCompile(`[-+().\d][-+().\d ]*$`)
)

// dropPhoneNotes removes each phone note that only repeats the number before
// it. Gmail links a bare number in our HTML quote, and its own text part then
// notes the link again, so every round trip added one; a quote that no
// longer matches the earlier messages breaks Gmail's fold.
func dropPhoneNotes(line string) string {
	if !strings.Contains(line, "<") {
		return line
	}
	digits := func(s string) string {
		return strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, strings.ReplaceAll(s, "%20", ""))
	}
	var b strings.Builder
	last := 0
	for _, m := range phoneNoteRE.FindAllStringIndex(line, -1) {
		b.WriteString(line[last:m[0]])
		last = m[0]
		note, num := digits(line[m[0]:m[1]]), digits(phoneTailRE.FindString(b.String()))
		if len(note) >= 7 && len(num) >= 7 && (strings.HasSuffix(note, num) || strings.HasSuffix(num, note)) {
			last = m[1]
		}
	}
	b.WriteString(line[last:])
	return b.String()
}

// ---- send ------------------------------------------------------------------

// sendAnswer is POST /send's answer on the phone when it asks for JSON,
// and POST /send/settle's (docs/phone-compose.md, sections 2 and 3).
type sendAnswer struct {
	State string `json:"state"`
	Dest  string `json:"dest,omitempty"`
	Error string `json:"error,omitempty"`
	At    int64  `json:"at,omitempty"` // duplicate: the blocker's reservation, Unix seconds
	ID    string `json:"id,omitempty"` // not-sent from a settle: the draft's id from now on
}

// sendJSON reports whether r is the phone's fetch of POST /send, which is
// answered JSON: only on the phone listener and only with exactly one
// Accept field, exactly application/json. The desk's and a client
// daemon's answers are the form's.
func sendJSON(r *http.Request) bool {
	_, phone := phoneOf(r)
	accept := r.Header.Values("Accept")
	return phone && len(accept) == 1 && accept[0] == "application/json"
}

// formBody reports whether r's body is declared URL-encoded.
func formBody(r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mt == "application/x-www-form-urlencoded"
}

// sendForm is the compose form as posted to /send or /send/settle.
func (s *Server) sendForm(f url.Values) composePage {
	data := composePage{
		Account:    f.Get("account"),
		To:         f.Get("to"),
		Cc:         f.Get("cc"),
		Bcc:        f.Get("bcc"),
		Subject:    f.Get("subject"),
		Body:       f.Get("body"),
		InReplyTo:  strings.TrimSpace(f.Get("in_reply_to")),
		References: strings.TrimSpace(f.Get("references")),
		MessageID:  f.Get("message_id"),
		Files:      f.Get("files"),
	}
	// The draft stays where it was opened, whatever From says now: under the
	// new account's key it would overwrite that account's own.
	if key := f.Get("draft_key"); slices.ContainsFunc(s.Accounts, func(a notmuch.Account) bool {
		return key == draftKey(a.Name, data.InReplyTo) || data.InReplyTo == "" && isForwardKey(key, a.Name)
	}) {
		data.DraftKey = key
	}
	if !generatedIDRE.MatchString(data.MessageID) {
		data.MessageID = ""
	}
	return data
}

// duplicateMsg is the refusal of a message identical to one reserved at
// at, in the server's zone.
func (s *Server) duplicateMsg(at time.Time) string {
	at, now := at.In(time.Local), s.now().In(time.Local)
	when := "at " + at.Format("3:04 PM")
	ay, am, ad := at.Date()
	ny, nm, nd := now.Date()
	if time.Date(ay, am, ad, 0, 0, 0, 0, time.Local).Before(time.Date(ny, nm, nd, 0, 0, 0, 0, time.Local)) {
		when = "yesterday " + when
	}
	return "Not sent: you sent this message " + when + ", or it may have gone. Change something to send it again."
}

// send handles POST /send. The draft id is the form's message_id: minted
// at render, kept with the draft by compose.js, so a resubmit, or the same
// draft reopened, is the same send. The send log (SendLog) holds each id's
// reservation and result, keyed to the hash of what was sent, and refuses
// a fresh id whose content another id sent within dupWindow.
func (s *Server) send(w http.ResponseWriter, r *http.Request) {
	_, phone := phoneOf(r)
	asJSON := sendJSON(r)
	if phone && !formBody(r) {
		if asJSON {
			tagJSON(w, http.StatusUnsupportedMediaType, sendAnswer{State: "refused", Error: "bad form"})
		} else {
			http.Error(w, "bad form", http.StatusUnsupportedMediaType)
		}
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxSendBody)
	if err := r.ParseForm(); err != nil {
		if asJSON {
			tagJSON(w, http.StatusBadRequest, sendAnswer{State: "refused", Error: "bad form"})
		} else {
			http.Error(w, "bad form", http.StatusBadRequest)
		}
		return
	}
	data := s.sendForm(r.PostForm)
	fail := func(status int, msg string) {
		data.Err = msg
		s.renderCompose(w, r, status, data)
	}
	// reply answers JSON a, or the form with msg.
	reply := func(status int, a sendAnswer, msg string) {
		if asJSON {
			tagJSON(w, status, a)
			return
		}
		fail(status, msg)
	}
	// refuse: nothing was looked up, and the page keeps the id it had.
	refuse := func(status int, msg string) { reply(status, sendAnswer{State: "refused", Error: msg}, msg) }
	acct, ok := s.byName[data.Account]
	if !ok {
		data.Account = ""
		if len(s.Accounts) > 0 {
			data.Account = s.Accounts[0].Name
		}
		refuse(http.StatusBadRequest, "Unknown account.")
		return
	}
	if s.readOnly(acct.Name) {
		// gmi send needs the account's lock, which its first pull holds.
		refuse(http.StatusConflict, readOnlyMsg(acct.Name)+".")
		return
	}
	if data.MessageID == "" {
		if phone {
			// Never silently replaced on the phone: the page's pending id
			// would name a send that isn't this one.
			refuse(http.StatusBadRequest, "Bad Message-ID.")
			return
		}
		data.MessageID = newMessageID()
	}
	box, ok := boxOf(r.PostForm, data.MessageID)
	if !ok {
		refuse(http.StatusBadRequest, "Bad outbox.")
		return
	}
	out, err := prepareMessage(data)
	if err != nil {
		refuse(http.StatusBadRequest, err.Error())
		return
	}
	if s.Syncer == nil {
		refuse(http.StatusServiceUnavailable, "Sending is unavailable: no sync engine.")
		return
	}
	if s.Sends == nil {
		// Never a send nothing could deduplicate.
		refuse(http.StatusServiceUnavailable, "Sending is unavailable: no send log.")
		return
	}
	from := s.identity(r.Context(), acct)
	// What the goroutine below needs of r, read here: r is the handler's.
	window, id, inReplyTo := windowFrom(r), data.MessageID, data.InReplyTo
	logged := func(ctx context.Context) sendResult {
		return s.sendLogged(ctx, window, id, box, inReplyTo, acct, out, from)
	}
	var res sendResult
	if !phone {
		res = logged(r.Context())
	} else {
		// On the phone the send runs apart from the request, which a
		// closed connection (iOS suspending the app, the listener's Close)
		// ends at once: the send goes on to its end and records its
		// result, and the page settles (docs/phone-compose.md, section 2).
		// The desk waits as it always has.
		done := make(chan sendResult, 1)
		ctx := r.Context()
		go func() {
			defer func() {
				if p := recover(); p != nil {
					log.Printf("send %s %s: the send panicked", acct.Name, id)
					done <- sendResult{panicked: p}
				}
			}()
			done <- logged(ctx)
		}()
		select {
		case res = <-done:
		case <-ctx.Done():
			http.Error(w, "the request went away", http.StatusServiceUnavailable)
			return
		}
	}
	if res.panicked != nil {
		panic(res.panicked)
	}
	if res.retry {
		w.Header().Set("Retry-After", "10")
	}
	switch {
	case res.sent && asJSON:
		tagJSON(w, http.StatusOK, res.answer)
	case res.sent:
		http.Redirect(w, r, res.answer.Dest+sentFragment, http.StatusSeeOther)
	case res.unrecorded && asJSON:
		// Not terminal: the reservation may still stand, so the id isn't
		// known to be free. The page keeps it and settles.
		tagJSON(w, http.StatusServiceUnavailable, sendAnswer{State: "refused", Error: msgUnrecorded})
	default:
		reply(res.status, res.answer, res.msg)
	}
}

// sendGate admits sends (sendLogged, from before the reservation to the
// end) until the server stops them, and counts those it admitted.
type sendGate struct {
	mu      sync.Mutex
	stopped time.Time // zero: admitting
	running int
	// idle is made by the stop and closed once none is running: after
	// the stop running only falls, so it reaches 0 once.
	idle chan struct{}
}

// enter admits a send, or reports false once the gate is stopped.
func (g *sendGate) enter() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.stopped.IsZero() {
		return false
	}
	g.running++
	return true
}

func (g *sendGate) leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.running--; g.running == 0 && g.idle != nil {
		close(g.idle)
	}
}

// StopSends begins shutdown for sends: from now no fresh reservation is
// made (the phone's answer is refused, not terminal; the desk's the busy
// words), and a found record is answered as ever. Again is harmless.
func (s *Server) StopSends() {
	g := &s.sendGate
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped.IsZero() {
		g.stopped, g.idle = time.Now(), make(chan struct{})
		if g.running == 0 {
			close(g.idle)
		}
	}
}

// CloseSends stops sends, waits for every one admitted to end (its result
// recorded, its files dropped, the view bumped) until wait after
// StopSends, and then closes the send log, releasing sends.lock. wait is
// no shorter than a send's whole life: the account lock's wait, gmi's own
// timeout, and the recording. A send still running past it finds the log
// closed, and its reservation reads unknown.
func (s *Server) CloseSends(wait time.Duration) error {
	s.StopSends()
	g := &s.sendGate
	g.mu.Lock()
	idle, until := g.idle, g.stopped.Add(wait)
	g.mu.Unlock()
	select {
	case <-idle:
	default:
		t := time.NewTimer(time.Until(until))
		defer t.Stop()
		select {
		case <-idle:
		case <-t.C:
			log.Printf("pneu: a send outlasted the shutdown's wait; the send log closes under it")
		}
	}
	if s.Sends == nil {
		return nil
	}
	return s.Sends.Close()
}

// sendResult is what sendLogged decided, for the handler to write: the
// phone's JSON answer and the form's banner under one status, or a sent
// message (the desk's 303, the phone's 200).
type sendResult struct {
	status int
	answer sendAnswer
	msg    string
	sent   bool // accepted, fresh or replayed: answer.Dest is where it went
	retry  bool // Retry-After: 10
	// unrecorded: a rejection whose record didn't durably land; the form
	// still shows msg, but the phone's answer can't be not-sent.
	unrecorded bool
	panicked   any
}

// sendLogged is POST /send from the reservation on: answered from the
// record, or sent and recorded, the draft's files loaded from box and
// dropped from it once Gmail has them. ctx bounds only the wait for the account
// lock; once gmi starts the send runs to its end whatever becomes of ctx.
// The whole of it is inside the server's send gate (StopSends,
// CloseSends): once shutdown has begun no fresh reservation is made, and
// one made before is joined, result, files and view bump included, before
// the log closes.
func (s *Server) sendLogged(ctx context.Context, window, id, box, inReplyTo string, acct notmuch.Account, out outgoing, from mail.Address) sendResult {
	answer := func(status int, a sendAnswer, msg string) sendResult {
		return sendResult{status: status, answer: a, msg: msg}
	}
	admitted := s.sendGate.enter()
	if admitted {
		defer s.sendGate.leave()
	}
	hash := out.hash(acct.Name)
	rec, fresh, err := s.Sends.reserveIf(admitted, id, acct.Name, hash, out.content(acct.Name))
	var dup *errDuplicate
	switch {
	case errors.Is(err, errInFlight):
		return answer(http.StatusConflict, sendAnswer{State: "sending"}, msgSending)
	case errors.Is(err, errStopping):
		// Not terminal on the phone: nothing was written, and the page
		// keeps its id and settles.
		res := answer(http.StatusServiceUnavailable, sendAnswer{State: "refused", Error: msgBusy}, msgBusy)
		res.retry = true
		return res
	case errors.As(err, &dup):
		msg := s.duplicateMsg(dup.At)
		return answer(http.StatusConflict, sendAnswer{State: "duplicate", Error: msg, At: dup.At.Unix()}, msg)
	case errors.Is(err, errUnsure):
		return answer(http.StatusServiceUnavailable, sendAnswer{State: "refused", Error: msgUnsure}, msgUnsure)
	case err != nil:
		log.Printf("send %s %s: send log: %v", acct.Name, id, err)
		msg := "Not sent: pneu couldn't record the send."
		return answer(http.StatusInternalServerError, sendAnswer{State: "refused", Error: msg}, msg)
	case !fresh:
		// Answered from the record, never by sending.
		defer s.Sends.release(id)
		switch {
		case rec.Result == sendClosed:
			return answer(http.StatusConflict, sendAnswer{State: "closed"}, msgClosed)
		case rec.Hash != hash:
			return answer(http.StatusConflict, sendAnswer{State: "changed", Error: msgChanged}, msgChanged)
		case rec.Result == sendAccepted:
			return sendResult{sent: true, answer: sendAnswer{State: "sent", Dest: rec.Dest}} // resubmit of a sent message
		case rec.Result == sendNoCopy:
			return answer(http.StatusConflict, sendAnswer{State: "sent-no-copy"}, msgSentNoCopy)
		default: // sendUnknown, or a reservation with no result: the server stopped mid-send
			return answer(http.StatusConflict, sendAnswer{State: "maybe"}, msgMaybeSent)
		}
	}

	// Fresh: this request holds the id until its result is recorded, which
	// releases it. A panic before then (gmi's Send, the outbox) releases it
	// here instead, once, and leaves the reservation: unknown, never
	// resent, and a settle answers maybe.
	held := true
	defer func() {
		if held {
			s.Sends.release(id)
		}
	}()
	record := func(result, dest string) error {
		held = false
		return s.Sends.record(rec, result, dest)
	}

	// Only now are the files looked at: a repeat was answered above whatever
	// has become of them. gmi hasn't started, so the id is free again, once
	// its rejection is on disk.
	reject := func(status int, msg string) sendResult {
		res := answer(status, sendAnswer{State: "not-sent", Error: msg}, msg)
		res.unrecorded = record(sendRejected, "") != nil
		return res
	}
	if len(out.files) > 0 {
		if s.Outbox == nil {
			return reject(http.StatusServiceUnavailable, "Sending files is unavailable: no outbox.")
		}
		switch bad, err := s.Outbox.load(box, out.files); {
		case errors.Is(err, errFilesBig):
			return reject(http.StatusRequestEntityTooLarge, msgTooBig)
		case errors.Is(err, errFileGone):
			return reject(http.StatusConflict, "Not sent: pneu no longer has “"+bad.name+"”. Remove it, attach it again and send.")
		case err != nil:
			log.Printf("send %s %s: a file: %s", acct.Name, id, causeOf(err))
			return reject(http.StatusInternalServerError, "Not sent: pneu couldn't read “"+bad.name+"”.")
		}
	}
	msg := out.render(from, s.now())
	if len(msg) > maxMessageBytes {
		return reject(http.StatusRequestEntityTooLarge, msgTooBig)
	}

	// ctx bounds only the wait for the account lock (a sync may hold it);
	// once gmi starts, the send runs to completion.
	wait := s.SendWait
	if wait <= 0 {
		wait = SendWait
	}
	lockCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if res, err := s.Syncer.Send(lockCtx, acct.Name, bytes.NewReader(msg)); err != nil {
		log.Printf("send %s %s: %v", acct.Name, id, err)
		switch {
		case errors.Is(err, gmi.ErrBusy):
			// gmi never started.
			r := reject(http.StatusServiceUnavailable, msgBusy)
			r.retry = true
			return r
		case res.Accepted():
			// Gmail has it: never resent. Pull so the sent copy shows up.
			record(sendNoCopy, "")
			s.dropFiles(box)
			s.Syncer.SyncNow(acct.Name)
			return answer(http.StatusBadGateway, sendAnswer{State: "sent-no-copy"}, msgSentNoCopy)
		case res.NotSent():
			return reject(http.StatusBadGateway, "Not sent: "+err.Error())
		default:
			// gmi got as far as the API call and failed without saying
			// whether Gmail took it. Pull: a sent copy may turn up in Sent.
			record(sendUnknown, "")
			s.Syncer.SyncNow(acct.Name)
			return answer(http.StatusBadGateway, sendAnswer{State: "maybe"}, msgMaybeSent)
		}
	}
	dest := "/"
	var threads []ThreadRef // a new message's thread is new: unknown, so every page refreshes
	if inReplyTo != "" {
		// lieer stores the sent copy itself, so it is usually in the thread
		// already; the original's thread is the one to show either way.
		orig := strings.TrimSuffix(strings.TrimPrefix(inReplyTo, "<"), ">")
		if t, err := acct.ThreadOf(context.WithoutCancel(ctx), orig); err != nil {
			log.Printf("send %s: thread of %s: %v", acct.Name, orig, err)
		} else if t != "" {
			dest = "/t/" + url.PathEscape(acct.Name) + "/" + url.PathEscape(t)
			threads = []ThreadRef{{acct.Name, t}}
		}
	}
	record(sendAccepted, dest)
	s.dropFiles(box)
	// The sent copy is in the database now: Sent and the thread show it.
	s.viewChanged(window, threads)
	return sendResult{sent: true, answer: sendAnswer{State: "sent", Dest: dest}}
}

// settle handles POST /send/settle (docs/phone-compose.md, section 2):
// the form as /send takes it, prepared as /send prepares it up to the
// hash, and the send log's answer for that draft as it stands. It never
// sends and never touches the outbox: the draft's files stay under its
// box (the form's outbox), whatever id it goes on with. An id with
// nothing sent under it is closed, so a late POST /send of it is refused
// at its reservation, and the answer carries the id the draft goes on
// with. The form's outbox isn't read: the hash doesn't carry it, so the
// answer is the same with or without it. A form that doesn't prepare
// still settles by its id: it
// can match nothing that went out, so it closes only an id nothing went
// out under, and a validation refusal whose answer was lost doesn't hold
// the draft for good.
func (s *Server) settle(w http.ResponseWriter, r *http.Request) {
	refuse := func(status int, msg string) { tagJSON(w, status, sendAnswer{State: "refused", Error: msg}) }
	if !formBody(r) {
		refuse(http.StatusUnsupportedMediaType, "bad form")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxSendBody)
	if err := r.ParseForm(); err != nil {
		refuse(http.StatusBadRequest, "bad form")
		return
	}
	data := s.sendForm(r.PostForm)
	acct, ok := s.byName[data.Account]
	switch {
	case !ok:
		refuse(http.StatusBadRequest, "Unknown account.")
		return
	case s.readOnly(acct.Name):
		refuse(http.StatusConflict, readOnlyMsg(acct.Name)+".")
		return
	case data.MessageID == "":
		refuse(http.StatusBadRequest, "Bad Message-ID.")
		return
	}
	hash := "" // the form didn't prepare: settled by its id alone
	if out, err := prepareMessage(data); err == nil {
		hash = out.hash(acct.Name)
	}
	if s.Sends == nil {
		refuse(http.StatusServiceUnavailable, "Sending is unavailable: no send log.")
		return
	}
	rec, state, err := s.Sends.settle(data.MessageID, acct.Name, hash)
	if err != nil {
		// No answer, never not-sent: the page asks again.
		log.Printf("settle %s %s: send log: %v", acct.Name, data.MessageID, err)
		refuse(http.StatusServiceUnavailable, "pneu couldn't read the send log.")
		return
	}
	a := sendAnswer{State: state}
	switch state {
	case settleSent:
		a.Dest = rec.Dest
	case settleNotSent:
		a.ID = newMessageID()
	}
	tagJSON(w, http.StatusOK, a)
}

// dropFiles clears a sent message's box: Gmail has the files.
func (s *Server) dropFiles(box string) {
	if s.Outbox != nil {
		s.Outbox.drop(box)
	}
}

// boxOf is the outbox a send loads the draft's files from: the form's
// outbox, exactly 32 lowercase hex digits, the draft's first id's
// (docs/compose-files.md, "Where the bytes live"), else, absent as on the
// desk, the id's own. A field present any other way is refused.
func boxOf(f url.Values, messageID string) (string, bool) {
	v, ok := f["outbox"]
	if !ok {
		return draftOf(messageID), true
	}
	if len(v) != 1 || !draftDirRE.MatchString(v[0]) {
		return "", false
	}
	return v[0], true
}

// sentFragment marks the send's own redirect: compose.js deletes the draft
// only on a page reached this way (and strips it from the URL).
const sentFragment = "#sent"

var (
	// msgIDRE is one <msg-id> with nothing that could break a header.
	msgIDRE      = regexp.MustCompile(`^<[^<>\s]{1,995}>$`)
	msgIDTokenRE = regexp.MustCompile(`<[^<>\s]{1,995}>`)
	// generatedIDRE takes any host, not newMessageID's one: ids minted
	// before the host was fixed carry the machine's name, a draft keeps
	// its id, and one refused here would be replaced, a fresh send of a
	// message that may have gone out.
	generatedIDRE = regexp.MustCompile(`^<[0-9a-f]{32}@pneu\.[A-Za-z0-9.-]{1,253}>$`)
)

// newMessageID's host is fixed. The header goes to every recipient, so it
// names neither this machine nor an account: From can change after the id
// is minted, and the id would then carry another account's domain.
func newMessageID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return "<" + hex.EncodeToString(b) + "@pneu.localhost>"
}

// outgoing is a message as the form gave it, validated and normalized:
// everything sent but the From identity, the Date and the MIME boundary.
type outgoing struct {
	to, cc, bcc string // header values, each address re-serialized
	subject     string // encoded
	inReplyTo   string
	refs        string
	messageID   string
	body        string    // line ends normalized to \n
	files       []outFile // the attached, and the inline the body places
}

// buildMessage renders the RFC 5322 message gmi sends. Errors are the
// user's to fix (shown on the re-rendered form).
func buildMessage(from mail.Address, d composePage, now time.Time) ([]byte, error) {
	o, err := prepareMessage(d)
	if err != nil {
		return nil, err
	}
	return o.render(from, now), nil
}

// prepareMessage validates the form and normalizes what will be sent.
func prepareMessage(d composePage) (outgoing, error) {
	var rcpt int
	lists := map[string]string{}
	for _, f := range []struct{ name, value string }{{"To", d.To}, {"Cc", d.Cc}, {"Bcc", d.Bcc}} {
		addrs, err := parseList(f.value)
		if err != nil {
			return outgoing{}, fmt.Errorf("%s: %v", f.name, err)
		}
		rcpt += len(addrs)
		strs := make([]string, len(addrs))
		for i, a := range addrs {
			strs[i] = headerAddr(a)
		}
		lists[f.name] = strings.Join(strs, ", ")
	}
	if rcpt == 0 {
		return outgoing{}, errors.New("No recipients.")
	}
	if d.InReplyTo != "" && !msgIDRE.MatchString(d.InReplyTo) {
		return outgoing{}, errors.New("Bad In-Reply-To.")
	}
	refs := strings.Fields(d.References)
	for _, ref := range refs {
		if !msgIDRE.MatchString(ref) {
			return outgoing{}, errors.New("Bad References.")
		}
	}
	if !generatedIDRE.MatchString(d.MessageID) {
		return outgoing{}, errors.New("Bad Message-ID.")
	}
	files, err := parseManifest(d.Files)
	if err != nil {
		return outgoing{}, err
	}
	body := strings.ReplaceAll(strings.ReplaceAll(d.Body, "\r\n", "\n"), "\r", "\n")
	return outgoing{
		to: lists["To"], cc: lists["Cc"], bcc: lists["Bcc"],
		subject:   encodeSubject(d.Subject),
		inReplyTo: d.InReplyTo,
		refs:      strings.Join(refs, " "),
		messageID: d.MessageID,
		body:      body,
		files:     placedFiles(body, files),
	}, nil
}

// hash is the send log's key for what goes out from account: each field
// length-prefixed, so no two different messages share an encoding. The
// files are as the manifest has them, and add nothing when there are none:
// a record an earlier build wrote still matches its draft.
func (o outgoing) hash(account string) string {
	h := sha256.New()
	fields := []string{account, o.to, o.cc, o.bcc, o.subject, o.inReplyTo, o.refs, o.messageID, o.body}
	for _, f := range o.files {
		place := "attachment"
		if f.inline {
			place = "inline"
		}
		fields = append(fields, f.id, f.name, f.typ, place)
	}
	for _, f := range fields {
		fmt.Fprintf(h, "%d:%s\n", len(f), f)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// content is the duplicate index's key for what goes out from account
// (docs/phone-compose.md, section 5): hash's fields without the
// Message-ID, so the same words to the same people from the same account
// are the same message whatever draft they came from.
func (o outgoing) content(account string) string {
	h := sha256.New()
	fields := []string{"pneu-content", account, o.to, o.cc, o.bcc, o.subject, o.inReplyTo, o.refs, o.body}
	for _, f := range o.files {
		place := "attachment"
		if f.inline {
			place = "inline"
		}
		fields = append(fields, f.id, f.name, f.typ, place)
	}
	for _, f := range fields {
		fmt.Fprintf(h, "%d:%s\n", len(f), f)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// render writes the message; its files' data is loaded (Outbox.load).
func (o outgoing) render(from mail.Address, now time.Time) []byte {
	var b bytes.Buffer
	header := func(name, value string) {
		if value != "" {
			b.WriteString(foldHeader(name, value))
		}
	}
	header("From", headerAddr(&from))
	header("To", o.to)
	header("Cc", o.cc)
	// Gmail delivers to Bcc and strips the header from what others receive;
	// lieer checks recipients against To/Cc/Bcc.
	header("Bcc", o.bcc)
	header("Subject", o.subject)
	header("Date", now.Format(time.RFC1123Z))
	header("Message-ID", o.messageID)
	header("In-Reply-To", o.inReplyTo)
	header("References", o.refs)
	header("MIME-Version", "1.0")
	size, attached := len(o.body), 0
	for _, f := range o.files {
		size += len(f.data)
		if !f.inline {
			attached++
		}
	}
	b.Grow(size * 3 / 2)
	if attached == 0 {
		o.writeRelated(&b)
		return b.Bytes()
	}
	boundary := newBoundary()
	header("Content-Type", `multipart/mixed; boundary="`+boundary+`"`)
	b.WriteString("\r\n--" + boundary + "\r\n")
	o.writeRelated(&b)
	for i := range o.files {
		if o.files[i].inline {
			continue
		}
		b.WriteString("\r\n--" + boundary + "\r\n") // the CRLF before a delimiter belongs to it
		o.files[i].writePart(&b, "")
	}
	b.WriteString("\r\n--" + boundary + "--\r\n")
	return b.Bytes()
}

// writeRelated writes the text with the images it shows, headers and
// content: the whole message's, or its first part's. With none it is
// writeBody's alone.
func (o outgoing) writeRelated(b *bytes.Buffer) {
	imgs := map[string]string{} // an inline file's name: its <img>
	for i, f := range o.files {
		if f.inline {
			imgs[f.name] = f.imgTag(o.contentID(i))
		}
	}
	if len(imgs) == 0 {
		o.writeBody(b, nil)
		return
	}
	boundary := newBoundary()
	b.WriteString(foldHeader("Content-Type", `multipart/related; type="multipart/alternative"; boundary="`+boundary+`"`))
	b.WriteString("\r\n--" + boundary + "\r\n")
	o.writeBody(b, imgs)
	for i := range o.files {
		if o.files[i].inline {
			b.WriteString("\r\n--" + boundary + "\r\n")
			o.files[i].writePart(b, o.contentID(i))
		}
	}
	b.WriteString("\r\n--" + boundary + "--\r\n")
}

// contentID is file i's Content-ID without its brackets: the message id's,
// with the file's place in the list, since two names may share their bytes.
func (o outgoing) contentID(i int) string {
	draft := draftOf(o.messageID)
	host := strings.TrimSuffix(strings.TrimPrefix(o.messageID, "<"+draft), ">")
	return draft + "." + strconv.Itoa(i+1) + host
}

// writeBody writes the text's headers and content. imgs is what the HTML
// has for each inline image, by name.
func (o outgoing) writeBody(b *bytes.Buffer, imgs map[string]string) {
	header := func(name, value string) { b.WriteString(foldHeader(name, value)) }
	if !hasQuote(o.body) && len(imgs) == 0 {
		header("Content-Type", "text/plain; charset=utf-8")
		body, cte := encodeBody(o.body)
		header("Content-Transfer-Encoding", cte)
		b.WriteString("\r\n")
		b.WriteString(body)
		return
	}
	// A quote goes out with an HTML twin so clients can fold it (see
	// quoteHTML), and an image so it has somewhere to show; text/plain stays
	// first and is the message of record.
	boundary := newBoundary()
	header("Content-Type", `multipart/alternative; boundary="`+boundary+`"`)
	b.WriteString("\r\n")
	for _, p := range []struct{ ct, s string }{
		{"text/plain; charset=utf-8", o.body},
		{"text/html; charset=utf-8", quoteHTML(o.body, imgs)},
	} {
		body, cte := encodeBody(p.s)
		b.WriteString("--" + boundary + "\r\n")
		b.WriteString("Content-Type: " + p.ct + "\r\n")
		b.WriteString("Content-Transfer-Encoding: " + cte + "\r\n\r\n")
		b.WriteString(body + "\r\n") // the CRLF before a delimiter belongs to it
	}
	b.WriteString("--" + boundary + "--\r\n")
}

func newBoundary() string {
	b := make([]byte, 16)
	rand.Read(b)
	return "pneu-" + hex.EncodeToString(b)
}

func hasQuote(body string) bool {
	for _, l := range plainLines(strings.ReplaceAll(body, "\r", "")) {
		if l.depth > 0 {
			return true
		}
	}
	return false
}

// quoteStyle is Gmail's own blockquote rule, inline because clients drop <style>.
const quoteStyle = `margin:0 0 0 .8ex;border-left:1px solid #ccc;padding-left:1ex`

// quoteHTML renders the typed body as HTML in the markup Gmail's web UI
// folds behind "...": each top-level quoted run, with the "... wrote:" line
// right above it, becomes div.gmail_quote > div.gmail_attr +
// blockquote.gmail_quote, one nested blockquote per '>' level. Gmail only
// guesses at plain-text quotes, and misses when the original was HTML. A
// quoted link's note becomes the link (quotedLine). A marker's line becomes
// its image's tag, from imgs.
func quoteHTML(body string, imgs map[string]string) string {
	lines := plainLines(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n"))
	isAttr := func(i int) bool {
		return i+1 < len(lines) && lines[i].depth == 0 && lines[i+1].depth > 0 &&
			strings.HasSuffix(strings.TrimSpace(lines[i].text), "wrote:")
	}
	var b strings.Builder
	depth, open := 0, false
	for i, l := range lines {
		for ; depth > l.depth; depth-- {
			b.WriteString("</blockquote>")
		}
		if l.depth == 0 && open {
			b.WriteString("</div>\n")
			open = false
		}
		if isAttr(i) {
			b.WriteString(`<div class="gmail_quote"><div dir="ltr" class="gmail_attr">`)
			b.WriteString(htmlLine(l.text))
			b.WriteString("<br></div>")
			open = true
			continue
		}
		if l.depth > 0 && !open {
			b.WriteString(`<div class="gmail_quote">`)
			open = true
		}
		for ; depth < l.depth; depth++ {
			b.WriteString(`<blockquote class="gmail_quote" style="` + quoteStyle + `">`)
		}
		if tag := imgs[markerName(l)]; tag != "" {
			b.WriteString(tag + "<br>\n")
			continue
		}
		line := htmlLine
		if l.depth > 0 {
			line = quotedLine
		}
		b.WriteString(line(l.text) + "<br>\n")
	}
	for ; depth > 0; depth-- {
		b.WriteString("</blockquote>")
	}
	if open {
		b.WriteString("</div>\n")
	}
	return b.String()
}

// linkNoteRE is a word and the note of its link's target, as compose.js's
// htmlToText writes a link: "the docs <https://example.com/x>".
var linkNoteRE = regexp.MustCompile(`([^\s<>]+) <((?:https?://|mailto:)[^\s<>]+)>`)

// quotedLine is htmlLine for a quoted line, with each link's note made the
// link again, so the HTML reads as the original did. The text doesn't say
// where the link's words began, so only the last one carries it.
func quotedLine(s string) string {
	var b strings.Builder
	last := 0
	for _, m := range linkNoteRE.FindAllStringSubmatchIndex(s, -1) {
		linkify(&b, s[last:m[0]])
		b.WriteString(`<a href="` + html.EscapeString(s[m[4]:m[5]]) + `" target="_blank" rel="noopener">` +
			html.EscapeString(s[m[2]:m[3]]) + `</a>`)
		last = m[1]
	}
	linkify(&b, s[last:])
	return keepSpaces(b.String())
}

// htmlLine escapes and links one line, keeping runs of spaces.
func htmlLine(s string) string {
	var b strings.Builder
	linkify(&b, s)
	return keepSpaces(b.String())
}

func keepSpaces(s string) string {
	out := strings.ReplaceAll(s, "  ", " &nbsp;")
	if strings.HasPrefix(out, " ") {
		out = "&nbsp;" + out[1:]
	}
	return out
}

// headerAddr formats an address for a header: a bare address without a
// name, an RFC 2047 Q-encoded name when it isn't ASCII, a quoted string when
// it holds specials. (mail.Address.String quotes any name with a space.) The
// addr-spec is always re-serialized: a parsed quoted local part comes back
// unquoted, and written as-is `"x>, evil@a.example, <y"@b.example` would be
// three recipients.
func headerAddr(a *mail.Address) string {
	spec := (&mail.Address{Address: a.Address}).String() // "<spec>", local part quoted when needed
	spec = strings.TrimSuffix(strings.TrimPrefix(spec, "<"), ">")
	if a.Name == "" {
		return spec
	}
	for _, r := range a.Name {
		if r < 0x20 || r >= 0x7f {
			return mime.QEncoding.Encode("utf-8", a.Name) + " <" + spec + ">"
		}
	}
	return displayAddr(a.Name, spec)
}

// parseList parses a typed recipient field; a trailing separator (left by
// autocomplete) is fine, blank is no addresses.
func parseList(s string) ([]*mail.Address, error) {
	s = strings.TrimRight(strings.TrimSpace(s), ",; \t")
	if s == "" {
		return nil, nil
	}
	if strings.ContainsAny(s, "\r\n\x00") {
		return nil, errors.New("line break in address")
	}
	return mail.ParseAddressList(s)
}

// encodeSubject strips line breaks and Q-encodes non-ASCII.
func encodeSubject(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == '\r' || r == '\n' }), " ")
	s = strings.ToValidUTF8(strings.TrimSpace(s), "�")
	return mime.QEncoding.Encode("utf-8", s) // unchanged when printable ASCII
}

// foldHeader writes "Name: value\r\n", folding at spaces to keep lines near
// 78 octets. Every space is a legal fold point in the values built here:
// between address-list items, inside display names and quoted strings,
// between encoded-words and between References ids.
func foldHeader(name, value string) string {
	var b strings.Builder
	b.WriteString(name + ":")
	n := len(name) + 1
	for i, word := range strings.Split(value, " ") {
		if i > 0 && n+1+len(word) > 78 {
			b.WriteString("\r\n")
			n = 0
		}
		b.WriteString(" " + word)
		n += 1 + len(word)
	}
	b.WriteString("\r\n")
	return b.String()
}

// encodeBody normalizes the textarea to CRLF lines. Gmail's API takes 8bit
// (lieer base64url-wraps the whole message for the API's raw field), so text
// goes 7bit or 8bit as typed; only a line past RFC 5322's 998-octet limit
// forces quoted-printable.
func encodeBody(s string) (body, cte string) {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "�")
	if !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	long := false
	for line := range strings.SplitSeq(s, "\n") {
		if len(line) > 998 {
			long = true
			break
		}
	}
	if long {
		var b bytes.Buffer
		qp := quotedprintable.NewWriter(&b) // emits CRLF line breaks
		qp.Write([]byte(s))
		qp.Close()
		return b.String(), "quoted-printable"
	}
	cte = "7bit"
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			cte = "8bit"
			break
		}
	}
	return strings.ReplaceAll(s, "\n", "\r\n"), cte
}

// ---- addresses -------------------------------------------------------------

// addresses handles GET /addresses?q=prefix: up to maxAddresses name-addr
// strings (docs/contacts.md C8). Every account's sent recipients and saved
// contacts merge into one entry per address before the query filters, so
// a count is summed across accounts and a saved name can match; the
// address written to most comes first, then saved contacts never written
// to, by name.
func (s *Server) addresses(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	type merged struct {
		notmuch.AddressEntry
		sent  bool
		saved string // the first account's saved name
	}
	var all []merged
	at := map[string]int{} // lowercased address -> index in all
	entry := func(addr string) *merged {
		key := strings.ToLower(addr)
		i, ok := at[key]
		if !ok {
			i = len(all)
			at[key] = i
			all = append(all, merged{AddressEntry: notmuch.AddressEntry{Address: addr}})
		}
		return &all[i]
	}
	for _, a := range s.Accounts {
		list, err := s.recipients(r.Context(), a)
		if err != nil {
			log.Printf("addresses %s: %v", a.Name, err)
			continue
		}
		for _, e := range list {
			if e.Address == "" {
				continue
			}
			m := entry(e.Address)
			m.sent = true
			m.Count += e.Count
			if m.Name == "" {
				m.Name = e.Name
			}
		}
	}
	for _, a := range s.Accounts {
		for _, c := range s.Contacts.Saved(a.Name) {
			if m := entry(c.Address); m.saved == "" {
				m.saved = c.Name
			}
		}
	}
	found := all[:0]
	for _, m := range all {
		if m.Name == "" {
			m.Name = m.saved
		}
		if addrMatch(m.AddressEntry, q) {
			found = append(found, m)
		}
	}
	slices.SortFunc(found, func(a, b merged) int {
		if a.sent != b.sent {
			if a.sent {
				return -1
			}
			return 1
		}
		if a.sent {
			return cmp.Or(b.Count-a.Count, strings.Compare(strings.ToLower(a.Address), strings.ToLower(b.Address)))
		}
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)),
			strings.Compare(strings.ToLower(a.Address), strings.ToLower(b.Address)))
	})
	out := []string{}
	for _, m := range found {
		if len(out) == maxAddresses {
			break
		}
		if v, ok := suggestion(m.Name, m.Address); ok {
			out = append(out, v)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(out); err != nil {
		log.Printf("addresses: %v", err)
	}
}

// suggestion is displayAddr(name, addr) when addr is, alone, exactly one
// bare mailbox net/mail reads back unchanged, and false otherwise: the
// page puts it in an editable field, which must read it as that mailbox.
// A name the display form can't carry is left off.
func suggestion(name, addr string) (string, bool) {
	if a, err := mail.ParseAddress(addr); err != nil || a.Name != "" || a.Address != addr {
		return "", false
	}
	v := displayAddr(name, addr)
	if a, err := mail.ParseAddress(v); err != nil || a.Address != addr {
		return addr, true
	}
	return v, true
}

// addrMatch: q prefixes the address, the name, or any word of the name.
func addrMatch(e notmuch.AddressEntry, q string) bool {
	if q == "" || strings.HasPrefix(strings.ToLower(e.Address), q) {
		return true
	}
	name := strings.ToLower(e.Name)
	if strings.HasPrefix(name, q) {
		return true
	}
	for _, w := range strings.Fields(name) {
		if strings.HasPrefix(strings.Trim(w, `"'(`), q) {
			return true
		}
	}
	return false
}

// recipients is the account's sent-mail recipients, cached for addressTTL.
func (s *Server) recipients(ctx context.Context, a notmuch.Account) ([]notmuch.AddressEntry, error) {
	c := &s.addrBook
	c.mu.Lock()
	e, ok := c.addrs[a.Name]
	c.mu.Unlock()
	if ok && s.now().Sub(e.at) < addressTTL {
		return e.list, nil
	}
	list, err := a.Recipients(ctx, "tag:sent")
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.addrs == nil {
		c.addrs = map[string]addrCache{}
	}
	c.addrs[a.Name] = addrCache{at: s.now(), list: list}
	c.mu.Unlock()
	return list, nil
}
