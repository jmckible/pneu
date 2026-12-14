package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jmckible/pneu/internal/attention"
	"github.com/jmckible/pneu/internal/gmi"
	"github.com/jmckible/pneu/internal/notmuch"
)

const (
	// maxTagIDs is the most ids a write from the phone, or an attention
	// correction, names; maxDeskIDs a write from the desk. A write is one
	// `notmuch tag --batch` run (ids on stdin, no argv limit), one undo
	// entry and one answer; 5,000 messages tag in well under a second.
	maxTagIDs  = 500
	maxDeskIDs = 5000
	maxIDBytes = 998 // RFC 5322 line limit; nothing longer is a real Message-ID
	maxTagBody = 2 << 20
	// maxDeskBody holds maxDeskIDs ids of the longest kind parseIDs takes
	// in their worst encoding: the page's data-msgids escapes every byte
	// as %XX at worst, which the form encoding writes as %25XX (5 bytes),
	// a separator each, and 1 KiB for the other fields: 24,956,024 bytes.
	maxDeskBody = maxDeskIDs*(5*maxIDBytes+1) + 1<<10
	undoDepth   = 20
	// maxQuery keeps each id query far below Linux's 128KiB per-argv-string
	// cap (MAX_ARG_STRLEN); longer id lists are looked up in chunks.
	maxQuery = 64 << 10
)

// tagOp is tag writes on one account: each group's changes on exactly its
// ids. An undo entry holds an action's deltas as a tagOp: for each
// message, what the action changed of it.
type tagOp struct {
	Account string
	Groups  []notmuch.TagGroup
}

// ids is every id op writes, each once, in order.
func (op tagOp) ids() []string {
	var out []string
	for _, g := range op.Groups {
		out = append(out, g.IDs...)
	}
	return out
}

func (op tagOp) empty() bool { return len(op.ids()) == 0 }

