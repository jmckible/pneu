package web

// Correcting attention (docs/attention.md "Correction (A6)"): the user's
// own verdict on the messages a page rendered (POST /attention), and a
// rule for a message's sender, made only from a preview's token (GET
// /attention/{account}/{msgid}, then POST /attention/rule), as
// unsubscribe's preview-then-act works. Both are undone by z through the
// undo ring. Nothing here writes to notmuch or runs gmi.

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jmckible/pneu/internal/attention"
	"github.com/jmckible/pneu/internal/notmuch"
	"github.com/jmckible/pneu/internal/unsub"
)

const (
	attnPreviews = 2 // attention's previews at once, server-wide, apart from unsubscribe's
	attnQueued   = 8 // previews waiting for one of those; past it, busy at once
)

// The decider words: who made a verdict, as data-attn-by and the preview's
// current.by carry them. A closed set; attn.js words them.
const (
	byUser  = "user"  // the user's own verdict
	byRule  = "rule"  // one of the user's rules
	byModel = "model" // the model
	byAuto  = "auto"  // pneu's header rules (GitHub, a known correspondent, bulk headers)
	byNone  = "none"  // no verdict yet: today
)

// decider is the word for v.
func decider(v attention.Verdict) string {
	switch {
	case v.By == attention.ByUser:
		return byUser
	case v.By == attention.ByRule && v.Ruled:
		return byRule
	case v.By == attention.ByModel:
		return byModel
	}
	return byAuto
}

// deciderRank orders the words for attnBy: what the user decided first.
var deciderRank = map[string]int{byUser: 4, byRule: 3, byModel: 2, byAuto: 1}

// attnBy is who decided a thread's level, the message that did, and what
// that verdict says the message is: among its inbox messages (ids) at that
// level, the user's verdict before the user's rule before the model before
// pneu's own rules. With none of them judged it is byNone, no kind, and the
// last of ids (notmuch lists a thread's messages oldest first), whose
// sender a list row's rule preview reads.
func (s *Server) attnBy(account string, ids []string, level attention.Level) (by, id string, kind attention.Kind) {
	by = byNone
	if len(ids) > 0 {
		id = ids[len(ids)-1]
	}
	for _, m := range ids {
		v, ok := s.Attention.Verdict(account, m)
		if !ok || v.Attention != level {
			continue
		}
		if w := decider(v); deciderRank[w] > deciderRank[by] {
			by, id, kind = w, m, v.Kind
		}
	}
	return by, id, kind
}

// attnRefused answers, and reports, why account can't take a correction
// now: unknown, read-only (its first pull), attention off, or not sorted
// (any health but ok: the lists wouldn't show what it says).
func (s *Server) attnRefused(w http.ResponseWriter, acct notmuch.Account, known bool) bool {
	switch {
	case !known:
		tagFail(w, http.StatusBadRequest, "unknown account")
	case s.readOnly(acct.Name):
		tagFail(w, http.StatusConflict, readOnlyMsg(acct.Name))
	case s.Attention == nil || !s.Attention.On(acct.Name):
		tagFail(w, http.StatusConflict, "attention is off for "+acct.Name)
	case s.Attention.Health(acct.Name) != attention.HealthOK:
		tagFail(w, http.StatusServiceUnavailable, "attention is unavailable for "+acct.Name+" ("+string(s.Attention.Health(acct.Name))+")")
	default:
		return false
	}
	return true
}

// attnWriteFail answers an engine's refusal of a write.
func attnWriteFail(w http.ResponseWriter, account, what string, err error) {
	log.Printf("attention %s %s: %v", account, what, err)
	switch {
	case errors.Is(err, attention.ErrOff), errors.Is(err, attention.ErrLocked):
		tagFail(w, http.StatusConflict, "attention is off for "+account)
	case errors.Is(err, attention.ErrFull):
		tagFail(w, http.StatusServiceUnavailable, "your own verdicts fill the verdict file")
	default:
		tagFail(w, http.StatusServiceUnavailable, "the verdicts couldn't be saved")
	}
}

