package web

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jmckible/pneu/internal/unsub"
	"html/template"
	"log"
	"maps"
	"math"
	"mime"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jmckible/pneu/internal/attention"
	"github.com/jmckible/pneu/internal/notmuch"
)

// PerPage is the default threads per list page.
const PerPage = 50

// ---- list ------------------------------------------------------------------

type row struct {
	Account string
	Thread  string
	URL     string
	MsgIDs  string // matched ids, url.QueryEscape'd, space-separated: star, unread
	// ThreadIDs is every message of the thread (matched and unmatched, the
	// excluded left out), same form: archive and trash act on all of them.
	ThreadIDs  string
	Gmail      string // /gmail/{account}/{thread}: redirects to the newest message in Gmail
	Class      string
	Authors    string // first names when there are several (shortAuthors)
	AllAuthors string // the whole list, for the tooltip
	Subject    string
	Total      int
	Flagged    bool // Class's word again, for the phone's icons, as Attach
	Attach     bool
	Date       string
	ISO        string
	Title      string // absolute local date, for the tooltip
	// Attn is the thread's attention (data-attn) on Inbox, Later and Noise,
	// for an account whose inbox is sorted by it; "" otherwise. AttnBy is
	// who decided it and AttnMsg the message that did (correct.go attnBy;
	// url.PathEscape'd, as data-msgid): the one a rule preview reads.
	Attn    attention.Level
	AttnBy  string
	AttnMsg string
	// Why is the why-line, a Later or Noise row's on the desk. nil on every
	// other, and on the phone.
	Why *rowWhy
	// Snip is the phone's preview of the message (previews); the desk's
	// rows never have one.
	Snip string
	// Usual is what the row's thread usually gets (usualOf on its inbox
	// messages: "archive", "trash" or ""): on Later and Noise its part in
	// the sweep, and on the phone's Inbox, Later and Noise what a swipe
	// left does (touch.js swipeAct); "" on every other row, the desk's
	// Inbox rows among them.
	Usual string
	// Section, on a sectioned Inbox, is the header drawn above the first
	// row of each section on the page: nil on every other row.
	Section *listSection
}

// rowWhy is a Later or Noise row's why-line (docs/inbox.md, 5), from the
// verdict that placed the thread (attnBy): what it says the mail is, when
// it says, and who decided. Both are fixed words for the engine's enums,
// never anything the mail wrote. Mine: the user's own rule decided, which
// nothing else will look at again (drawn in the accent).
type rowWhy struct {
	Kind, By string
	Mine     bool
}

// kindWords and byWords are the why-line's words: a kind, and a decider
// (correct.go's words: byNone has none, so no line).
var (
	kindWords = map[attention.Kind]string{
		attention.KindPerson: "person", attention.KindTransactional: "transactional", attention.KindNotification: "notification",
		attention.KindBulk: "bulk", attention.KindNoise: "noise",
	}
	byWords = map[string]string{byUser: "you", byRule: "your rule", byModel: "model", byAuto: "rule"}
)

// whyOf is the why-line for a thread placed by by's verdict of kind; nil
// when nothing judged it.
func whyOf(by string, kind attention.Kind) *rowWhy {
	w, ok := byWords[by]
	if !ok {
		return nil
	}
	return &rowWhy{Kind: kindWords[kind], By: w, Mine: by == byRule}
}

// usualOf is which of Archive and Trash a thread whose inbox messages
// are in usually gets: the phone strip's mark (docs/phone-native.md "The
// strip, for the thumb"), what a swipe left on its row does on the phone
// ("The swipe, by the mail") and a Later row's part in its sweep
// (docs/inbox.md, 5). Nothing with none, since there is nothing to file;
// Archive on an account attention doesn't sort, and wherever any message
// is a person's, unjudged or of no kind, because it loses nothing; Trash
// only when every one is machine mail, by its kind or by being at never,
// which is the user's word or a judge's that nobody needs it. Fixed words
// from the engine's enums, never anything the mail wrote.
func (s *Server) usualOf(account string, in []string) string {
	if len(in) == 0 {
		return ""
	}
	if !s.attnActive(account) {
		return usualArchive
	}
	for _, id := range in {
		v, ok := s.Attention.Verdict(account, id)
		if !ok {
			return usualArchive
		}
		if v.Attention == attention.Never {
			continue
		}
		switch v.Kind {
		case attention.KindTransactional, attention.KindNotification, attention.KindBulk, attention.KindNoise:
		default:
			return usualArchive
		}
	}
	return usualTrash
}

// usualOf's two words; its third is "", nothing to file.
const (
	usualArchive = "archive"
	usualTrash   = "trash"
)

// listSection is a sectioned Inbox's header (docs/inbox.md, 2): an <li>
// that isn't a row, its icon (Icon, a station-ico name) and its name.
type listSection struct {
	Key, Name, Icon string
}

var (
	sectionNow   = &listSection{Key: "now", Name: "Now", Icon: "now"}
	sectionToday = &listSection{Key: "today", Name: "Today", Icon: "inbox"}
)

