package web

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The local inbox's snapshot (docs/phone-local.md, "The snapshot" and "As
// built: 2a"): Inbox's first page as one JSON object, the copy the shell
// keeps on the phone and the bytes whose SHA-256 the check-in answers.
// Its bytes are a function of the mail, the attention verdicts and the
// configuration alone: no clock, zone, view label, session or anything of
// the request is in them, so the same mail gives the same bytes on every
// request, to every phone and across restarts, and the check-in's hash can
// prove a copy the phone stored days ago.
const PhoneSnapshotPath = "/phone/snapshot"

// inboxQuery is Inbox's query, which Later and Noise are cut from too.
const inboxQuery = "tag:inbox"

// The snapshot's bounds. The shell checks each again; text is counted in
// code points and ids in UTF-8 bytes, on both sides.
const (
	snapTextMax  = 300     // a row's authors and subject, a fold's authors
	snapMsgMax   = 1 << 10 // a row's msg
	snapIDsMax   = 500     // a row's ids and rest together, by count
	snapIDsBytes = 16 << 10
)

// snapshotMax bounds the whole body.
const snapshotMax = 1 << 20

// errSnapshotSize: the snapshot would pass snapshotMax. It is never cut
// to fit: a shorter object would say the inbox is something it isn't.
var errSnapshotSize = errors.New("the snapshot is over its size bound")

// snapshotDoc is the snapshot, its keys in the order the struct gives
// them. Every slice is non-nil, so an empty one is [] and never null.
type snapshotDoc struct {
	Version  int        `json:"version"`
	Accounts []string   `json:"accounts"`
	Failed   []string   `json:"failed"`
	Sections bool       `json:"sections"`
	Rows     []snapRow  `json:"rows"`
	Fold     []snapFold `json:"fold"`
	More     bool       `json:"more"`
	Unsorted int64      `json:"unsorted"`
}

// snapRow is one thread. IDs are its matched message ids and Rest the
// thread's others, raw: what a row acts on. A row whose ids pass the
// bounds is Heavy and carries none, so it can be read and opened but
// never acted on from the copy.
type snapRow struct {
	Account string   `json:"account"`
	Thread  string   `json:"thread"`
	URL     string   `json:"url"`
	IDs     []string `json:"ids"`
	Rest    []string `json:"rest"`
	Heavy   bool     `json:"heavy"`
	Authors string   `json:"authors"`
	Subject string   `json:"subject"`
	Total   int      `json:"total"`
	Unread  bool     `json:"unread"`
	Flagged bool     `json:"flagged"`
	Attach  bool     `json:"attach"`
	TS      int64    `json:"ts"`
	Attn    string   `json:"attn"`
	By      string   `json:"by"`
	Msg     string   `json:"msg"`
	Why     *snapWhy `json:"why"`
	Sec     string   `json:"sec"`
	Snip    string   `json:"snip"`
	// Usual is what a swipe left on the row does (usualOf): one of its two
	// words on a sorted row that can be acted on, "" on an unsorted one.
	Usual string `json:"usual"`
}

// snapFold is Later's or Noise's row under a sectioned Inbox.
type snapFold struct {
	View    string `json:"view"`
	Name    string `json:"name"`
	Authors string `json:"authors"`
	Count   string `json:"count"`
	More    bool   `json:"more"`
	Unread  bool   `json:"unread"`
	Href    string `json:"href"`
}

// snapWhy is a row's why-line (whyOf): fixed words, never the mail's.
type snapWhy struct {
	Kind string `json:"kind"`
	By   string `json:"by"`
	Mine bool   `json:"mine"`
}