type attnResponse struct {
	OK      bool            `json:"ok"`
	Action  string          `json:"action"` // attention | rule
	ID      string          `json:"id"`     // for undo
	Account string          `json:"account"`
	IDs     []string        `json:"ids,omitempty"` // the messages set, url.QueryEscape'd
	Level   attention.Level `json:"level"`
	// Capped: a rule at now for a sender that isn't verified, or for a
	// GitHub bot; this message holds at today.
	Capped bool   `json:"capped,omitempty"`
	Epoch  string `json:"epoch"`
	Gen    uint64 `json:"gen"`
}

// attnSet handles POST /attention: account, ids (as /tag takes them: the
// ones the page rendered) and level. Each of the ids that is in the
// account's inbox becomes the user's verdict at level; ids the account
// doesn't hold, or holds outside the inbox, are left alone.
func (s *Server) attnSet(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxTagBody)
	if err := r.ParseForm(); err != nil {
		tagFail(w, http.StatusBadRequest, "bad form")
		return
	}
	f := r.PostForm
	level, err := attention.ParseLevel(f.Get("level"))
	if err != nil {
		tagFail(w, http.StatusBadRequest, "bad level")
		return
	}
	acct, known := s.byName[f.Get("account")]
	if s.attnRefused(w, acct, known) {
		return
	}
	ids, err := parseIDs(f.Get("ids"), maxTagIDs)
	if err != nil {
		tagFail(w, http.StatusBadRequest, err.Error())
		return
	}
	found, err := s.lookup(r.Context(), acct, ids, "tag:inbox")
	if err != nil {
		log.Printf("attention %s lookup: %v", acct.Name, err)
		tagFail(w, http.StatusInternalServerError, "notmuch failed")
		return
	}
	// Only ids the page sent, exactly: what the lookup answers is a
	// filter, never a source of ids.
	var in []string
	for _, id := range found {
		if slices.Contains(ids, id) && !slices.Contains(in, id) {
			in = append(in, id)
		}
	}
	if len(in) == 0 {
		tagFail(w, http.StatusBadRequest, "no such message in the inbox")
		return
	}
	inv, err := s.Attention.SetUser(acct.Name, in, level)
	if err != nil {
		attnWriteFail(w, acct.Name, "correction", err)
		return
	}
	at := s.attnChanged(r, acct, in, inv)
	id := s.undo.pushAttn("attention", inv, in)
	tagJSON(w, http.StatusOK, attnResponse{OK: true, Action: "attention", ID: id, Account: acct.Name, IDs: escapeIDs(in),
		Level: level, Epoch: at.Epoch, Gen: at.Gen})
}

// attnChanged announces a correction: the view, naming the threads of
// msgs as the database has them now, and the status. A write that evicted
// other messages' verdicts to make room changed lists it can't name: a
// second, unnamed view follows, which no window skips, the writer's
// included.
func (s *Server) attnChanged(r *http.Request, acct notmuch.Account, msgs []string, inv attention.Inverse) viewLabel {
	at := s.viewChanged(windowFrom(r), s.threadsOf(acct, msgs))
	if inv.Evicted() > 0 {
		s.ViewChanged()
	}
	s.StatusChanged()
	return at
}

// attnCurrent is a message's verdict in the preview.
type attnCurrent struct {
	Attention attention.Level `json:"attention"`
	Kind      attention.Kind  `json:"kind,omitempty"`
	By        string          `json:"by"`
}

// attnPreviewJSON is GET /attention/{account}/{msgid}: what a rule made
// from this message would bind (From, or List and the signing Domain,
// "" when no signature by From's domain covered List-Id), whether its
// sender is verified, and its verdict now. GitHub and Bot are the
// server's reading of the headers decide reads: GitHub's mail offers the
// thread first, and a bot's is held at today under a rule at now. Recent
// is the mail claiming the sender, apart from the binding and the token:
// null when no lookup ran or it failed, never a reason to fail the preview. No
// sender (Reason "no-sender"), no token: only the thread's own correction
// is offered.
type attnPreviewJSON struct {
	Current  *attnCurrent `json:"current"` // null: not judged yet, today
	From     string       `json:"from,omitempty"`
	List     string       `json:"list,omitempty"`
	Domain   string       `json:"domain,omitempty"`
	Verified bool         `json:"verified"`
	GitHub   bool         `json:"github,omitempty"`
	Bot      bool         `json:"bot,omitempty"`
	Token    string       `json:"token,omitempty"`
	Reason   string       `json:"reason,omitempty"`
	Recent   []attnRecent `json:"recent"`
}