type listPage struct {
	Page
	Rows  []row
	Prev  string
	Next  string
	Err   string
	Empty bool // show the mark as a watermark once the list is empty
	// Oldest is the view's oldest message date, unix seconds (0: unknown
	// or none), for the pager row's timeline (viewOldest; rendered by
	// OldestISO; app.js updatePager). Only a paged list carries it.
	Oldest int64
	// Unsorted is set on the last page of an attention list when a sorted
	// inbox was over snapBound: the date before which its mail isn't in
	// Inbox, Later or Noise (All has it).
	Unsorted string
	// Sections: the page is Inbox with some account sorted by attention,
	// in sections (rows' Section), taken again from the server after a
	// change on it.
	Sections bool
	// Sweep: Later or Noise with rows, where the phone draws the sweep's
	// button (docs/inbox.md, 5); the desk's is the key A.
	Sweep bool
}

// OldestISO is Oldest as data-oldest: RFC 3339 in the server's zone, as
// the rows' <time datetime> are, so the pager's year is the server's; ""
// when unknown.
func (p listPage) OldestISO() string {
	if p.Oldest <= 0 {
		return ""
	}
	return time.Unix(p.Oldest, 0).Local().Format(time.RFC3339)
}

// Paged says the view has more than one page: the pager row shows its
// buttons and timeline (list.html). An unpaged list keeps the row, empty.
func (p listPage) Paged() bool { return p.Prev != "" || p.Next != "" }

// list serves a merged view. An empty fixed query means "use ?q=" (search).
func (s *Server) list(view, title, fixed string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		query, userQuery, title := fixed, "", title
		if fixed == "" {
			userQuery = q.Get("q")
			query = userQuery
			if strings.TrimSpace(query) != "" {
				title = query
			}
		}
		// A page out of range (ErrRange is the largest int) reads as past
		// the end: merged searches nothing.
		page, err := strconv.Atoi(q.Get("page"))
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			page = 0
		}
		page = max(page, 0)

		data := listPage{Page: s.page(r, title, userQuery, s.viewLabel())}
		data.View = view
		status := http.StatusOK
		if strings.TrimSpace(query) != "" {
			d := s.listData(r.Context(), view, query, page)
			for _, name := range d.failed {
				log.Printf("search %q: %v", query, d.errs[name])
			}
			for _, a := range s.Accounts {
				if err, ok := d.nameErrs[a.Name]; ok {
					log.Printf("list %s: user.name: %v", a.Name, err)
				}
			}
			data.Sections = d.sections
			var snips map[string]string
			if data.Phone {
				snips = s.previews(r.Context(), d.rows)
			}
			for i, it := range d.rows {
				rw := it.row
				if view == "later" || view == "noise" {
					rw.Why, rw.Usual = it.why, it.usual
				}
				if data.Phone {
					rw.Usual = it.usual
					rw.Snip = snapText(snips[it.Account+"/"+it.Thread], snippetMax)
					rw.Why = nil
				}
				if i == 0 || d.rows[i-1].sec != it.sec {
					rw.Section = it.sec
				}
				data.Rows = append(data.Rows, rw)
			}
			data.Sweep = (view == "later" || view == "noise") && len(data.Rows) > 0
			if len(d.failed) > 0 {
				errs := make([]error, len(d.failed))
				for i, name := range d.failed {
					errs[i] = d.errs[name]
				}
				data.Err = errors.Join(errs...).Error()
				if len(d.rows) == 0 {
					status = http.StatusBadRequest
					if view != "search" {
						status = http.StatusInternalServerError
					}
				}
			}
			pageURL := func(n int) string {
				v := url.Values{}
				if userQuery != "" {
					v.Set("q", userQuery)
				}
				if n > 0 {
					v.Set("page", strconv.Itoa(n))
				}
				path := r.URL.Path
				if len(v) == 0 {
					return path
				}
				return path + "?" + v.Encode()
			}
			if page > 0 {
				data.Prev = pageURL(min(page-1, maxListPage))
			}
			if d.more {
				data.Next = pageURL(page + 1)
			} else if d.unsorted > 0 {
				data.Unsorted = time.Unix(d.unsorted, 0).Local().Format("Jan 2, 2006")
			}
			// A list cut by attention has no exact oldest short of reading
			// every thread: its timeline stays hidden.
			if data.Paged() && len(data.Rows) > 0 && !d.cut {
				data.Oldest = s.viewOldest(r.Context(), data.Label, query, view == "search")
			}
		}
		// Rendered with rows too: triage can empty the list in place, and
		// app.css shows the mark only once no row is left.
		data.Empty = data.Err == "" && strings.TrimSpace(query) != ""
		s.render(w, status, "list", data)
	}
}

// listData is what a list shows, made once for every way of showing it:
// the page (list) and the phone's snapshot (snapshot.go) both read it, so
// the two share the merge, the attention order, the folds and the errors.
// It reads no request and no clock but what row's dates read, which only
// the page shows.
type listData struct {
	rows []listItem
	fold []foldRow
	// sections: Inbox with some account sorted by attention, in Now and
	// Today; fold is Later and Noise for the snapshot.
	sections bool
	more     bool
	// cut: attention cut the list, so it isn't the query's every thread.
	cut      bool
	unsorted int64 // mergedList's
	// failed names the accounts whose query failed, in the server's order;
	// errs is each one's error, for the caller to log as it may.
	failed []string
	errs   map[string]error
	// nameErrs is each account whose user.name didn't read: its rows show
	// the name, not "me".
	nameErrs map[string]error
}