// changes is every change op makes, each once, in order.
func (op tagOp) changes() []string {
	var out []string
	for _, g := range op.Groups {
		for _, c := range g.Changes {
			if !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	return out
}

// taking is the ids of the groups that make change c.
func (op tagOp) taking(c string) []string {
	var out []string
	for _, g := range op.Groups {
		if slices.Contains(g.Changes, c) {
			out = append(out, g.IDs...)
		}
	}
	return out
}

// unholding is the ids of the groups that take mail out of spam or trash
// and put it in neither.
func (op tagOp) unholding() []string {
	var ids []string
	for _, g := range op.Groups {
		leaves := slices.Contains(g.Changes, "-spam") || slices.Contains(g.Changes, "-trash")
		enters := slices.Contains(g.Changes, "+spam") || slices.Contains(g.Changes, "+trash")
		if leaves && !enters {
			ids = append(ids, g.IDs...)
		}
	}
	return ids
}

func flip(c string) string {
	if c[0] == '+' {
		return "-" + c[1:]
	}
	return "+" + c[1:]
}

// holds says whether a message with tags is as change c leaves it.
func holds(tags []string, c string) bool {
	return slices.Contains(tags, c[1:]) == (c[0] == '+')
}

// mailboxes are the tags lieer keeps one of on a message.
var mailboxes = []string{"inbox", "spam", "trash"}

// tagActions maps an action to its whole transition, written to every
// message the page named that the account holds, whatever its tags: a
// message already so is left untouched (notmuch skips it, its lastmod
// unbumped), and a move into a mailbox takes the message out of the
// other two, so the one-mailbox rule holds whatever changed since the
// page rendered. star picks its id server-side (the newest of those sent).
var tagActions = map[string][]string{
	"archive": {"-inbox"},
	"trash":   {"+trash", "-inbox", "-spam"},
	"spam":    {"+spam", "-inbox", "-trash"}, // Gmail's Report spam; no block
	"read":    {"-unread"},
	"unread":  {"+unread"},
	"star":    {"+flagged"},
	"unstar":  {"-flagged"},
}

// deltas is, of ids, those snap holds (exist) and, grouped, what changes
// would change of each (d): the action's effect, as the undo entry
// records it.
func deltas(account string, changes, ids []string, snap map[string][]string) (exist []string, d tagOp) {
	d.Account = account
	at := map[string]int{}
	for _, id := range ids {
		tags, ok := snap[id]
		if !ok {
			continue
		}
		exist = append(exist, id)
		var cs []string
		for _, c := range changes {
			if !holds(tags, c) {
				cs = append(cs, c)
			}
		}
		if len(cs) == 0 {
			continue
		}
		k := strings.Join(cs, " ")
		i, ok := at[k]
		if !ok {
			i = len(d.Groups)
			at[k] = i
			d.Groups = append(d.Groups, notmuch.TagGroup{Changes: cs})
		}
		d.Groups[i].IDs = append(d.Groups[i].IDs, id)
	}
	return exist, d
}

// undoGroup is one group of an undo: the delta's changes flipped (inv),
// for the messages still as the action left them (need: every tag it
// added still there, every tag it removed still gone, and, where the undo
// puts mail back in a mailbox, in no other mailbox the undo doesn't take
// it out of).
type undoGroup struct {
	inv, need []string
	ids       []string
}

func undoGroups(delta tagOp) []undoGroup {
	var out []undoGroup
	for _, g := range delta.Groups {
		u := undoGroup{ids: g.IDs, need: slices.Clone(g.Changes)}
		for _, c := range g.Changes {
			u.inv = append(u.inv, flip(c))
		}
		for _, c := range u.inv {
			if c[0] != '+' || !slices.Contains(mailboxes, c[1:]) {
				continue
			}
			for _, m := range mailboxes {
				if m != c[1:] && !slices.Contains(u.inv, "-"+m) && !slices.Contains(u.need, "-"+m) {
					u.need = append(u.need, "-"+m)
				}
			}
		}
		out = append(out, u)
	}
	return out
}

// needQuery is need as a query, for the batch line: notmuch judges it as the
// line runs, under the write lock.
func needQuery(need []string) string {
	var q []string
	for _, c := range need {
		if c[0] == '+' {
			q = append(q, "tag:"+c[1:])
		} else {
			q = append(q, "not tag:"+c[1:])
		}
	}
	return strings.Join(q, " and ")
}

// eligible is the undo of us for the messages snap shows still as the
// action left them; empty when none is.
func eligible(account string, us []undoGroup, snap map[string][]string) tagOp {
	op := tagOp{Account: account}
	for _, u := range us {
		var ids []string
		for _, id := range u.ids {
			tags, ok := snap[id]
			if ok && !slices.ContainsFunc(u.need, func(c string) bool { return !holds(tags, c) }) {
				ids = append(ids, id)
			}
		}
		if len(ids) > 0 {
			op.Groups = append(op.Groups, notmuch.TagGroup{Changes: u.inv, IDs: ids, Where: needQuery(u.need)})
		}
	}
	return op
}

// holding is the part of op snap shows done: the ids with every change of
// their group holding.
func holding(op tagOp, snap map[string][]string) tagOp {
	out := tagOp{Account: op.Account}
	for _, g := range op.Groups {
		var ids []string
		for _, id := range g.IDs {
			tags, ok := snap[id]
			if ok && !slices.ContainsFunc(g.Changes, func(c string) bool { return !holds(tags, c) }) {
				ids = append(ids, id)
			}
		}
		if len(ids) > 0 {
			out.Groups = append(out.Groups, notmuch.TagGroup{Changes: g.Changes, IDs: ids})
		}
	}
	return out
}

type tagResponse struct {
	OK      bool     `json:"ok"`
	Action  string   `json:"action"`
	ID      string   `json:"id,omitempty"` // action id, for undo; absent when nothing was written, and for read
	Account string   `json:"account"`
	IDs     []string `json:"ids"` // url.QueryEscape'd, as data-msgids carries them
	Changes []string `json:"changes"`
	// Groups is what was written: each change set with the ids it went to
	// (ids escaped as IDs); for an undo, what it restored. Absent when
	// nothing was.
	Groups []tagGroupView `json:"groups,omitempty"`
	Undid  string         `json:"undid,omitempty"` // undo only: the action reverted
	// An attention undo's (undoAttn): messages, and the rule, that changed
	// again since and were left as they are.
	Kept     int  `json:"kept,omitempty"`
	RuleKept bool `json:"ruleKept,omitempty"`
	// The generation this write made (view.go): the page skips the `view`
	// event carrying it. Absent when nothing was written.
	Epoch string `json:"epoch,omitempty"`
	Gen   uint64 `json:"gen,omitempty"`
}

type tagGroupView struct {
	Changes []string `json:"changes"`
	IDs     []string `json:"ids"`
}

func groupViews(op tagOp) []tagGroupView {
	var out []tagGroupView
	for _, g := range op.Groups {
		out = append(out, tagGroupView{g.Changes, escapeIDs(g.IDs)})
	}
	return out
}

type tagError struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
	// Undo, on a failed undo only: what became of the entry. undoGone,
	// undoLater or undoDropped.
	Undo string `json:"undo,omitempty"`
	// Spent: an undo found none of its mail as the action left it, and
	// restored nothing; the entry is gone.
	Spent bool `json:"spent,omitempty"`
	// An uncertain failure's generation (its unnamed `view`).
	Epoch string `json:"epoch,omitempty"`
	Gen   uint64 `json:"gen,omitempty"`
}

// errUncertain is a failed write that may have partly applied: nothing
// recorded of it, and every page fetches again. Never "locked", which a
// page retries.
const errUncertain = "uncertain"

// nothingLeft is a spent undo's answer.
const nothingLeft = "Nothing left to undo there: that mail has changed since"

// A failed undo's outcome, for the page's stack: nothing there to undo;
// blocked for now, the entry kept for z to try again; failed for good,
// the entry dropped.
const (
	undoGone    = "gone"
	undoLater   = "later"
	undoDropped = "dropped"
)

// undoFail answers a failed undo with its outcome.
func undoFail(w http.ResponseWriter, status int, msg, outcome string) {
	tagJSON(w, status, tagError{Error: msg, Undo: outcome})
}

// tag handles POST /tag. Every write names explicit message ids, the ones
// the page rendered, and never a thread: the server would resolve that as
// the thread is now, and a reply that came after the render would go with
// it unseen. The write is the action's whole transition on every one of
// them the account holds; the undo entry is what that changed of each,
// as a snapshot just before showed them.
func (s *Server) tag(w http.ResponseWriter, r *http.Request) {
	// On the phone a write names exactly what its page rendered, and an
	// undo names the write it reverts, never "the newest", which may be
	// the desk's (docs/phone.md, "As built: step 3b").
	_, phone := phoneOf(r)
	maxIDs, maxBody := maxDeskIDs, int64(maxDeskBody)
	if phone {
		maxIDs, maxBody = maxTagIDs, maxTagBody
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := r.ParseForm(); err != nil {
		if _, big := errors.AsType[*http.MaxBytesError](err); big {
			tagFail(w, http.StatusRequestEntityTooLarge, "too many messages for one write")
			return
		}
		tagFail(w, http.StatusBadRequest, "bad form")
		return
	}
	f := r.PostForm
	action := f.Get("action")
	// A thread never stands for its messages. On the phone one is refused
	// with anything, an undo included; the desk's page sends none, and one
	// beside ids (a page from before) is ignored, as nothing reads it.
	if f.Has("thread") && (phone || action != "undo" && strings.TrimSpace(f.Get("ids")) == "") {
		tagFail(w, http.StatusBadRequest, "a write names messages, not a thread")
		return
	}
	if action == "undo" {
		if phone && f.Get("id") == "" {
			tagFail(w, http.StatusBadRequest, "undo names its write")
			return
		}
		s.undoTag(w, r, f.Get("id"))
		return
	}
	changes, ok := tagActions[action]
	if !ok {
		tagFail(w, http.StatusBadRequest, "unknown action")
		return
	}
	acct, ok := s.byName[f.Get("account")]
	if !ok {
		tagFail(w, http.StatusBadRequest, "unknown account")
		return
	}
	if s.readOnly(acct.Name) {
		tagFail(w, http.StatusConflict, readOnlyMsg(acct.Name))
		return
	}
	ids, err := parseIDs(f.Get("ids"), maxIDs)
	if err != nil {
		tagFail(w, http.StatusBadRequest, err.Error())
		return
	}
	if action == "star" { // Gmail stars one message: the newest the view showed
		newest, err := s.newest(r.Context(), acct, ids)
		if err != nil {
			s.tagLookupFail(w, acct, action, err)
			return
		}
		if newest == "" {
			tagFail(w, http.StatusBadRequest, "no such message")
			return
		}
		ids = []string{newest}
	}
	snap, err := s.snapshot(r.Context(), acct, ids)
	if err != nil {
		s.tagLookupFail(w, acct, action, err)
		return
	}
	exist, delta := deltas(acct.Name, changes, ids, snap)
	if delta.empty() { // nothing to change (already starred, archived elsewhere): no write, nothing to undo
		tagJSON(w, http.StatusOK, tagResponse{OK: true, Action: action, Account: acct.Name, IDs: []string{}, Changes: changes})
		return
	}
	// Unstar alone writes only what the read found flagged: its replay
	// after a sync (NoteWrite) would otherwise clear a star the pull
	// brought in on a message the page showed unstarred.
	if action == "unstar" {
		exist = delta.ids()
	}
	write := tagOp{acct.Name, []notmuch.TagGroup{{Changes: changes, IDs: exist}}}
	s.quiet(write)
	s.claim(write)
	if err := s.tagBatch(acct, write.Groups); err != nil {
		s.failed(w, r, acct, write, delta, err, "")
		return
	}
	s.written(write, true)
	at := s.viewChanged(windowFrom(r), s.threadsOf(acct, exist))
	var id string
	if action != "read" { // read-on-open is what looking did, not an action: z never undoes it
		id = s.undo.push(action, delta)
	}
	tagJSON(w, http.StatusOK, tagResponse{OK: true, Action: action, ID: id, Account: acct.Name, IDs: escapeIDs(exist), Changes: changes,
		Groups: groupViews(write), Epoch: at.Epoch, Gen: at.Gen})
}

// undoTag reverts the action named by id, or the most recent one, on the
// messages still as it left them (undoGroups). Those it finds changed
// since are left alone: neither resurrected nor restored twice.
func (s *Server) undoTag(w http.ResponseWriter, r *http.Request, id string) {
	e, ok := s.undo.find(id)
	if !ok {
		undoFail(w, http.StatusConflict, "nothing to undo", undoGone)
		return
	}
	if e.attn != nil {
		s.undoAttn(w, r, e)
		return
	}
	account := e.delta.Account
	if s.readOnly(account) {
		undoFail(w, http.StatusConflict, readOnlyMsg(account), undoLater)
		return
	}
	acct := s.byName[account]
	us := undoGroups(e.delta)
	// Read first so an id someone else already put back isn't counted as
	// restored below; the write judges each line again itself.
	pre, err := s.snapshot(r.Context(), acct, e.delta.ids())
	if err != nil {
		log.Printf("tag %s undo lookup: %v", account, err)
		undoFail(w, http.StatusInternalServerError, "notmuch failed", undoLater)
		return
	}
	op := eligible(account, us, pre)
	if op.empty() {
		s.undo.remove(e.id)
		tagJSON(w, http.StatusConflict, tagError{Error: nothingLeft, Undo: undoGone, Spent: true})
		return
	}
	s.quiet(op)
	s.claim(op)
	if err := s.tagBatch(acct, op.Groups); err != nil {
		s.failed(w, r, acct, op, op, err, e.id)
		return
	}
	// The write is in: noted at once, as any write, so a pull overlapping
	// it can't lose it before it reaches Gmail (the replay may then
	// re-apply it to a message changed meanwhile: SPEC.md's known limit).
	// The read below only decides what the answer and the view name.
	s.undo.remove(e.id)
	s.written(op, true)
	ctx, cancel := context.WithTimeout(context.Background(), threadLookup)
	defer cancel()
	post, err := s.snapshot(ctx, acct, op.ids())
	got := holding(op, post)
	if err != nil { // the write succeeded: answer with what it was given
		log.Printf("tag %s: reading back an undo: %v", account, err)
		got = op
	}
	if got.empty() {
		s.viewChanged(windowFrom(r), s.threadsOf(acct, op.ids()))
		tagJSON(w, http.StatusConflict, tagError{Error: nothingLeft, Undo: undoGone, Spent: true})
		return
	}
	at := s.viewChanged(windowFrom(r), s.threadsOf(acct, got.ids()))
	tagJSON(w, http.StatusOK, tagResponse{OK: true, Action: "undo", ID: e.id, Account: account,
		IDs: escapeIDs(got.ids()), Changes: got.changes(), Groups: groupViews(got), Undid: e.action,
		Epoch: at.Epoch, Gen: at.Gen})
}

// failed answers a write (or, with entry, an undo) notmuch failed. It may
// still have committed part of op: notmuch closes the database, committing
// what it did, when it fails on its own. So the ids are read again: if
// none of delta's changes (what op would change, none of which held just
// before) holds now, nothing landed and it is a plain failure, an undo's
// entry kept for z to try again. If any holds, ours or another writer's
// (the read can't tell), or the read fails, the outcome is uncertain.
func (s *Server) failed(w http.ResponseWriter, r *http.Request, acct notmuch.Account, op, delta tagOp, err error, entry string) {
	log.Printf("tag %s %v: %v", op.Account, op.changes(), err)
	ctx, cancel := context.WithTimeout(context.Background(), threadLookup)
	defer cancel()
	post, rerr := s.snapshot(ctx, acct, delta.ids())
	if rerr != nil {
		log.Printf("tag %s: reading back a failed write: %v", op.Account, rerr)
	}
	if rerr != nil || slices.ContainsFunc(delta.Groups, func(g notmuch.TagGroup) bool {
		return slices.ContainsFunc(g.IDs, func(id string) bool {
			tags, ok := post[id]
			return ok && slices.ContainsFunc(g.Changes, func(c string) bool { return holds(tags, c) })
		})
	}) {
		outcome := ""
		if entry != "" {
			s.undo.remove(entry)
			outcome = undoDropped
		}
		s.uncertain(w, r, op, outcome)
		return
	}
	e := tagError{Error: "notmuch failed"}
	status := http.StatusInternalServerError
	if errors.Is(err, notmuch.ErrLocked) {
		w.Header().Set("Retry-After", "2")
		e.Error, status = "locked", http.StatusServiceUnavailable
	}
	if entry != "" {
		e.Undo = undoLater
	}
	tagJSON(w, status, e)
}

// uncertain answers a write that may have partly applied. Nothing of it
// is recorded: no undo entry (an undo's is dropped, outcome), no
// NoteWrite, whose replay after a sync would apply what may never have
// landed. A push is requested and the view goes out unnamed, so every
// page fetches again; the page says so and never retries.
func (s *Server) uncertain(w http.ResponseWriter, r *http.Request, op tagOp, outcome string) {
	s.written(op, false)
	at := s.viewChanged(windowFrom(r), nil)
	tagJSON(w, http.StatusInternalServerError, tagError{Error: errUncertain, Undo: outcome, Epoch: at.Epoch, Gen: at.Gen})
}

// quiet: mail a write returns to the inbox is the user's own, not new: it
// goes quiet before notmuch has it (docs/attention.md "As built:
// arrival").
func (s *Server) quiet(op tagOp) {
	if in := op.taking("+inbox"); s.Attention != nil && len(in) > 0 {
		s.Attention.Quiet(op.Account, in)
	}
}

// claim: mail a write takes out of spam or trash is claimed for the image
// proxy's prefetch before notmuch has it (docs/trackers.md "Settled for
// 4d", D2), so a message held when it arrived that no pass had reached is
// never fetched for because the reader rescued it. A claim that can't be
// written doesn't stop the write.
func (s *Server) claim(op tagOp) {
	if ids := op.unholding(); s.Images != nil && len(ids) > 0 {
		if _, err := s.Images.MarkSeen(op.Account, ids); err != nil {
			log.Printf("tag %s: the image proxy's claim couldn't be written", op.Account)
		}
	}
}

func (s *Server) tagBatch(acct notmuch.Account, groups []notmuch.TagGroup) error {
	// Not the request context: a write that has started should finish even if
	// the tab navigates away; the lock wait is bounded either way.
	ctx := context.Background()
	if s.TagTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.TagTimeout)
		defer cancel()
	}
	return acct.TagGroups(ctx, groups)
}