// snapshotBytes is the snapshot's bytes now, or errSnapshotSize, or ctx's
// error once ctx has ended: a read that ctx cut short is no failed account
// and no missing snippet, so nothing of that build is hashed or kept. An
// account whose query failed is named in failed and has no rows; a
// snippet that didn't read is "". It writes nothing and marks nothing
// read.
func (s *Server) snapshotBytes(ctx context.Context) ([]byte, error) {
	d := s.listData(ctx, "inbox", inboxQuery, 0)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, name := range d.failed {
		log.Printf("snapshot %s: the inbox didn't read", name)
	}
	for _, a := range s.Accounts {
		if _, ok := d.nameErrs[a.Name]; ok {
			log.Printf("snapshot %s: user.name didn't read", a.Name)
		}
	}
	items, more := d.rows, d.more
	if len(items) > PerPage {
		items, more = items[:PerPage], true
	}
	snips, err := s.snippetsOf(ctx, items)
	if err != nil {
		return nil, err
	}
	doc := snapshotDoc{
		Version:  1,
		Accounts: make([]string, 0, len(s.Accounts)),
		Failed:   append([]string{}, d.failed...),
		Sections: d.sections,
		Rows:     make([]snapRow, 0, len(items)),
		Fold:     make([]snapFold, 0, len(d.fold)),
		More:     more,
		Unsorted: d.unsorted,
	}
	for _, a := range s.Accounts {
		doc.Accounts = append(doc.Accounts, a.Name)
	}
	for _, it := range items {
		doc.Rows = append(doc.Rows, snapRowOf(it, snips[it.Account+"/"+it.Thread]))
	}
	for _, f := range d.fold {
		doc.Fold = append(doc.Fold, snapFold{View: f.View, Name: f.Name, Authors: snapText(f.Authors, snapTextMax), Count: f.Count, More: f.More, Unread: f.Unread, Href: f.Href})
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	if len(b) > s.snapshotMax {
		return nil, errSnapshotSize
	}
	return b, nil
}

func snapRowOf(it listItem, snip string) snapRow {
	ids, rest := cleanIDs(matchedIDs(it.t.Query[0])), cleanIDs(matchedIDs(it.t.Query[1]))
	n := 0
	for _, id := range ids {
		n += len(id)
	}
	for _, id := range rest {
		n += len(id)
	}
	usable := usableIDs(ids, rest)
	r := snapRow{
		Account: it.Account,
		Thread:  it.Thread,
		URL:     it.URL,
		IDs:     ids,
		Rest:    rest,
		Heavy:   len(ids)+len(rest) > snapIDsMax || n > snapIDsBytes || !usable,
		Authors: snapText(it.Authors, snapTextMax),
		Subject: snapText(it.Subject, snapTextMax),
		Total:   it.t.Total,
		Unread:  slices.Contains(it.t.Tags, "unread"),
		Flagged: slices.Contains(it.t.Tags, "flagged"),
		Attach:  slices.Contains(it.t.Tags, "attachment"),
		TS:      it.t.Timestamp,
		Attn:    string(it.Attn),
		Snip:    snapText(snip, snippetMax),
	}
	if it.Attn != "" {
		r.Usual = it.usual
		r.By, r.Msg = it.AttnBy, string([]rune(it.msg))
		if it.why != nil {
			r.Why = &snapWhy{Kind: it.why.Kind, By: it.why.By, Mine: it.why.Mine}
		}
		// The shell takes a sorted row's msg only as one of its matched
		// ids. An id can't be cut and still name its message, so one past
		// its bound is none; and a row whose msg is none, or no id of its
		// own, goes out as one that can't be acted on from the copy,
		// never as one that would make the phone refuse the whole
		// snapshot.
		if !usable || r.Msg == "" || len(r.Msg) > snapMsgMax || !slices.Contains(ids, r.Msg) {
			r.Msg, r.Heavy = "", true
		}
		// Nor does the shell take a sorted row it can act on with no
		// usual: usualOf has none only for a thread with no matched ids,
		// which is heavy already, and this holds it so.
		if r.Usual == "" {
			r.Heavy = true
		}
	}
	if r.Heavy {
		r.IDs, r.Rest = []string{}, []string{}
	}
	if it.sec != nil {
		r.Sec = it.sec.Key
	}
	return r
}

// cleanIDs is ids as JSON will carry them, never nil.
func cleanIDs(ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = string([]rune(id))
	}
	return out
}