// listItem is one thread of a list: the page's row, and what the page
// draws only on some rows or not at all.
type listItem struct {
	row
	t notmuch.ThreadSummary
	// msg is the message that decided the thread's attention (attnBy),
	// raw; "" when the row has none.
	msg string
	// why is the why-line of every row a verdict placed, and usual what
	// its thread usually gets; the page draws the why on Later and Noise
	// alone, and carries usual there and on the phone's Inbox.
	why   *rowWhy
	usual string
	// sec is the row's own section on a sectioned list; the page draws
	// its header above the first row of each.
	sec *listSection
}

// listData is page (0-based) of view, query's threads merged across the
// accounts.
func (s *Server) listData(ctx context.Context, view, query string, page int) listData {
	m := s.merged(ctx, query, page, attnViews[view])
	selves, nameErrs := s.selves(ctx)
	d := listData{sections: view == "inbox" && m.cut, more: m.more, cut: m.cut, unsorted: m.unsorted, failed: m.failed, errs: m.errs, nameErrs: nameErrs}
	var to map[string]string
	if view == "sent" {
		to = s.sentTo(ctx, m.threads, selves)
	}
	for _, t := range m.threads {
		it := listItem{row: s.row(t, selves[t.Account]), t: t}
		if v, ok := to[t.Account+"/"+t.Thread]; ok {
			it.Authors, it.AllAuthors = v, v
		}
		it.Attn = m.levels[t.Account+"/"+t.Thread]
		if it.Attn != "" {
			var kind attention.Kind
			in := matchedIDs(t.Query[0])
			it.AttnBy, it.msg, kind = s.attnBy(t.Account, in, it.Attn)
			it.AttnMsg = url.PathEscape(it.msg)
			it.why = whyOf(it.AttnBy, kind)
			it.usual = s.usualOf(t.Account, in)
		}
		if d.sections {
			it.sec = sectionToday
			if section(it.Attn) == 0 {
				it.sec = sectionNow
			}
		}
		d.rows = append(d.rows, it)
	}
	if d.sections {
		d.fold = s.fold(m.snaps, selves)
	}
	return d
}

// mergedList is one page of a merged view. levels are the threads'
// attention ("account/thread"), for an account sorted by it; cut says
// attention cut the list, so it isn't query's every thread. unsorted, when
// some sorted account's inbox is over snapBound, is the date before which
// its mail isn't in any of the attention lists. snaps are the snapshots
// the sorted accounts' threads came from, by account.
type mergedList struct {
	threads  []notmuch.ThreadSummary
	levels   map[string]attention.Level
	snaps    map[string]*inboxSnap
	more     bool
	cut      bool
	unsorted int64
	// failed names the accounts whose query failed, in the server's
	// order, and errs holds each one's error.
	failed []string
	errs   map[string]error
}

// maxListPage bounds ?page=: past it a list is empty, as past its end, and
// nothing is searched.
const maxListPage = 10000

// pageInRange says page can be searched: within maxListPage, and its
// (page+1)*per+1 threads an int.
func pageInRange(page, per int) bool {
	return page >= 0 && page <= maxListPage && per > 0 && page < (math.MaxInt-1)/per-1
}

// merged runs query on every account, newest first. Each account returns
// its first (page+1)*PerPage+1 threads, so the merged slice for this page is
// exact and one extra says whether a next page exists. Ties break on account
// order, then thread id. On Inbox a sorted account's threads at now come
// first (listOrder), each account's prefix taken in that order too.
//
// levels non-nil makes it one of the attention lists (attnViews): an account
// sorted by attention gives its first threads at those levels from its
// inbox snapshot (scan), which is the whole inbox, so the merge is as exact
// as an unsorted one; any other gives its every inbox thread to a list that
// shows today (Inbox) and none to the others.
func (s *Server) merged(ctx context.Context, query string, page int, levels []attention.Level) mergedList {
	per := s.PerPage
	sorted := make([]bool, len(s.Accounts))
	for i, a := range s.Accounts {
		sorted[i] = levels != nil && s.attnActive(a.Name)
	}
	// With no account sorted Inbox is tag:inbox, as it always was.
	out := mergedList{cut: levels != nil && (slices.Contains(sorted, true) || !slices.Contains(levels, attention.Today))}
	if !pageInRange(page, per) {
		return out
	}
	limit := (page+1)*per + 1
	type result struct {
		threads []notmuch.ThreadSummary
		levels  []attention.Level
		snap    *inboxSnap
		err     error
	}
	results := make([]result, len(s.Accounts))
	var wg sync.WaitGroup
	for i, a := range s.Accounts {
		switch {
		case sorted[i]:
			wg.Go(func() {
				res := &results[i]
				v, _, err := s.scan(ctx, a, scanInbox)
				if res.err = err; err == nil {
					res.snap = v.(*inboxSnap)
					res.threads, res.levels = res.snap.pick(levels, limit)
				}
			})
		case levels != nil && !slices.Contains(levels, attention.Today):
		default:
			wg.Go(func() {
				results[i].threads, results[i].err = a.Search(ctx, query, notmuch.SearchOpts{Limit: limit})
			})
		}
	}
	wg.Wait()
	type leveled struct {
		t notmuch.ThreadSummary
		l attention.Level
	}
	var all []leveled
	for i, a := range s.Accounts {
		res := results[i]
		if res.err != nil {
			if out.errs == nil {
				out.errs = map[string]error{}
			}
			out.failed = append(out.failed, a.Name)
			out.errs[a.Name] = res.err
			continue
		}
		for j, t := range res.threads {
			var l attention.Level
			if j < len(res.levels) {
				l = res.levels[j]
				if out.levels == nil {
					out.levels = map[string]attention.Level{}
				}
				out.levels[a.Name+"/"+t.Thread] = l
			}
			all = append(all, leveled{t, l})
		}
		if res.snap != nil {
			if out.snaps == nil {
				out.snaps = map[string]*inboxSnap{}
			}
			out.snaps[a.Name] = res.snap
			out.unsorted = max(out.unsorted, res.snap.cut)
		}
	}
	slices.SortStableFunc(all, func(a, b leveled) int {
		return listOrder(a.l, b.l, a.t, b.t, cmp.Compare(s.order[a.t.Account], s.order[b.t.Account]))
	})
	start, end := page*per, (page+1)*per
	out.more = len(all) > end
	for _, x := range all[min(start, len(all)):min(end, len(all))] {
		out.threads = append(out.threads, x.t)
	}
	return out
}