// written tells the sync engine about a write: with note, NoteWrite per
// group (so a write that raced a sync, or that lieer refused to push, is
// re-applied and pushed), and a debounced push. The status file's unread
// count follows, debounced too.
func (s *Server) written(op tagOp, note bool) {
	if op.empty() {
		return
	}
	s.statusSoon()
	// Mail back in the inbox (an undone archive) may have no verdict, and
	// the push that follows may report nothing changed: no sync kicks it.
	if s.Attention != nil && len(op.taking("+inbox")) > 0 {
		s.Attention.Kick(op.Account)
	}
	if s.Syncer == nil {
		return
	}
	if note {
		for _, g := range op.Groups {
			s.Syncer.NoteWrite(op.Account, g.Changes, g.IDs)
		}
	}
	if err := s.Syncer.RequestPush(op.Account); err != nil {
		log.Printf("push %s: %v", op.Account, err)
	}
}

func (s *Server) tagLookupFail(w http.ResponseWriter, acct notmuch.Account, action string, err error) {
	log.Printf("tag %s %s lookup: %v", acct.Name, action, err)
	tagFail(w, http.StatusInternalServerError, "notmuch failed")
}

// newest returns the newest of ids that exists in acct ("" if none does),
// Spam and Trash included: the ids are the page's own.
func (s *Server) newest(ctx context.Context, acct notmuch.Account, ids []string) (string, error) {
	chunks := chunkIDs(ids)
	if len(chunks) > 1 {
		var winners []string
		for _, c := range chunks {
			n, err := s.newest(ctx, acct, c)
			if err != nil {
				return "", err
			}
			if n != "" {
				winners = append(winners, n)
			}
		}
		if len(winners) == 0 {
			return "", nil
		}
		// One winner per chunk, far fewer than the ids: the recursion ends.
		return s.newest(ctx, acct, winners)
	}
	got, err := acct.AllMessageIDs(ctx, notmuch.IDsQuery(ids))
	if err != nil || len(got) == 0 {
		return "", err
	}
	return got[0], nil
}