// usableIDs reports whether the shell would take a row's ids as they
// are (shell-list.js validRow): one matched id or more, none empty, none
// holding a control character, none twice. A Message-ID is whatever its
// sender wrote, and a row whose ids the shell wouldn't take goes out
// heavy, never as one that makes the phone refuse the whole snapshot.
func usableIDs(ids, rest []string) bool {
	if len(ids) == 0 {
		return false
	}
	seen := make(map[string]bool, len(ids)+len(rest))
	for _, l := range [][]string{ids, rest} {
		for _, id := range l {
			if id == "" || seen[id] || strings.ContainsFunc(id, func(r rune) bool { return r < 0x20 || r >= 0x7f && r <= 0x9f }) {
				return false
			}
			seen[id] = true
		}
	}
	return true
}

// snapText is s as JSON will carry it (each invalid byte U+FFFD, as
// encoding/json writes one), cut to max code points on a rune boundary,
// so what the server bounded is what the shell counts.
func snapText(s string, max int) string {
	rs := []rune(s)
	return string(rs[:min(len(rs), max)])
}

// ---- the route -------------------------------------------------------------

// phoneSnapshot answers the snapshot to the phone's session (the route
// isn't a Pairing one, so nothing reaches it without). Only at its path as
// spelled, with no query. A snapshot over its bound is a 500, never a
// shorter object; one not built within snapshotWait is a 503.
func (s *Server) phoneSnapshot(w http.ResponseWriter, r *http.Request) {
	if _, ok := phoneOf(r); !ok || r.URL.EscapedPath() != PhoneSnapshotPath || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.snapshotWait)
	defer cancel()
	b, err := s.snapshotBytes(ctx)
	if err != nil && ctx.Err() != nil {
		log.Print("snapshot: not built in time")
		http.Error(w, "the inbox took too long to read", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		log.Printf("snapshot: %s", snapshotFailure(err))
		http.Error(w, "the inbox couldn't be read", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.Write(b)
}

// snapshotFailure is what the log says of a snapshot that wasn't built:
// fixed words, never an error's own.
func snapshotFailure(err error) string {
	if errors.Is(err, errSnapshotSize) {
		return "over its size bound"
	}
	return "didn't encode"
}

// ---- snippets --------------------------------------------------------------

// snippetKeep bounds the snippets kept, the oldest dropped first.
const snippetKeep = 2048

type snippetKey struct{ account, id string }

// snippetCache keeps the snapshot's snippets by account and message id.
// A completed sync of an account drops its entries and advances its
// epoch (Synced): a sync can replace the file under a Message-ID, and a
// read begun before the drop is never stored after it.
type snippetCache struct {
	mu    sync.Mutex
	m     map[snippetKey]string
	order []snippetKey // oldest first
	epoch map[string]uint64
	max   int // snippetKeep; only a test sets another
}

func (c *snippetCache) get(account, id string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[snippetKey{account, id}]
	return v, ok
}

func (c *snippetCache) epochOf(account string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.epoch[account]
}

// put keeps v unless account's entries were dropped since epoch was read.
func (c *snippetCache) put(account string, epoch uint64, id, v string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.epoch[account] != epoch {
		return
	}
	k := snippetKey{account, id}
	if c.m == nil {
		c.m = map[snippetKey]string{}
	}
	if _, ok := c.m[k]; !ok {
		c.order = append(c.order, k)
	}
	c.m[k] = v
	for len(c.order) > c.max {
		delete(c.m, c.order[0])
		c.order = c.order[1:]
	}
}

func (c *snippetCache) drop(account string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.epoch == nil {
		c.epoch = map[string]uint64{}
	}
	c.epoch[account]++
	c.order = slices.DeleteFunc(c.order, func(k snippetKey) bool {
		if k.account == account {
			delete(c.m, k)
			return true
		}
		return false
	})
}

// Synced is a sync of account having ended, whatever it did: its
// snippets are read again, since the file under a Message-ID may have
// been replaced.
func (s *Server) Synced(account string) { s.snippets.drop(account) }

// snippetsOf is each item's snippet by "account/thread": snippet() of
// the newest matched message, the last of the matched ids (notmuch lists
// them oldest first, as attnBy reads them), never an unmatched reply.
// What the cache lacks is read in one notmuch run an account. A read that
// fails leaves its rows "" and is never kept; it is logged as a count. Once
// ctx has ended it returns ctx's error and keeps nothing it read.
func (s *Server) snippetsOf(ctx context.Context, items []listItem) (map[string]string, error) {
	type read struct {
		account, id, v string
		epoch          uint64
	}
	var keep []read
	out := map[string]string{}
	want := map[string]map[string]string{} // account → id → "account/thread"
	for _, it := range items {
		ids := matchedIDs(it.t.Query[0])
		if len(ids) == 0 {
			continue
		}
		id, key := ids[len(ids)-1], it.Account+"/"+it.Thread
		if v, ok := s.snippets.get(it.Account, id); ok {
			out[key] = v
			continue
		}
		if want[it.Account] == nil {
			want[it.Account] = map[string]string{}
		}
		want[it.Account][id] = key
	}
	for _, a := range s.Accounts {
		keys := want[a.Name]
		if len(keys) == 0 {
			continue
		}
		ids := make([]string, 0, len(keys))
		for id := range keys {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		epoch := s.snippets.epochOf(a.Name)
		msgs, err := a.Texts(ctx, ids)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			log.Printf("snapshot %s: %d snippets didn't read", a.Name, len(ids))
			continue
		}
		got := map[string]bool{}
		for i := range msgs {
			m := &msgs[i]
			key, ok := keys[m.ID]
			if !ok || got[m.ID] {
				continue
			}
			got[m.ID] = true
			v := snippet(m)
			out[key] = v
			keep = append(keep, read{a.Name, m.ID, v, epoch})
		}
		if n := len(ids) - len(got); n > 0 {
			log.Printf("snapshot %s: %d snippets didn't read", a.Name, n)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, k := range keep {
		s.snippets.put(k.account, k.epoch, k.id, k.v)
	}
	return out, nil
}

// previewWait is the most the phone's list waits for its rows' snippets,
// and previewRead the most a read it stopped waiting for goes on.
const (
	previewWait = 500 * time.Millisecond
	previewRead = 10 * time.Second
)

// previews is snippetsOf for a page of the phone's lists, each account
// read on its own: those that answered within previewWait, the rest without
// one, so a preview never fails the page nor holds it for longer. A slower
// read goes on without the page and is kept, or an account that always took
// longer would never have a preview.
func (s *Server) previews(ctx context.Context, items []listItem) map[string]string {
	byAccount := map[string][]listItem{}
	for _, it := range items {
		byAccount[it.Account] = append(byAccount[it.Account], it)
	}
	read := make(chan map[string]string, len(byAccount))
	for _, its := range byAccount {
		s.previewReads.Go(func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), previewRead)
			defer cancel()
			if s.onPreviewRead != nil {
				s.onPreviewRead()
			}
			snips, _ := s.snippetsOf(ctx, its)
			read <- snips
		})
	}
	out := map[string]string{}
	late := time.NewTimer(s.previewWait)
	defer late.Stop()
	for range byAccount {
		select {
		case snips := <-read:
			maps.Copy(out, snips)
		case <-late.C:
			log.Print("list: the previews weren't read in time")
			return out
		case <-ctx.Done():
			return out
		}
	}
	return out
}