func (s *Server) row(t notmuch.ThreadSummary, me self) row {
	matched := escapeIDs(matchedIDs(t.Query[0]))
	thread := append(slices.Clone(matched), escapeIDs(matchedIDs(t.Query[1]))...)
	// attachment is notmuch's own index-time tag, on any message of the
	// thread.
	flagged, attach := slices.Contains(t.Tags, "flagged"), slices.Contains(t.Tags, "attachment")
	class := "row"
	if slices.Contains(t.Tags, "unread") {
		class += " unread"
	}
	if flagged {
		class += " flagged"
	}
	if attach {
		class += " attach"
	}
	subject := t.Subject
	if strings.TrimSpace(subject) == "" {
		subject = "(no subject)"
	}
	when := time.Unix(t.Timestamp, 0).Local()
	all := authors(t.Authors, me)
	return row{
		Account:    t.Account,
		Thread:     t.Thread,
		URL:        "/t/" + url.PathEscape(t.Account) + "/" + url.PathEscape(t.Thread),
		MsgIDs:     strings.Join(matched, " "),
		ThreadIDs:  strings.Join(thread, " "),
		Gmail:      "/gmail/" + url.PathEscape(t.Account) + "/" + url.PathEscape(t.Thread),
		Class:      class,
		Authors:    shortAuthors(all),
		AllAuthors: all,
		Subject:    subject,
		Total:      t.Total,
		Flagged:    flagged,
		Attach:     attach,
		Date:       shortDate(when, s.now()),
		ISO:        when.Format(time.RFC3339),
		Title:      longDate(when),
	}
}

// self is who "me" is in one account: its user.name and address.
type self struct{ Name, Email string }

// author says whether an author-list entry (a name, or a bare address) is me.
func (m self) author(n string) bool { return (m.Name != "" && n == m.Name) || m.address(n) }

func (m self) address(a string) bool { return m.Email != "" && strings.EqualFold(a, m.Email) }

// selves reads each account's user.name once and keeps it; a failed read
// is retried on the next list (the row then shows the name, not "me"),
// and is in errs by account.
func (s *Server) selves(ctx context.Context) (map[string]self, map[string]error) {
	out := make(map[string]self, len(s.Accounts))
	var errs map[string]error
	for _, a := range s.Accounts {
		if v, ok := s.userNames.Load(a.Name); ok {
			out[a.Name] = self{v.(string), a.Email}
			continue
		}
		name, err := a.UserName(ctx)
		if err != nil {
			if errs == nil {
				errs = map[string]error{}
			}
			errs[a.Name] = err
		} else {
			s.userNames.Store(a.Name, name)
		}
		out[a.Name] = self{name, a.Email}
	}
	return out, errs
}

// authors is notmuch's author list (matched, then "| " and unmatched;
// names only, or the address when a sender gave none) with the account's
// own name shown as "me", once, as Gmail does.
func authors(list string, me self) string { return strings.Join(authorList(list, me), ", ") }

// authorList is authors' names, in order.
func authorList(list string, me self) []string {
	var out []string
	seenMe := false
	for _, half := range strings.Split(list, "| ") {
		for _, n := range strings.Split(half, ", ") {
			if n == "" {
				continue
			}
			if me.author(n) {
				if seenMe {
					continue
				}
				n, seenMe = "me", true
			}
			out = append(out, n)
		}
	}
	return out
}