// lookup returns those of ids that also match and (a query), in chunks,
// under search.exclude_tags (attention corrections: inbox mail only).
func (s *Server) lookup(ctx context.Context, acct notmuch.Account, ids []string, and string) ([]string, error) {
	var out []string
	for _, c := range chunkIDs(ids) {
		got, err := acct.MessageIDs(ctx, notmuch.IDsQuery(c)+" and "+and)
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}

// snapshot is the tags of those of ids the account holds, Spam's and
// Trash's included (the ids are the page's own), one dump a chunk.
func (s *Server) snapshot(ctx context.Context, acct notmuch.Account, ids []string) (map[string][]string, error) {
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	out := map[string][]string{}
	for _, c := range chunkIDs(ids) {
		got, err := acct.MessageTags(ctx, notmuch.IDsQuery(c))
		if err != nil {
			return nil, err
		}
		for id, tags := range got {
			if want[id] {
				out[id] = tags
			}
		}
	}
	return out, nil
}

// chunkIDs splits ids so each chunk's query stays under maxQuery, counting
// the worst case where every byte is a doubled quote.
func chunkIDs(ids []string) [][]string {
	var out [][]string
	start, n := 0, 0
	for i, id := range ids {
		size := 2*len(id) + len(` or id:""`)
		if i > start && n+size > maxQuery {
			out = append(out, ids[start:i])
			start, n = i, 0
		}
		n += size
	}
	if start < len(ids) {
		out = append(out, ids[start:])
	}
	return out
}

// parseIDs decodes the space-separated ids field, at most max of them.
// Each token is percent-decoded with PathUnescape, which inverts
// url.QueryEscape (ids never contain spaces, so '+' never stands for one),
// url.PathEscape and encodeURIComponent alike.
func parseIDs(v string, max int) ([]string, error) {
	fields := strings.Fields(v)
	if len(fields) == 0 {
		return nil, errors.New("no ids")
	}
	if len(fields) > max {
		return nil, fmt.Errorf("more than %d ids", max)
	}
	out := make([]string, 0, len(fields))
	seen := make(map[string]bool, len(fields))
	for _, f := range fields {
		id, err := url.PathUnescape(f)
		if err != nil || !validID(id) {
			return nil, fmt.Errorf("bad id %q", f)
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

func validID(id string) bool {
	if id == "" || len(id) > maxIDBytes {
		return false
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func escapeIDs(ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = url.QueryEscape(id)
	}
	return out
}

func tagJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("tag response: %v", err)
	}
}

func tagFail(w http.ResponseWriter, status int, msg string) {
	tagJSON(w, status, tagError{Error: msg})
}

// ---- undo ------------------------------------------------------------------

// undoEntry is one undoable action: a tag write's deltas (what it changed
// of each message; undoTag reverses them), or, with attn set, an
// attention correction's inverse (correct.go), never both.
type undoEntry struct {
	id     string
	action string
	delta  tagOp
	attn   *attnUndo
}

// attnUndo is a correction's inverse and the messages whose threads an
// undo names: those it set, or the one a rule was previewed from. Threads
// are looked up at undo time; notmuch may have merged them since.
type attnUndo struct {
	inv  attention.Inverse
	msgs []string
}

// undoRing holds the last undoDepth actions of this server process. One
// user, one window: the process is the session.
type undoRing struct {
	mu      sync.Mutex
	entries []undoEntry // oldest first
}

func (u *undoRing) push(action string, delta tagOp) string {
	return u.add(undoEntry{action: action, delta: delta})
}

func (u *undoRing) pushAttn(action string, inv attention.Inverse, msgs []string) string {
	return u.add(undoEntry{action: action, attn: &attnUndo{inv, msgs}})
}

func (u *undoRing) add(e undoEntry) string {
	b := make([]byte, 8)
	rand.Read(b)
	e.id = hex.EncodeToString(b)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.entries = append(u.entries, e)
	if len(u.entries) > undoDepth {
		u.entries = slices.Delete(u.entries, 0, len(u.entries)-undoDepth)
	}
	return e.id
}

// find returns the entry with id, or the newest when id is "".
func (u *undoRing) find(id string) (undoEntry, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if id == "" {
		if len(u.entries) == 0 {
			return undoEntry{}, false
		}
		return u.entries[len(u.entries)-1], true
	}
	for _, e := range u.entries {
		if e.id == id {
			return e, true
		}
	}
	return undoEntry{}, false
}

func (u *undoRing) remove(id string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.entries = slices.DeleteFunc(u.entries, func(e undoEntry) bool { return e.id == id })
}

// ---- status ----------------------------------------------------------------

type syncStatus struct {
	LastSync *time.Time    `json:"lastSync"` // null until the first successful sync
	LastPush *time.Time    `json:"lastPush"`
	Failures int           `json:"failures"` // consecutive
	Running  bool          `json:"running"`
	LastErr  *string       `json:"lastErr"` // null after any success
	State    gmi.State     `json:"state"`
	Progress *ProgressView `json:"progress"` // the first pull's, while pulling
}

// status handles GET /status: per-account sync health, {} without a Syncer.
func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	out := map[string]syncStatus{}
	if s.Syncer != nil {
		for _, a := range s.Accounts {
			st, err := s.Syncer.Status(a.Name)
			if err != nil {
				log.Printf("status %s: %v", a.Name, err)
				continue
			}
			v := syncStatus{Failures: st.Failures, Running: st.Running, State: st.State, Progress: viewOf(a.Name, st).Progress}
			if !st.LastSync.IsZero() {
				v.LastSync = &st.LastSync
			}
			if !st.LastPush.IsZero() {
				v.LastPush = &st.LastPush
			}
			if st.LastErr != nil {
				msg := st.LastErr.Error()
				v.LastErr = &msg
			}
			out[a.Name] = v
		}
	}
	tagJSON(w, http.StatusOK, out)
}