// attnRecent is one message claiming the sender: its subject (at most
// attention.RecentSubject runes) and its date as a list row shows one.
type attnRecent struct {
	Subject string `json:"subject"`
	Date    string `json:"date"`
}

// recentWait bounds the lookup of the mail claiming the sender, inside the
// preview's own.
const recentWait = 5 * time.Second

// attnRecentOf is the preview's recent field for id: nil (null) when no
// lookup ran (no single From, the message gone between reads) or it
// failed, which nothing logs (it would be the sender's mail); empty only
// for a search that ran and found none.
func (s *Server) attnRecentOf(ctx context.Context, account, id string) []attnRecent {
	ctx, cancel := context.WithTimeout(ctx, recentWait)
	defer cancel()
	got, err := s.Attention.Recent(ctx, account, id)
	if err != nil || got == nil {
		return nil
	}
	now := s.now()
	out := make([]attnRecent, 0, len(got))
	for _, m := range got {
		out = append(out, attnRecent{Subject: m.Subject, Date: shortDate(time.Unix(m.Timestamp, 0).Local(), now)})
	}
	return out
}

// attnPreview handles GET /attention/{account}/{msgid}, the msgid one path
// segment as for /body. It reads the message's files and verifies its
// sender (attention.Engine.Preview) and binds the answer to a token.
func (s *Server) attnPreview(w http.ResponseWriter, r *http.Request) {
	acct, known := s.account(r)
	id := r.PathValue("msgid")
	if known && !validID(id) {
		tagFail(w, http.StatusNotFound, "no such message")
		return
	}
	if s.attnRefused(w, acct, known) {
		return
	}
	// Admission before any work: a place in the queue or busy at once,
	// then a slot, and only then notmuch, files and DNS.
	select {
	case s.attnQueue <- struct{}{}:
	default:
		tagFail(w, http.StatusServiceUnavailable, "busy")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), unsubPreviewWait)
	defer cancel()
	select {
	case s.attnSlots <- struct{}{}:
		<-s.attnQueue
	case <-ctx.Done():
		<-s.attnQueue
		tagFail(w, http.StatusServiceUnavailable, "busy")
		return
	}
	defer func() { <-s.attnSlots }()
	got, err := acct.MessageIDs(ctx, notmuch.IDsQuery([]string{id}))
	if err != nil {
		log.Printf("attention %s preview: notmuch failed", acct.Name)
		tagFail(w, http.StatusInternalServerError, "notmuch failed")
		return
	}
	if len(got) == 0 {
		tagFail(w, http.StatusNotFound, "no such message")
		return
	}
	var out attnPreviewJSON
	if v, ok := s.Attention.Verdict(acct.Name, id); ok {
		out.Current = &attnCurrent{Attention: v.Attention, Kind: v.Kind, By: decider(v)}
	}
	p, err := s.Attention.Preview(ctx, acct.Name, id)
	switch {
	case errors.Is(err, attention.ErrNoSender):
		out.Reason = "no-sender"
		tagJSON(w, http.StatusOK, out)
		return
	case errors.Is(err, unsub.ErrTemporary), ctx.Err() != nil:
		tagFail(w, http.StatusServiceUnavailable, "the sender's signature couldn't be checked just now")
		return
	case err != nil:
		log.Printf("attention %s preview: unreadable", acct.Name)
		tagFail(w, http.StatusInternalServerError, "the message couldn't be read")
		return
	}
	tok, err := s.attnTokens.Issue(attnRuleAction{p})
	if err != nil {
		tagFail(w, http.StatusServiceUnavailable, "too many previews pending; try again in a minute")
		return
	}
	out.From, out.List, out.Domain, out.Verified, out.Token = p.From, p.List, p.Domain, p.Verified, tok
	out.GitHub, out.Bot = p.GitHub, p.Bot
	out.Recent = s.attnRecentOf(ctx, acct.Name, id)
	tagJSON(w, http.StatusOK, out)
}