// sentTo is the Sent view's name column, "To: …" from each thread's newest
// matched (sent) message, keyed account/thread. One headers-only show per
// account; a failure leaves that account's rows on their authors.
func (s *Server) sentTo(ctx context.Context, threads []notmuch.ThreadSummary, selves map[string]self) map[string]string {
	owner := map[string]map[string]string{} // account → msgid → thread
	for _, t := range threads {
		if owner[t.Account] == nil {
			owner[t.Account] = map[string]string{}
		}
		for _, id := range matchedIDs(t.Query[0]) {
			owner[t.Account][id] = t.Thread
		}
	}
	out := map[string]string{}
	for _, a := range s.Accounts {
		ids := owner[a.Name]
		if len(ids) == 0 {
			continue
		}
		msgs, err := a.Headers(ctx, notmuch.IDsQuery(slices.Collect(maps.Keys(ids))))
		if err != nil {
			log.Printf("sent %s: headers: %v", a.Name, err)
			continue
		}
		newest := map[string]notmuch.Message{}
		for _, m := range msgs {
			th, ok := ids[m.ID]
			if !ok {
				continue
			}
			if cur, seen := newest[th]; !seen || m.Timestamp > cur.Timestamp {
				newest[th] = m
			}
		}
		for th, m := range newest {
			out[a.Name+"/"+th] = "To: " + recipients(m.Headers["To"], selves[a.Name])
		}
	}
	return out
}

// recipients names a To header's addresses for the list: display name,
// else address, and "me" for the account's own address.
func recipients(to string, me self) string {
	to = strings.TrimSpace(to)
	if to == "" {
		return "(no recipients)"
	}
	list, err := mail.ParseAddressList(to)
	if err != nil || len(list) == 0 { // unparsable, or an empty group
		return to // decoded already; show it as sent
	}
	names := make([]string, 0, len(list))
	for _, a := range list {
		switch {
		case me.address(a.Address):
			names = append(names, "me")
		case a.Name != "":
			names = append(names, a.Name)
		default:
			names = append(names, a.Address)
		}
	}
	return strings.Join(names, ", ")
}

func shortDate(t, now time.Time) string {
	now = now.Local()
	switch {
	case t.Year() == now.Year() && t.YearDay() == now.YearDay():
		return t.Format("3:04 PM")
	case t.Year() == now.Year():
		return t.Format("Jan 2")
	default:
		return t.Format("1/2/06")
	}
}

func longDate(t time.Time) string { return t.Format("Mon, Jan 2, 2006 at 3:04 PM") }

// ---- thread ----------------------------------------------------------------

var threadIDRE = regexp.MustCompile(`^[0-9a-f]{1,64}$`)

type messageView struct {
	ID       string // raw Message-ID
	MsgID    string // url.PathEscape(ID), for data-msgid and URLs
	Depth    int
	Pos      int // 1-based position among the shown messages
	Class    string
	FromName string
	FromAddr string
	// Monogram is the phone's card's initials (monogram), from the name
	// the page shows.
	Monogram string
	// Avatar is the /avatar path of the sender's photo, drawn over the
	// monogram on the phone; "" for none (avatar.go).
	Avatar string
	To     string
	Cc     string
	Date   string // long, for the tooltip
	ISO    string
	Clock  string
	// Day is the divider above the first message of each day: Rel, and Gap
	// when the thread went quiet before it (snippet.go).
	Day     bool
	Rel     string
	Gap     string
	when    time.Time
	FromMe  bool
	Snippet string // the folded row's line (snippet)
	ToNames string // recipientNames; To and Cc stay whole for the tooltip
	CcNames string
	Gmail   string
	Kind    string // "html" or "text"; "" when the message has no body
	BodyURL string
	// HoldImages keeps remote images behind a click: spam and trash, where
	// an open confirms the address. Everywhere else they load (app.js).
	HoldImages bool
	// Fold: mailframe.js folds the HTML body's trailing quote (messageView).
	Fold bool
	// Unsub: the message has a List-Unsubscribe header, so the key bar
	// shows X for it.
	Unsub bool
	Text  template.HTML
	// ReplyAll: Reply All would reach more than Reply (the phone's strip).
	ReplyAll bool
	Attach   []attachView
	Drive    []driveView // the thread's Drive files, on its newest message (thread sets it)
}

type attachView struct {
	Href   string
	Name   string
	Inline bool   // the part endpoint serves it inline: open it in a tab, don't force a download
	View   string // the in-app viewer's kind (attach.go partView); "" downloads only
}

type threadPage struct {
	Page
	Account  string
	Thread   string
	Subject  string
	Messages []messageView
	Total    int // len(Messages), for the "n of N" header
	// UnreadIDs are the shown unread messages, url.QueryEscape'd and
	// space-separated (the data-msgids form). The page does not tag on GET —
	// that would wait on the write lock during a pull; the browser POSTs
	// action=read with these after render.
	UnreadIDs string
	MsgIDs    string // every shown message, same form: what archive/trash/star send
	// In is "spam" or "trash" when the whole thread is excluded (opened from
	// those views), "" otherwise; app.js keys trash's no-op on it as the list
	// does on data-view. Any spam wins: trash must not add +trash to spam.
	In string
	// Attn is the thread's attention while its account is sorted and it
	// has inbox messages (AttnIDs, the data-msgids form): the thread
	// page's mark and its correction. AttnBy is who decided it.
	Attn    attention.Level
	AttnBy  string
	AttnIDs string
	// Usual is what this mail usually gets, the phone strip's mark
	// (usualOf): "archive", "trash" or "".
	Usual string
}

func (s *Server) thread(w http.ResponseWriter, r *http.Request) {
	acct, ok := s.account(r)
	id := r.PathValue("thread")
	if !ok || !threadIDRE.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	at := s.viewLabel()
	msgs, err := acct.Show(r.Context(), "thread:"+id)
	if err != nil {
		log.Printf("thread %s/%s: %v", acct.Name, id, err)
		http.Error(w, "notmuch failed", http.StatusInternalServerError)
		return
	}
	data := threadPage{Account: acct.Name, Thread: id}
	_, phone := phoneOf(r)
	// Trash/spam inside a live thread stays hidden, as in Gmail. A thread
	// that is all trash or spam (opened from those views) matches nothing
	// under exclude_tags; naming the tags lifts the exclusion and shows it.
	if !slices.ContainsFunc(msgs, func(m notmuch.Message) bool { return !m.Excluded }) {
		msgs, err = acct.Show(r.Context(), "thread:"+id+" and (tag:spam or tag:trash)")
		if err != nil {
			log.Printf("thread %s/%s: %v", acct.Name, id, err)
			http.Error(w, "notmuch failed", http.StatusInternalServerError)
			return
		}
		if len(msgs) > 0 {
			data.In = "trash"
		}
		if slices.ContainsFunc(msgs, func(m notmuch.Message) bool { return slices.Contains(m.Tags, "spam") }) {
			data.In = "spam"
		}
	}
	var shown, unread []string
	var drive []driveView
	var cards []*notmuch.Message // data.Messages[i]'s message
	for i := range msgs {
		m := &msgs[i]
		if m.Excluded {
			continue
		}
		shown = append(shown, url.QueryEscape(m.ID))
		if slices.Contains(m.Tags, "unread") {
			unread = append(unread, url.QueryEscape(m.ID))
		}
		if data.Subject == "" {
			data.Subject = m.Headers["Subject"]
		}
		v := s.messageView(acct, m, len(data.Messages) > 0, phone)
		v.Pos = len(data.Messages) + 1
		if phone {
			v.Clock = dayClock(v.when, s.now()) // in place of the dividers
		} else if n := len(data.Messages); n == 0 || v.Rel != data.Messages[n-1].Rel {
			v.Day = true
			if n > 0 {
				v.Gap = gapLabel(data.Messages[n-1].when, v.when)
			}
		}
		drive = mergeDrive(drive, driveViews(driveRefs(m), acct.Email))
		data.Messages = append(data.Messages, v)
		cards = append(cards, m)
	}
	if len(data.Messages) == 0 {
		http.NotFound(w, r)
		return
	}
	// On the newest message, which is always expanded: the one that first
	// linked a file is often an older, folded one.
	data.Messages[len(data.Messages)-1].Drive = drive
	if strings.TrimSpace(data.Subject) == "" {
		data.Subject = "(no subject)"
	}
	if phone {
		s.avatars(acct, cards, data.Messages)
	}
	data.Total = len(data.Messages)
	if !s.readOnly(acct.Name) { // no mark-read while the first pull runs
		data.UnreadIDs = strings.Join(unread, " ")
	}
	data.MsgIDs = strings.Join(shown, " ")
	if in := attnIDs(msgs); len(in) > 0 && s.attnActive(acct.Name) {
		data.Attn = s.Attention.Snapshot(acct.Name).Highest(in)
		data.AttnBy, _, _ = s.attnBy(acct.Name, in, data.Attn)
		data.AttnIDs = joinEscaped(in)
	}
	data.Usual = s.usualOf(acct.Name, attnIDs(msgs))
	data.Page = s.page(r, data.Subject, "", at)
	s.render(w, http.StatusOK, "thread", data)
}

// messageView renders m for the thread page. fold: a message shown before
// it in the thread may be what its trailing quote copies, so that quote
// folds (renderText for text, data-fold for mailframe.js); the first
// message's never does, so a forward or a reply to mail not in the thread
// shows whole. phone: the page is the phone's, whose attachments are
// what /part serves a phone (partInline, partView) and whose text body
// is unwrapped to its width (unwrapLines).
// mine is every account's address: notmuch reply leaves each out, the
// account's own by user.primary_email and the others by user.other_email,
// which pneu account add keeps.
func (s *Server) mine() []string {
	out := make([]string, len(s.Accounts))
	for i, a := range s.Accounts {
		out[i] = a.Email
	}
	return out
}