// attnRuleAction is what a preview's token binds: exactly the preview.
type attnRuleAction struct {
	preview attention.Preview
}

// attnRule handles POST /attention/rule: token and level only. The rule is
// the stored preview's, at level; nothing is read or chosen again.
func (s *Server) attnRule(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		tagFail(w, http.StatusBadRequest, "bad form")
		return
	}
	level, err := attention.ParseLevel(r.PostForm.Get("level"))
	if err != nil {
		tagFail(w, http.StatusBadRequest, "bad level")
		return
	}
	tok := r.PostForm.Get("token")
	act, ok := s.attnTokens.Take(tok)
	if !ok {
		tagFail(w, http.StatusConflict, "expired")
		return
	}
	defer s.attnTokens.Finish(tok, struct{}{})
	p := act.preview
	acct, known := s.byName[p.Account]
	if s.attnRefused(w, acct, known) {
		return
	}
	inv, err := s.Attention.CreateRule(p, level)
	if err != nil {
		attnWriteFail(w, acct.Name, "rule", err)
		return
	}
	// The pass the rule kicks moves every thread it matches, and says so;
	// this names the one it was made from.
	at := s.attnChanged(r, acct, []string{p.Message}, inv)
	id := s.undo.pushAttn("rule", inv, []string{p.Message})
	tagJSON(w, http.StatusOK, attnResponse{OK: true, Action: "rule", ID: id, Account: acct.Name, Level: level,
		Capped: level == attention.Now && (!p.Verified || p.Bot), Epoch: at.Epoch, Gen: at.Gen})
}

// undoAttn reverts a correction (the undo ring's attention entry) where
// what it installed is still there, and says how much it left. Only the
// first pull blocks it for now (the entry stays, undoLater); attention off
// or unhealthy, or a write that fails, end it (undoDropped), so it can't
// sit on top of the stack in front of older undos.
func (s *Server) undoAttn(w http.ResponseWriter, r *http.Request, e undoEntry) {
	account := e.attn.inv.Account()
	if s.readOnly(account) {
		undoFail(w, http.StatusConflict, readOnlyMsg(account), undoLater)
		return
	}
	drop := func(status int, msg string) {
		s.undo.remove(e.id)
		undoFail(w, status, msg, undoDropped)
	}
	switch {
	case s.Attention == nil || !s.Attention.On(account):
		drop(http.StatusConflict, "attention is off for "+account)
		return
	case s.Attention.Health(account) != attention.HealthOK:
		drop(http.StatusServiceUnavailable, "attention is unavailable for "+account+" ("+string(s.Attention.Health(account))+")")
		return
	}
	u, err := s.Attention.Apply(e.attn.inv)
	if err != nil {
		log.Printf("attention %s undo: %v", account, err)
		drop(http.StatusServiceUnavailable, "the verdicts couldn't be saved")
		return
	}
	s.undo.remove(e.id)
	resp := tagResponse{OK: true, Action: "undo", ID: e.id, Account: account, IDs: escapeIDs(u.Restored), Changes: []string{},
		Undid: e.action, Kept: len(u.Kept), RuleKept: u.RuleKept}
	if len(u.Restored) > 0 || u.Rule {
		msgs := u.Restored // a rule's undo restores none: its previewed message
		if len(msgs) == 0 {
			msgs = e.attn.msgs
		}
		at := s.viewChanged(windowFrom(r), s.threadsOf(s.byName[account], msgs))
		s.StatusChanged()
		resp.Epoch, resp.Gen = at.Epoch, at.Gen
	}
	tagJSON(w, http.StatusOK, resp)
}

// attnIDs are the escaped ids of the thread's messages in the inbox: what
// the thread page's correction sends (data-attn-ids).
func attnIDs(msgs []notmuch.Message) []string {
	var out []string
	for _, m := range msgs {
		if !m.Excluded && slices.Contains(m.Tags, "inbox") {
			out = append(out, m.ID)
		}
	}
	return out
}

// joinEscaped is ids as data-msgids carries them.
func joinEscaped(ids []string) string { return strings.Join(escapeIDs(ids), " ") }