func (s *Server) messageView(acct notmuch.Account, m *notmuch.Message, fold, phone bool) messageView {
	esc := url.PathEscape(m.ID)
	prefix := "/part/" + url.PathEscape(acct.Name) + "/" + esc + "/"
	class := "message"
	unread := slices.Contains(m.Tags, "unread")
	if unread {
		class += " unread"
	}
	if slices.Contains(m.Tags, "flagged") {
		class += " flagged"
	}
	if !unread {
		class += " collapsed"
	}
	name, addr := splitAddress(m.Headers["From"])
	if acct.Email != "" && strings.EqualFold(addr, acct.Email) {
		class += " me"
	}
	when := time.Unix(m.Timestamp, 0).Local()
	an := analyzeFold(m, fold, phone)
	me := acct.Email != "" && strings.EqualFold(addr, acct.Email)
	shown := name
	if me {
		shown = "me"
	}
	v := messageView{
		ID:       m.ID,
		MsgID:    esc,
		Depth:    m.Depth,
		Class:    class,
		FromName: name,
		FromAddr: addr,
		Monogram: monogram(shown, addr),
		To:       m.Headers["To"],
		Cc:       m.Headers["Cc"],
		Date:     longDate(when),
		Clock:    clock(when),
		Rel:      relDay(when, s.now()),
		when:     when,
		FromMe:   me,
		Snippet:  snippet(m),
		ToNames:  recipientNames(m.Headers["To"], acct.Email),
		CcNames:  recipientNames(m.Headers["Cc"], acct.Email),
		ISO:      when.Format(time.RFC3339),
		Gmail:    gmailURL(acct.Email, m.Filename),
		Kind:     an.Kind,
		Text:     an.Text,
		Unsub:    unsub.HasList(acct.Maildir, m.Filename),
		ReplyAll: replyAllAdds(m.Headers, s.mine()),
	}
	if an.Kind == "html" {
		v.BodyURL = "/body/" + url.PathEscape(acct.Name) + "/" + esc
		v.HoldImages = holdImages(m.Tags)
		v.Fold = fold
	}
	for _, a := range an.Attachments {
		mt := effectiveType(a.Type, a.Name)
		v.Attach = append(v.Attach, attachView{Href: prefix + strconv.Itoa(a.Part), Name: a.Name, Inline: partInline(mt, phone), View: partView(mt, phone)})
	}
	return v
}

// monogram is the initials on a message's card on the phone: the first
// letter of each of the first two words of name (the name the page
// shows), upper-cased, a word's letter being its first visible letter or
// digit with the combining marks that follow it, and a word with none
// passed over; else addr's first; else "?". Never empty.
func monogram(name, addr string) string {
	var b strings.Builder
	n := 0
	for _, w := range strings.Fields(name) {
		if l := initial(w); l != "" {
			b.WriteString(l)
			if n++; n == 2 {
				break
			}
		}
	}
	if n > 0 {
		return b.String()
	}
	if l := initial(addr); l != "" {
		return l
	}
	return "?"
}

// initialMarks bounds the combining marks an initial keeps: a name of
// stacked marks would otherwise put all of them in the page.
const initialMarks = 3

// initial is s's first letter or digit, upper-cased, with up to
// initialMarks combining marks after it (a decomposed é is e and U+0301),
// or "" when s has none. The Hangul fillers are letters that draw
// nothing, so they are passed over, as is a mark with no letter before it.
func initial(s string) string {
	rs := []rune(s)
	for i, r := range rs {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r)) || invisibleLetter(r) {
			continue
		}
		out := []rune{unicode.ToUpper(r)}
		for _, m := range rs[i+1:] {
			if !unicode.Is(unicode.M, m) || len(out) > initialMarks {
				break
			}
			out = append(out, m)
		}
		return string(out)
	}
	return ""
}

// invisibleLetter: the default-ignorable code points Unicode files as
// letters, the Hangul fillers.
func invisibleLetter(r rune) bool {
	switch r {
	case 0x115F, 0x1160, 0x3164, 0xFFA0:
		return true
	}
	return false
}

// ---- gmail -----------------------------------------------------------------

// gmail handles GET /gmail/{account}/{thread}: a redirect to the thread's
// newest shown message in Gmail (the `v` key on a list row). Resolved on
// demand so a list render doesn't pay a file lookup per row.
func (s *Server) gmail(w http.ResponseWriter, r *http.Request) {
	acct, ok := s.account(r)
	id := r.PathValue("thread")
	if !ok || !threadIDRE.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	files, err := acct.Files(r.Context(), "thread:"+id)
	if err != nil {
		log.Printf("gmail %s/%s: %v", acct.Name, id, err)
		http.Error(w, "notmuch failed", http.StatusInternalServerError)
		return
	}
	// Newest message first; a message with several files names one Gmail id.
	u := gmailURL(acct.Email, files)
	if u == "" {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, u, http.StatusSeeOther)
}

// ---- body ------------------------------------------------------------------

// holdImages keeps remote images behind a click where an open confirms the
// address: spam and trash.
func holdImages(tags []string) bool {
	return slices.Contains(tags, "spam") || slices.Contains(tags, "trash")
}

// body returns the raw HTML body as JSON, never as a document: the browser
// sanitizes it and renders it only inside the sandboxed frame.
func (s *Server) body(w http.ResponseWriter, r *http.Request) {
	acct, m, ok := s.message(w, r)
	if !ok {
		return
	}
	an := analyze(&m)
	if an.Kind != "html" {
		http.NotFound(w, r)
		return
	}
	prefix := "/part/" + url.PathEscape(acct.Name) + "/" + url.PathEscape(m.ID) + "/"
	cids := map[string]string{}
	for cid, n := range m.CIDs() {
		cids[cid] = prefix + strconv.Itoa(n)
	}
	// The image proxy's fields, only with a store: on the desk and the
	// phone alike (docs/trackers.md 4d, "The phone").
	var imgs *bodyImages
	if s.Images != nil {
		imgs = s.bodyImages(acct, &m, an.Body.Content)
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(struct {
		HTML string            `json:"html"`
		CIDs map[string]string `json:"cids"`
		Hold bool              `json:"hold"`
		*bodyImages
	}{an.Body.Content, cids, holdImages(m.Tags), imgs}); err != nil {
		log.Printf("body %s: %v", m.ID, err)
	}
}

// message loads {account}/{msgid}, answering 404/500 itself on failure.
func (s *Server) message(w http.ResponseWriter, r *http.Request) (notmuch.Account, notmuch.Message, bool) {
	acct, ok := s.account(r)
	id := r.PathValue("msgid")
	if !ok || id == "" || strings.ContainsAny(id, "\r\n\x00") {
		http.NotFound(w, r)
		return acct, notmuch.Message{}, false
	}
	m, err := acct.Message(r.Context(), id)
	if errors.Is(err, notmuch.ErrNotFound) {
		http.NotFound(w, r)
		return acct, m, false
	}
	if err != nil {
		log.Printf("message %s/%s: %v", acct.Name, id, err)
		http.Error(w, "notmuch failed", http.StatusInternalServerError)
		return acct, m, false
	}
	return acct, m, true
}

// ---- part ------------------------------------------------------------------

// inlineTypes may render in the browser when navigated to. Everything else
// downloads. SVG is deliberately absent: it is a scriptable document. Audio
// and video are inline so <video>/<audio> can play them; navigated to, they
// are the browser's own player, which runs nothing from the file.
var inlineTypes = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true,
	"image/avif": true, "image/bmp": true, "application/pdf": true,
	"video/mp4": true, "video/webm": true, "video/quicktime": true, "video/ogg": true,
	"audio/mpeg": true, "audio/ogg": true, "audio/wav": true, "audio/mp4": true, "audio/flac": true,
	"audio/opus": true, "audio/aac": true, "audio/webm": true,
}

// neuter reports media types that are active documents in a browser; they
// are served as text/plain whatever the message claims.
func neuter(mt string) bool {
	return strings.HasPrefix(mt, "text/html") || strings.Contains(mt, "xml") ||
		strings.Contains(mt, "script") || mt == "multipart/x-mixed-replace"
}

// partInline reports whether /part serves a part of effective type mt
// inline: one of inlineTypes, but on the phone never a PDF, which goes as
// an attachment under the part sandbox (docs/phone.md, "Mail on an HTTPS
// origin"): the desk's frameable PDF is its one unsandboxed answer.
func partInline(mt string, phone bool) bool {
	return inlineTypes[mt] && !(phone && mt == "application/pdf")
}

func (s *Server) part(w http.ResponseWriter, r *http.Request) {
	_, _, p, body, ct, ok := s.loadPart(w, r)
	if !ok {
		return
	}
	name := partName(p)
	if lowerType(p) == "message/rfc822" {
		name = emlName(p)
	}
	_, phone := phoneOf(r)
	ctype, inline := partHeaders(ct, name, phone)
	if strings.HasPrefix(ctype, "text/plain") && r.Header.Get("Sec-Fetch-Dest") == "image" && svgPart(ct, name) {
		// An <img> (the viewer's) renders SVG as an image: no scripts, no
		// subresources. Only the browser sets Sec-Fetch-Dest; a navigation
		// or fetch() still gets text/plain.
		ctype = "image/svg+xml"
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	disp := "attachment"
	if inline {
		disp = "inline"
	}
	h.Set("Content-Disposition", disp+"; filename*=UTF-8''"+rfc5987(name))
	// If anything here is ever navigated to and rendered, it runs nothing;
	// a PDF, which the desk's viewer frames, is the exception (PolicyPDF).
	// Not on the phone: there a PDF is a sandboxed attachment like the rest.
	if strings.HasPrefix(ctype, "application/pdf") && !phone {
		usePolicy(w, PolicyPDF)
	} else {
		usePolicy(w, PolicyPart)
	}
	// Ranges for <video>/<audio> seeking; HEAD is handled here too. No
	// modtime or ETag, so If-Modified-Since is ignored and an If-Range
	// request gets the whole body, but ServeContent still answers
	// If-None-Match: * with 304 and an If-Match naming a tag with 412.
	singleRange(r)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
}

// svgPart: the part is SVG, by declared type or by name.
func svgPart(declared, name string) bool {
	mt, _, _ := mime.ParseMediaType(declared)
	return effectiveType(strings.ToLower(mt), name) == "image/svg+xml"
}

// partHeaders turns a message-declared content type into the one served,
// and says whether it goes inline (partInline; phone: the phone's answer).
func partHeaders(declared, name string, phone bool) (ctype string, inline bool) {
	mt, params, err := mime.ParseMediaType(declared)
	if err != nil {
		mt = ""
	}
	mt = effectiveType(strings.ToLower(mt), name)
	if !strings.Contains(mt, "/") {
		return "application/octet-stream", false
	}
	out := map[string]string{}
	if cs := params["charset"]; cs != "" {
		out["charset"] = cs
	}
	if neuter(mt) {
		mt = "text/plain"
	}
	ctype = mime.FormatMediaType(mt, out)
	if ctype == "" {
		ctype = mime.FormatMediaType(mt, nil)
	}
	return ctype, partInline(mt, phone)
}

// rfc5987 percent-encodes everything outside attr-char.
func rfc5987(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$&+-.^_`|~", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
