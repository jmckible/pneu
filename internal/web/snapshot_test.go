package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jmckible/pneu/internal/attention"
	"github.com/jmckible/pneu/internal/notmuch"
	"github.com/jmckible/pneu/internal/testmail"
	"github.com/jmckible/pneu/internal/teststand"
)

// writeScript writes an executable. No child is forked while it is open for
// writing: one that was would hold it so until its own exec, and running
// the script meanwhile is ETXTBSY.
func writeScript(t *testing.T, path, body string) {
	t.Helper()
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// stubNotmuch has every notmuch command s runs from here on run bin.
func stubNotmuch(s *Server, bin string) {
	for i := range s.Accounts {
		s.Accounts[i].Binary = bin
	}
	for name, a := range s.byName {
		a.Binary = bin
		s.byName[name] = a
	}
}

// notmuchLog puts a stand-in notmuch in front of the real one for each of
// servers: it records each run as "<NOTMUCH_CONFIG> <args>" and runs the
// real one. runs is every run so far, in order.
func notmuchLog(t *testing.T, servers ...*Server) (runs func() []string) {
	t.Helper()
	real, err := exec.LookPath("notmuch")
	if err != nil {
		t.Skip("notmuch not on PATH")
	}
	return notmuchScript(t, `printf '%s %s\n' "$NOTMUCH_CONFIG" "$*" >> "$LOG"
exec '`+real+`' "$@"
`, servers...)
}

// notmuchScript is notmuchLog's stand-in with body in place of the run.
func notmuchScript(t *testing.T, body string, servers ...*Server) (runs func() []string) {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "runs")
	script := filepath.Join(dir, "notmuch")
	writeScript(t, script, "#!/bin/sh\nLOG='"+logPath+"'\n"+body)
	for _, s := range servers {
		stubNotmuch(s, script)
	}
	return func() []string {
		b, err := os.ReadFile(logPath)
		if os.IsNotExist(err) {
			return nil
		} else if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	}
}

// shows is how many notmuch show runs are among runs, by config path.
func shows(runs []string) map[string]int {
	out := map[string]int{}
	for _, r := range runs {
		if f := strings.Fields(r); len(f) > 1 && f[1] == "show" {
			out[f[0]]++
		}
	}
	return out
}

// mailState is each account's database revision and unread mail.
func mailState(t *testing.T, env testmail.Env) string {
	t.Helper()
	var b strings.Builder
	for _, a := range env.Accounts {
		b.Write(a.Notmuch(t, "count", "--lastmod"))
		b.Write(a.Notmuch(t, "search", "--output=messages", "--exclude=false", "tag:unread"))
	}
	return b.String()
}

// getSnapshot is the phone's GET of the snapshot, parsed; it fails the
// test unless it is a 200 of JSON whose bytes reparse to themselves.
func getSnapshot(t *testing.T, s *Server) ([]byte, snapshotDoc) {
	t.Helper()
	w := phoneGet(s.PhoneHandler(pairedPhone()), PhoneSnapshotPath)
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Content-Length") != strconv.Itoa(w.Body.Len()) {
		t.Fatalf("snapshot: %d %v %q", w.Code, w.Header(), w.Body)
	}
	var doc snapshotDoc
	dec := json.NewDecoder(bytes.NewReader(w.Body.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if again, err := json.Marshal(doc); err != nil || !bytes.Equal(again, w.Body.Bytes()) {
		t.Fatalf("the snapshot isn't its struct's bytes: %v\n%s\n%s", err, w.Body, again)
	}
	return w.Body.Bytes(), doc
}

func checkinSum(t *testing.T, s *Server) string {
	t.Helper()
	f := pairedPhone()
	f.id.Reset = testMark
	w := doPhone(s.PhoneHandler(f), "GET", PhoneCheckinPath, "", withSession)
	var got struct {
		Session  bool
		Snapshot *string
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || !got.Session || got.Snapshot == nil {
		t.Fatalf("check-in: %d %q", w.Code, w.Body)
	}
	return *got.Snapshot
}

// pageItem is one <li> of a list page, or a fold's link.
type pageItem struct {
	attrs                    map[string]string
	class, authors, subject  string
	allAuthors               string // the tooltip's whole list, or authors
	count                    int
	sec                      string // the section it is under
	foldName, foldWho, foldN string
}

var (
	listItemRE    = regexp.MustCompile(`<li class="([^"]*)"([^>]*)>(.*?)</li>`)
	liAttrRE      = regexp.MustCompile(`([a-z-]+)="([^"]*)"`)
	authorsSpanRE = regexp.MustCompile(`<span class="authors"[^>]*>(.*?)</span>`)
	authorsAllRE  = regexp.MustCompile(`<span class="authors" title="([^"]*)">`)
	countSpanRE   = regexp.MustCompile(`<span class="count">([0-9]+)</span>`)
	foldLinkRE    = regexp.MustCompile(`<a href="([^"]*)" data-fold="([^"]*)">.*?<span class="nm">(.*?)</span><span class="who">(.*?)</span><span class="n"><span class="sr-only">, threads </span>(.*?)</span>`)
)

// pageRows reads a list page's rows and folds as the page draws them.
func pageRows(body string) (rows []pageItem, folds []pageItem) {
	sec := ""
	for _, m := range listItemRE.FindAllStringSubmatch(body, -1) {
		attrs := map[string]string{}
		for _, a := range liAttrRE.FindAllStringSubmatch(m[2], -1) {
			attrs[a[1]] = html.UnescapeString(a[2])
		}
		if m[1] == "sec" {
			sec = attrs["data-sec"]
			continue
		}
		it := pageItem{attrs: attrs, class: m[1], sec: sec}
		if a := authorsSpanRE.FindStringSubmatch(m[3]); a != nil {
			it.authors = html.UnescapeString(a[1])
		}
		it.allAuthors = it.authors
		if a := authorsAllRE.FindStringSubmatch(m[3]); a != nil {
			it.allAuthors = html.UnescapeString(a[1])
		}
		if sm := subjectRE.FindStringSubmatch(m[3]); sm != nil {
			it.subject = html.UnescapeString(sm[1])
		}
		if c := countSpanRE.FindStringSubmatch(m[3]); c != nil {
			it.count, _ = strconv.Atoi(c[1])
		}
		rows = append(rows, it)
	}
	for _, m := range foldLinkRE.FindAllStringSubmatch(body, -1) {
		folds = append(folds, pageItem{attrs: map[string]string{"href": m[1], "view": m[2]}, foldName: m[3], foldWho: html.UnescapeString(m[4]), foldN: m[5]})
	}
	return rows, folds
}

func queryIDs(t *testing.T, v string) []string {
	t.Helper()
	out := []string{}
	for _, id := range strings.Fields(v) {
		raw, err := url.QueryUnescape(id)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, raw)
	}
	return out
}

// comparePage holds the snapshot to Inbox's page from the same server,
// row by row: the order, the ids, the authors, subject, total, flags,
// attention, section and folds. Both come from the real handlers.
func comparePage(t *testing.T, s *Server, page string, doc snapshotDoc) {
	t.Helper()
	items, folds := pageRows(page)
	if len(items) != len(doc.Rows) || len(items) == 0 {
		t.Fatalf("%d rows on the page, %d in the snapshot", len(items), len(doc.Rows))
	}
	for i, p := range items {
		r := doc.Rows[i]
		ids := queryIDs(t, p.attrs["data-msgids"])
		all := queryIDs(t, p.attrs["data-thread-ids"])
		count := 0
		if r.Total > 1 {
			count = r.Total
		}
		wantClass := "row"
		for _, f := range []struct {
			on   bool
			name string
		}{{r.Unread, " unread"}, {r.Flagged, " flagged"}, {r.Attach, " attach"}} {
			if f.on {
				wantClass += f.name
			}
		}
		msg := ""
		if r.Attn != "" {
			msg = url.PathEscape(r.Msg)
		}
		for _, c := range []struct {
			what      string
			page, snp any
		}{
			{"account", p.attrs["data-account"], r.Account},
			{"thread", p.attrs["data-thread"], r.Thread},
			{"url", p.attrs["data-url"], r.URL},
			{"ids", fmt.Sprint(ids), fmt.Sprint(r.IDs)},
			{"rest", fmt.Sprint(all[len(ids):]), fmt.Sprint(r.Rest)},
			{"authors", p.authors, r.Authors},
			{"subject", p.subject, r.Subject},
			{"count", p.count, count},
			{"class", p.class, wantClass},
			{"attn", p.attrs["data-attn"], r.Attn},
			{"by", p.attrs["data-attn-by"], r.By},
			{"msg", p.attrs["data-attn-msg"], msg},
			{"section", p.sec, r.Sec},
		} {
			if fmt.Sprint(c.page) != fmt.Sprint(c.snp) {
				t.Errorf("row %d %s: the page %q, the snapshot %q", i, c.what, c.page, c.snp)
			}
		}
		if r.Heavy || r.Attn != "" && !slices.Contains(r.IDs, r.Msg) {
			t.Errorf("row %d: heavy %v, msg %q", i, r.Heavy, r.Msg)
		}
	}
	// The page draws no fold (docs/inbox.md, 6): the snapshot's is held
	// whole to what the desk's Later and Noise pages show, in that order:
	// each list with anything, its name, the first author of its newest
	// three rows, every row it holds and whether it says some mail isn't
	// sorted; and Later's count to the status's.
	if len(folds) != 0 || strings.Contains(page, `class="fold"`) {
		t.Errorf("the page draws a fold: %v", folds)
	}
	var want []snapFold
	for _, l := range []struct{ view, name string }{{"later", "Later"}, {"noise", "Noise"}} {
		if !doc.Sections {
			break
		}
		var items []pageItem
		more, unread := false, false
		listPages(t, s, "/"+l.view, func(_, body string) {
			rs, _ := pageRows(body)
			items = append(items, rs...)
			more = more || strings.Contains(body, `class="note unsorted"`)
		})
		if len(items) == 0 {
			continue
		}
		for _, it := range items {
			unread = unread || slices.Contains(strings.Fields(it.class), "unread")
		}
		var names []string
		for _, it := range items[:min(3, len(items))] {
			if n, _, _ := strings.Cut(it.allAuthors, ", "); n != "" && !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
		want = append(want, snapFold{View: l.view, Name: l.name, Href: "/" + l.view, Authors: strings.Join(names, ", "), Count: commas(len(items)), More: more, Unread: unread})
	}
	if !slices.Equal(doc.Fold, want) {
		t.Errorf("the snapshot's fold %+v, the lists %+v", doc.Fold, want)
	}
	s.writeStatus(filepath.Join(t.TempDir(), "status.json"), true)
	st := s.pubStatus.last
	switch {
	case !doc.Sections && st.LaterThreads != nil:
		t.Errorf("no sections, but the status counts later: %v", *st.LaterThreads)
	case doc.Sections && len(want) > 0 && want[0].View == "later":
		if st.LaterThreads == nil || commas(*st.LaterThreads) != want[0].Count || st.LaterMore != want[0].More || st.LaterUnread != want[0].Unread {
			t.Errorf("Later holds %s, unread %v, the status %v, %v", want[0].Count, want[0].Unread, st.LaterThreads, st.LaterUnread)
		}
	case doc.Sections && (st.LaterThreads == nil || *st.LaterThreads != 0):
		t.Errorf("Later holds nothing, the status %v", st.LaterThreads)
	}
	if doc.Sections != strings.Contains(page, " data-sections>") {
		t.Errorf("sections %v", doc.Sections)
	}
}

// The page and the snapshot are made from one result: the snapshot's
// rows are the page's, in its order, with its ids, words, flags,
// attention and sections, sorted or not, and with an account failing.
func TestSnapshotIsThePage(t *testing.T) {
	t.Parallel()
	env := testmail.Setup(t)
	for name, prep := range map[string]func(*Server){
		"sorted":      func(s *Server) { w, _ := whyFixture(t); s.Attention = w.Attention },
		"unsorted":    func(*Server) {},
		"attn off":    func(s *Server) { s.Attention = &levelAttention{on: map[string]bool{}} },
		"levels only": func(s *Server) { _, f := attnFixture(t); s.Attention = f },
	} {
		s := serverFor(t, env.Accounts)
		prep(s)
		_, doc := getSnapshot(t, s)
		comparePage(t, s, getOK(t, s, "/"), doc)
		if doc.Sections != (name == "sorted" || name == "levels only") {
			t.Errorf("%s: sections %v", name, doc.Sections)
		}
		if !slices.Equal(doc.Accounts, []string{"personal", "work"}) || len(doc.Failed) != 0 || doc.More || doc.Unsorted != 0 {
			t.Errorf("%s: %v %v %v %v", name, doc.Accounts, doc.Failed, doc.More, doc.Unsorted)
		}
	}
	// The why-line is on every row a verdict placed, Now's included, and
	// a row nothing judged has none. What a swipe does to a row (usual)
	// is usualOf's word: Trash for machine mail though it is at Now,
	// Archive for mail nothing judged, none on an account that isn't
	// sorted; and it is the word the phone's own Inbox page gives the row.
	s := serverFor(t, env.Accounts)
	_, f := attnFixture(t)
	s.Attention = verdictAttention{f, map[string]attention.Verdict{
		"20260923151204.m4g1c@mail.quillmate.example": {Attention: attention.Now, Kind: attention.KindTransactional, By: attention.ByUser},
	}}
	_, doc := getSnapshot(t, s)
	phonePage := phoneGet(s.PhoneHandler(pairedPhone()), "/").Body.String()
	seen := map[string]int{}
	for _, r := range doc.Rows {
		switch {
		case strings.HasPrefix(r.Subject, "Your Quillmate"):
			if r.Why == nil || *r.Why != (snapWhy{Kind: "transactional", By: "you"}) || r.By != "user" || r.Sec != "now" || r.Usual != usualTrash {
				t.Errorf("quillmate: %+v %+v", r, r.Why)
			}
		case r.Account == "work":
			if r.Why != nil || r.Attn != "" || r.By != "" || r.Msg != "" || r.Sec != "today" || r.Usual != "" {
				t.Errorf("an unsorted account's row: %+v", r)
			}
		case r.Attn == "today":
			if r.Why != nil || r.By != "none" || r.Msg == "" || r.Usual != usualArchive {
				t.Errorf("an unjudged row: %+v", r)
			}
		}
		seen[r.Usual]++
		tag := regexp.MustCompile(`<li class="row[^>]* data-account="` + r.Account + `" data-thread="` + r.Thread + `"[^>]*>`).FindString(phonePage)
		if want := ` data-usual="` + r.Usual + `"`; tag == "" || strings.Contains(tag, " data-usual=") != (r.Usual != "") || r.Usual != "" && !strings.Contains(tag, want) {
			t.Errorf("%s: the snapshot's usual %q, the phone's row %s", r.Subject, r.Usual, tag)
		}
	}
	if seen[usualTrash] != 1 || seen[usualArchive] == 0 || seen[""] == 0 {
		t.Errorf("the rows' usuals %v: want each of the three", seen)
	}
	if strings.Contains(getOK(t, s, "/"), "data-usual") {
		t.Error("the desk's Inbox carries a usual")
	}
}

// hostPhone is a fakePhone answering on another host.
type hostPhone struct {
	*fakePhone
	host string
}

func (h hostPhone) Host() string { return h.host }

// The bytes are the mail's, the verdicts' and the config's alone: asked
// twice, from a second server on the same mail, by another phone with its
// own session on another origin, after a view bump, and from servers whose
// clocks stand on either side of a new year (a day and a year apart in
// their zones) with time.Local and notmuch's TZ elsewhere, they are the
// same. The page made beside them differs, so the clock and the zones
// reached what they could.
func TestSnapshotDeterministic(t *testing.T) {
	// Serial: sets time.Local and TZ.
	env := testmail.Setup(t)
	w, _ := whyFixture(t)
	s1 := serverWith(t, env, w.Attention)
	first, _ := getSnapshot(t, s1)
	again, _ := getSnapshot(t, s1)
	other, _ := getSnapshot(t, serverWith(t, env, w.Attention))
	const ipadToken = "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0"
	ipad := hostPhone{pairedPhone(), "ipad.tailnet-example.ts.net:7400"}
	ipad.id.Name, ipad.id.Node, ipad.id.Session = "ipad", "nIPAD", hashHex(ipadToken)
	iw := doPhone(s1.PhoneHandler(ipad), "GET", PhoneSnapshotPath, "", withPhoneCookie(ipadToken), func(r *http.Request) { r.Host = ipad.host })
	if iw.Code != 200 {
		t.Fatalf("another phone: %d", iw.Code)
	}
	s1.ViewChanged()

	saved := time.Local
	t.Cleanup(func() { time.Local = saved })
	east, west := time.FixedZone("east", 14*3600), time.FixedZone("west", -11*3600)
	time.Local = east
	t.Setenv("TZ", "Pacific/Kiritimati")
	s1.now = func() time.Time { return time.Date(2026, 12, 31, 23, 59, 59, 0, east) }
	late, _ := getSnapshot(t, s1)
	latePage := getOK(t, s1, "/")
	time.Local = west
	t.Setenv("TZ", "Pacific/Pago_Pago")
	s3 := serverWith(t, env, w.Attention)
	s3.now = func() time.Time { return time.Date(2027, 1, 1, 0, 0, 1, 0, west) }
	newYear, _ := getSnapshot(t, s3)
	newYearPage := getOK(t, s3, "/")
	for name, b := range map[string][]byte{"again": again, "another server": other, "another phone": iw.Body.Bytes(), "a year's last second, east": late,
		"a cold server in the new year, west": newYear} {
		if !bytes.Equal(b, first) {
			t.Errorf("%s:\n%s\n%s", name, first, b)
		}
	}
	if latePage == newYearPage {
		t.Error("the clock and the zones changed nothing of the page")
	}
	if !utf8.Valid(first) || bytes.Count(first, []byte("null")) != bytes.Count(first, []byte(`"why":null,`)) {
		t.Errorf("bytes: %s", first)
	}
	if sum := checkinSum(t, s1); sum != hashHex(string(first)) {
		t.Errorf("check-in %s, snapshot %s", sum, hashHex(string(first)))
	}
}

// The check-in's hash is the snapshot's, made by the same function; a
// tag change moves both, and they still agree.
func TestSnapshotCheckinAgree(t *testing.T) {
	t.Parallel()
	env := testmail.Setup(t)
	s := serverFor(t, env.Accounts)
	w, _ := whyFixture(t)
	s.Attention = w.Attention
	b, doc := getSnapshot(t, s)
	sum := checkinSum(t, s)
	if sum != hashHex(string(b)) || len(sum) != 64 {
		t.Fatalf("check-in %q, snapshot %s", sum, hashHex(string(b)))
	}
	var unread snapRow
	for _, r := range doc.Rows {
		if r.Unread {
			unread = r
			break
		}
	}
	acct := env.Account(t, unread.Account)
	for _, id := range unread.IDs {
		acct.Notmuch(t, "tag", "-unread", "--", testmail.QuoteID(id))
	}
	b2, _ := getSnapshot(t, s)
	sum2 := checkinSum(t, s)
	if bytes.Equal(b, b2) || sum2 == sum || sum2 != hashHex(string(b2)) {
		t.Fatalf("after a tag change: %v, check-in %s, snapshot %s", bytes.Equal(b, b2), sum2, hashHex(string(b2)))
	}
}

// One failing account is named, its rows gone, the others' kept, and the
// hash is of those bytes. What is logged names the account and nothing
// of the query, the database's path or notmuch's own words.
func TestSnapshotPartial(t *testing.T) {
	// Serial: reads back the process's log.
	env := testmail.Setup(t)
	accts := slices.Clone(env.Accounts)
	accts[1].NotmuchConfig = filepath.Join(t.TempDir(), "secret-path", "notmuch-config")
	s := serverFor(t, accts)
	w, _ := whyFixture(t)
	s.Attention = w.Attention
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	b, doc := getSnapshot(t, s)
	sum := checkinSum(t, s)
	log.SetOutput(os.Stderr)
	if !slices.Equal(doc.Failed, []string{"work"}) || !slices.Equal(doc.Accounts, []string{"personal", "work"}) || len(doc.Rows) == 0 {
		t.Fatalf("failed %v, accounts %v, %d rows", doc.Failed, doc.Accounts, len(doc.Rows))
	}
	for _, r := range doc.Rows {
		if r.Account != "personal" {
			t.Errorf("a failed account's row: %+v", r)
		}
	}
	if sum != hashHex(string(b)) {
		t.Errorf("check-in %s, snapshot %s", sum, hashHex(string(b)))
	}
	if !strings.Contains(logged.String(), "snapshot work: the inbox didn't read") {
		t.Errorf("log: %s", logged.String())
	}
	for _, never := range []string{"tag:inbox", "secret-path", "config", "notmuch", "Error", "search"} {
		if strings.Contains(logged.String(), never) {
			t.Errorf("the log holds %q: %s", never, logged.String())
		}
	}
	// The page shows the same rows.
	comparePage(t, s, func() string {
		w := do(s, "GET", "/", withCookie)
		return w.Body.String()
	}(), doc)
}

// logMarker is what a failing stand-in notmuch writes on its stderr.
const logMarker = "pneu-stderr-marker-61d4"

// snapshotLogRE is every line the snapshot's and the check-in's paths
// may log: an account's name, a count and fixed words.
var snapshotLogRE = regexp.MustCompile(`^(snapshot (personal|work): (the inbox didn't read|user\.name didn't read|[0-9]+ snippets didn't read)` +
	`|attention (personal|work): the mail or its verdicts kept changing during a scan` +
	`|snapshot: (not built in time|over its size bound|didn't encode)` +
	`|check-in: (the snapshot wasn't built in time|snapshot: over its size bound|snapshot: didn't encode))$`)

// failNotmuch puts a stand-in notmuch in front of s's real one that
// records each run as "<account> <args>" and fails the nth run recorded
// as key, logMarker on its stderr; it runs the real one otherwise.
func failNotmuch(t *testing.T, s *Server, real, key string, nth int) (runs func() []string) {
	t.Helper()
	fail := filepath.Join(t.TempDir(), "fail")
	if err := os.WriteFile(fail, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	return notmuchScript(t, `key="$(basename "$(dirname "$NOTMUCH_CONFIG")") $*"
printf '%s\n' "$key" >> "$LOG"
if [ "$key" = "$(cat '`+fail+`')" ] && [ "$(grep -cxF -e "$key" "$LOG")" = `+strconv.Itoa(nth)+` ]; then
	echo "Error: `+logMarker+` $key" >&2
	exit 1
fi
exec '`+real+`' "$@"
`, s)
}

// loggedBy is what fn logs, line by line, without the date.
func loggedBy(fn func()) []string {
	var b bytes.Buffer
	flags := log.Flags()
	log.SetOutput(&b)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(os.Stderr)
		log.SetFlags(flags)
	}()
	fn()
	if b.Len() == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
}

// checkSnapshotLogs runs ask on a fixture server with an account sorted
// and one not: healthy, it logs nothing at all; then, on a fresh server
// each, with each notmuch run the healthy one made failing in turn, every
// occurrence of each, nothing notmuch wrote reaches the log, and every
// line logged is an account's name, a count and fixed words.
func checkSnapshotLogs(t *testing.T, ask func(*testing.T, *Server)) {
	real, err := exec.LookPath("notmuch")
	if err != nil {
		t.Skip("notmuch not on PATH")
	}
	s, _ := whyFixture(t)
	runs := failNotmuch(t, s, real, "", 0)
	if got := loggedBy(func() { ask(t, s) }); len(got) != 0 {
		t.Fatalf("a healthy build logged %q", got)
	}
	calls := runs()
	for _, sub := range []string{"config", "count", "search", "show"} {
		if !slices.ContainsFunc(calls, func(c string) bool { return strings.Fields(c)[1] == sub }) {
			t.Fatalf("no notmuch %s among %q", sub, calls)
		}
	}
	seen := map[string]int{}
	var all []string
	for i, key := range calls {
		seen[key]++
		nth := seen[key]
		f := strings.Fields(key)
		t.Run(fmt.Sprintf("%d %s %s #%d", i, f[0], f[1], nth), func(t *testing.T) {
			s, _ := whyFixture(t)
			runs := failNotmuch(t, s, real, key, nth)
			got := loggedBy(func() { ask(t, s) })
			all = append(all, got...)
			if n := len(slices.DeleteFunc(runs(), func(r string) bool { return r != key })); n < nth {
				t.Fatalf("%q ran %d times", key, n)
			}
			for _, l := range got {
				if strings.Contains(l, logMarker) || !snapshotLogRE.MatchString(l) {
					t.Errorf("logged %q", l)
				}
			}
		})
	}
	for _, want := range []string{"the inbox didn't read", "user.name didn't read", "snippets didn't read"} {
		for _, a := range []string{"personal", "work"} {
			if !slices.ContainsFunc(all, func(l string) bool { return strings.HasPrefix(l, "snapshot "+a+": ") && strings.HasSuffix(l, want) }) {
				t.Errorf("no failure logged that %s's %s: %q", a, want, all)
			}
		}
	}
}

// The snapshot route's log, healthy and with each notmuch run failing.
func TestSnapshotLogs(t *testing.T) {
	// Serial: reads back the process's log.
	checkSnapshotLogs(t, func(t *testing.T, s *Server) {
		if w := phoneGet(s.PhoneHandler(pairedPhone()), PhoneSnapshotPath); w.Code != 200 {
			t.Fatalf("snapshot: %d %q", w.Code, w.Body)
		}
	})
}

// The route is the phone's alone, to the session alone: on loopback, a
// peer and a client it doesn't exist; on the phone without a session it
// is refused, as is a navigation the user started and HEAD; only at its
// path as spelled with no query. Every answer goes through the checker.
func TestSnapshotRoute(t *testing.T) {
	t.Parallel()
	var rt *Route
	for i := range Routes {
		if Routes[i].Pattern == PhoneSnapshotPath {
			rt = &Routes[i]
		}
	}
	if rt == nil || rt.Method != "GET" || !rt.PhoneOnly || rt.Pairing || rt.Phone || rt.HomeScreen || rt.Worker || rt.Versioned ||
		rt.Cache != CacheNoStore || len(rt.Types) != 1 || !slices.Equal(rt.Types[PolicyData], []string{"application/json", "text/plain"}) ||
		strings.HasPrefix(PhoneSnapshotPath, PhoneShellPath) {
		t.Fatalf("the snapshot's entry: %+v", rt)
	}
	s := newServer(t)
	if w := do(s, "GET", PhoneSnapshotPath, withCookie); w.Code != 404 {
		t.Errorf("loopback: %d", w.Code)
	}
	if w := doPeer(s.PeerHandler(newGuard()), "GET", PhoneSnapshotPath, "", nil); w.Code != 404 {
		t.Errorf("peer: %d", w.Code)
	}
	if RouteOf(httptest.NewRequest("GET", PhoneSnapshotPath, nil)) != nil {
		t.Error("a client routes it")
	}
	h := s.PhoneHandler(pairedPhone())
	for name, c := range map[string]struct {
		h    http.Handler
		mods []func(*http.Request)
		want int
	}{
		"no cookie":               {h, nil, http.StatusForbidden},
		"another token":           {h, []func(*http.Request){withPhoneCookie(strings.Repeat("0", 64))}, http.StatusForbidden},
		"still pairing":           {s.PhoneHandler(pairingPhone()), []func(*http.Request){withSession}, http.StatusForbidden},
		"a none navigation":       {h, []func(*http.Request){withSession, navigate}, http.StatusForbidden},
		"same-site":               {h, []func(*http.Request){withSession, header("Sec-Fetch-Site", "same-site")}, http.StatusForbidden},
		"a navigation, no cookie": {h, []func(*http.Request){header("Sec-Fetch-Mode", "navigate"), header("Sec-Fetch-Dest", "document")}, 200},
	} {
		w := doPhone(c.h, "GET", PhoneSnapshotPath, "", c.mods...)
		if w.Code != c.want || strings.Contains(w.Body.String(), `"rows"`) {
			t.Errorf("%s: %d %q", name, w.Code, w.Body)
		}
	}
	if w := doPhone(h, "HEAD", PhoneSnapshotPath, "", withSession); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("HEAD: %d", w.Code)
	}
	if w := doPhone(h, "POST", PhoneSnapshotPath, "", withSession); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", w.Code)
	}
	for _, target := range []string{PhoneSnapshotPath + "?", PhoneSnapshotPath + "?x=1", "/phone/%73napshot", PhoneSnapshotPath + "/", "/phone/snapshot.json"} {
		if w := doPhone(h, "GET", target, "", withSession); w.Code != 404 || strings.Contains(w.Body.String(), `"rows"`) {
			t.Errorf("%s: %d", target, w.Code)
		}
	}
	if w := doPhone(h, "GET", PhoneSnapshotPath, "", withSession); w.Code != 200 {
		t.Errorf("the session: %d", w.Code)
	}
}

// A snapshot past its bound is never cut: the route answers a 500 in
// words, and the check-in an empty hash beside its mark.
func TestSnapshotTooLarge(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	b, _ := getSnapshot(t, s)
	s.snapshotMax = len(b) - 1
	w := phoneGet(s.PhoneHandler(pairedPhone()), PhoneSnapshotPath)
	if w.Code != 500 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || strings.Contains(w.Body.String(), "{") {
		t.Errorf("%d %v %q", w.Code, w.Header(), w.Body)
	}
	if sum := checkinSum(t, s); sum != "" {
		t.Errorf("check-in %q", sum)
	}
	s.snapshotMax = len(b)
	if sum := checkinSum(t, s); sum != hashHex(string(b)) {
		t.Errorf("at the bound: %q", sum)
	}
}

// threadOf is a ThreadSummary with matched and other ids as notmuch's
// search prints them.
func threadOf(subject, authors string, matched, other []string) listItem {
	q := func(ids []string) *string {
		if len(ids) == 0 {
			return nil
		}
		var terms []string
		for _, id := range ids {
			terms = append(terms, `id:"`+strings.ReplaceAll(id, `"`, `""`)+`"`)
		}
		s := strings.Join(terms, " ")
		return &s
	}
	t := notmuch.ThreadSummary{Account: "personal", Thread: "00000000000000a1", Subject: subject, Authors: authors, Total: len(matched) + len(other),
		Tags: []string{"inbox", "unread"}, Timestamp: 1790000000, Query: [2]*string{q(matched), q(other)}}
	return listItem{row: row{Account: t.Account, Thread: t.Thread, URL: "/t/personal/00000000000000a1", Authors: authors, Subject: subject}, t: t}
}

// Every bound: text cut on a rune boundary, counted in code points; a
// row past the ids' count or bytes is heavy, carries no ids and keeps
// its msg and snippet; a msg past its bound is none, and heavy.
func TestSnapshotBounds(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", 299) + "🎉🎉"
	it := threadOf(long, long, []string{"a@x"}, nil)
	r := snapRowOf(it, strings.Repeat("ж", 300))
	for name, c := range map[string]struct {
		got string
		n   int
	}{"subject": {r.Subject, snapTextMax}, "authors": {r.Authors, snapTextMax}, "snip": {r.Snip, snippetMax}} {
		if !utf8.ValidString(c.got) || utf8.RuneCountInString(c.got) != c.n {
			t.Errorf("%s: %d runes, valid %v", name, utf8.RuneCountInString(c.got), utf8.ValidString(c.got))
		}
	}
	if r.Subject != strings.Repeat("é", 299)+"🎉" || r.Heavy || !slices.Equal(r.IDs, []string{"a@x"}) || r.Rest == nil {
		t.Errorf("row %+v", r)
	}
	if bad := snapText("a\xffb", 10); bad != "a\uFFFDb" {
		t.Errorf("invalid UTF-8: %q", bad)
	}

	ids := func(n, size int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("%0*d@x", size-2, i)
		}
		return out
	}
	for name, c := range map[string]struct {
		matched, other []string
		heavy          bool
	}{
		"500 ids":                {ids(250, 10), ids(250, 10)[:250], false},
		"501 ids":                {ids(250, 10), ids(251, 10), true},
		"16 KiB":                 {ids(16, 512), ids(16, 512), false},
		"past 16 KiB by a byte":  {ids(16, 512), append(ids(16, 512)[:15], strings.Repeat("y", 513)), true},
		"matched alone past 500": {ids(501, 10), nil, true},
		// Bytes, not code points: 32 ids of 253 two-byte letters each.
		"multibyte at 16 KiB":             {mbIDs(16, 512), mbIDs(16, 512), false},
		"multibyte past 16 KiB by a byte": {mbIDs(16, 512), append(mbIDs(16, 512)[:15], mbIDs(1, 513)...), true},
	} {
		// The thread's other messages have ids of their own, as long.
		other := slices.Clone(c.other)
		for i, id := range other {
			if base, ok := strings.CutSuffix(id, "@x"); ok {
				other[i] = base + "@y"
			}
		}
		it := threadOf("s", "a", c.matched, other)
		it.Attn, it.AttnBy, it.msg, it.usual = attention.Now, byUser, c.matched[0], usualArchive
		r := snapRowOf(it, "the snippet")
		if r.Heavy != c.heavy {
			t.Errorf("%s: heavy %v", name, r.Heavy)
		}
		if r.Heavy && (r.IDs == nil || r.Rest == nil || len(r.IDs) != 0 || len(r.Rest) != 0 || r.Msg != c.matched[0] || r.Snip != "the snippet") {
			t.Errorf("%s: %d ids, %d rest, msg %q, snip %q", name, len(r.IDs), len(r.Rest), r.Msg, r.Snip)
		}
		if !r.Heavy && (len(r.IDs) != len(c.matched) || len(r.Rest) != len(c.other)) {
			t.Errorf("%s: %d ids, %d rest", name, len(r.IDs), len(r.Rest))
		}
	}
	// A msg is an id: past 1 KiB it can't be cut and still name its
	// message, so it is none and the row can't be acted on.
	for size, want := range map[int]bool{snapMsgMax: false, snapMsgMax + 1: true} {
		id := strings.Repeat("m", size-2) + "@x"
		it := threadOf("s", "a", []string{id}, nil)
		it.Attn, it.AttnBy, it.msg, it.usual = attention.Later, byModel, id, usualArchive
		r := snapRowOf(it, "")
		if r.Heavy != want || (r.Msg == "") != want {
			t.Errorf("msg of %d bytes: heavy %v, msg %d bytes", size, r.Heavy, len(r.Msg))
		}
	}
	// No attention: no by, no msg, no why.
	r = snapRowOf(threadOf("s", "a", []string{"a@x"}, nil), "")
	if r.Attn != "" || r.By != "" || r.Msg != "" || r.Why != nil || r.Sec != "" || r.Usual != "" {
		t.Errorf("unsorted row %+v", r)
	}
	// A sorted row carries the list's word, and one nothing sorted none,
	// whatever the item held.
	it = threadOf("s", "a", []string{"a@x"}, nil)
	it.usual = usualTrash
	if got := snapRowOf(it, "").Usual; got != "" {
		t.Errorf("an unsorted row's usual %q", got)
	}
	it.Attn, it.AttnBy, it.msg = attention.Today, byModel, "a@x"
	if got := snapRowOf(it, "").Usual; got != usualTrash {
		t.Errorf("a sorted row's usual %q", got)
	}
	b, _ := json.Marshal(r)
	if !bytes.Contains(b, []byte(`"ids":["a@x"],"rest":[],"heavy":false,`)) || !bytes.Contains(b, []byte(`"why":null,"sec":"","snip":"","usual":""}`)) {
		t.Errorf("row bytes %s", b)
	}
}

// mbIDs is n ids of size UTF-8 bytes each, two bytes a letter.
func mbIDs(n, size int) []string {
	out := make([]string, n)
	for i := range out {
		base := fmt.Sprintf("%04d", i)
		rest := size - len(base) - 2
		out[i] = base + strings.Repeat("é", rest/2) + strings.Repeat("a", rest%2) + "@x"
	}
	return out
}

// deliverMail files msgs into acct's maildir and indexes them; those whose
// ids are in inbox go in the inbox, unread.
func deliverMail(t *testing.T, acct testmail.Account, inbox []string, msgs map[string]string) {
	t.Helper()
	for name, m := range msgs {
		if err := os.WriteFile(filepath.Join(acct.Root, "gmail", "mail", "cur", name+":2,"), []byte(m), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	acct.Notmuch(t, "new", "--quiet")
	terms := make([]string, len(inbox))
	for i, id := range inbox {
		terms[i] = testmail.QuoteID(id)
	}
	acct.Notmuch(t, "tag", "+inbox", "+unread", "--", strings.Join(terms, " or "))
}

func mailMsg(id, date, subject, inReplyTo, headers, body string) string {
	m := "From: Sam Ortiz <sam@ortiz.example>\nTo: robin@hale.example\nSubject: " + subject + "\nDate: " + date + "\nMessage-ID: <" + id + ">\n"
	if inReplyTo != "" {
		m += "In-Reply-To: <" + inReplyTo + ">\nReferences: <" + inReplyTo + ">\n"
	}
	return m + headers + "\n" + body
}

// The snippet is the thread page's (snippet) of the newest matched
// message, never a newer reply outside the inbox, whatever decided the
// thread; none for mail without a plain part or with an empty one; read
// in one notmuch run an account, kept, and read again after a sync; and
// reading it marks nothing read and writes nothing.
func TestSnapshotSnippets(t *testing.T) {
	t.Parallel()
	env := testmail.Setup(t)
	personal := env.Account(t, "personal")
	const html = "MIME-Version: 1.0\nContent-Type: text/html; charset=utf-8\n"
	deliverMail(t, personal, []string{"s1@x", "s2@x", "h1@x", "e1@x"}, map[string]string{
		// s1 and s2 are inbox mail; r3, newer, is a reply that isn't.
		"s1": mailMsg("s1@x", "Tue, 01 Dec 2026 09:00:00 +0000", "Snippets", "", "", "Hi Robin,\n\nThe first one decides.\n\nThanks,\nSam\n"),
		"s2": mailMsg("s2@x", "Tue, 01 Dec 2026 10:00:00 +0000", "Re: Snippets", "s1@x", "", "The newest inbox message says this.\n\n> quoted\n"),
		"r3": mailMsg("r3@x", "Tue, 01 Dec 2026 11:00:00 +0000", "Re: Snippets", "s2@x", "", "A reply out of the inbox.\n"),
		"h1": mailMsg("h1@x", "Tue, 01 Dec 2026 08:00:00 +0000", "Only HTML", "", html, "<p>No plain part here.</p>\n"),
		"e1": mailMsg("e1@x", "Tue, 01 Dec 2026 07:00:00 +0000", "Empty", "", "", "\n"),
	})
	s := serverFor(t, env.Accounts)
	_, f := attnFixture(t)
	f.set("personal", "s1@x", attention.Now)
	s.Attention = verdictAttention{f, map[string]attention.Verdict{"s1@x": {Attention: attention.Now, By: attention.ByUser}}}
	before := mailState(t, env)
	runs := notmuchLog(t, s)
	_, doc := getSnapshot(t, s)
	first := runs()
	bySubject := map[string]snapRow{}
	var sn snapRow
	for _, r := range doc.Rows {
		bySubject[r.Subject] = r
		if slices.Contains(r.IDs, "s2@x") {
			sn = r
		}
	}
	m, err := s.byName["personal"].Message(context.Background(), "s2@x")
	if err != nil {
		t.Fatal(err)
	}
	if want := snippet(&m); sn.Snip != want || want != "The newest inbox message says this." {
		t.Errorf("the snippet %q, the thread page's %q", sn.Snip, want)
	}
	if sn.Msg != "s1@x" || sn.Attn != "now" || !slices.Equal(sn.IDs, []string{"s1@x", "s2@x"}) || !slices.Equal(sn.Rest, []string{"r3@x"}) {
		t.Errorf("the deciding message: %+v", sn)
	}
	if r, ok := bySubject["Only HTML"]; !ok || r.Snip != "" {
		t.Errorf("HTML only: %+v", r)
	}
	if r, ok := bySubject["Empty"]; !ok || r.Snip != "" {
		t.Errorf("empty: %+v", r)
	}
	// Every fixture row with a plain part has the thread page's snippet.
	for _, r := range doc.Rows {
		a := s.byName[r.Account]
		m, err := a.Message(context.Background(), r.IDs[len(r.IDs)-1])
		if err != nil {
			t.Fatal(err)
		}
		if r.Snip != snippet(&m) {
			t.Errorf("%s: %q, want %q", r.Subject, r.Snip, snippet(&m))
		}
	}
	if n := shows(first); len(n) != 2 || n[env.Accounts[0].NotmuchConfig] != 1 || n[env.Accounts[1].NotmuchConfig] != 1 {
		t.Errorf("shows %v", n)
	}
	// Kept: a second snapshot reads no message.
	n0 := len(runs())
	again, _ := getSnapshot(t, s)
	if n := shows(runs()[n0:]); len(n) != 0 {
		t.Errorf("a second snapshot ran show %v", n)
	}
	// A sync of personal drops personal's alone.
	s.Synced("personal")
	n0 = len(runs())
	after, _ := getSnapshot(t, s)
	if n := shows(runs()[n0:]); len(n) != 1 || n[env.Accounts[0].NotmuchConfig] != 1 {
		t.Errorf("after a sync, shows %v", n)
	}
	if b, _ := getSnapshot(t, serverWith(t, env, s.Attention)); !bytes.Equal(again, after) || !bytes.Equal(b, after) {
		t.Error("kept snippets gave other bytes")
	}
	for _, r := range runs() {
		if sub := strings.Fields(r)[1]; !slices.Contains([]string{"search", "show", "count", "config"}, sub) {
			t.Errorf("ran notmuch %s", sub)
		}
	}
	if got := mailState(t, env); got != before {
		t.Errorf("the mail changed:\n%s\n%s", before, got)
	}
}

func serverWith(t *testing.T, env testmail.Env, a Attention) *Server {
	s := serverFor(t, env.Accounts)
	s.Attention = a
	return s
}

// A heavy row keeps its snippet, its newest matched message's, and its
// msg.
func TestSnapshotHeavySnippet(t *testing.T) {
	t.Parallel()
	env := testmail.Setup(t)
	personal := env.Account(t, "personal")
	msgs := map[string]string{}
	var inbox []string
	for i := range snapIDsMax + 1 {
		id := fmt.Sprintf("big%03d@x", i)
		parent := ""
		if i > 0 {
			parent = "big000@x"
		}
		date := time.Date(2026, 12, 2, 0, i/60, i%60, 0, time.UTC).Format(time.RFC1123Z)
		msgs[fmt.Sprintf("big%03d", i)] = mailMsg(id, date, "Big thread", parent, "", fmt.Sprintf("Message number %d.\n", i))
		inbox = append(inbox, id)
	}
	deliverMail(t, personal, inbox, msgs)
	s := serverFor(t, env.Accounts)
	_, f := attnFixture(t)
	f.set("personal", "big007@x", attention.Now)
	s.Attention = verdictAttention{f, map[string]attention.Verdict{"big007@x": {Attention: attention.Now, By: attention.ByModel}}}
	_, doc := getSnapshot(t, s)
	r := doc.Rows[0]
	if r.Subject != "Big thread" || !r.Heavy || len(r.IDs) != 0 || len(r.Rest) != 0 || r.Msg != "big007@x" || r.By != "model" ||
		r.Snip != fmt.Sprintf("Message number %d.", snapIDsMax) || r.Total != snapIDsMax+1 {
		t.Errorf("heavy row %+v", r)
	}
}

// The cache keeps snippetKeep, dropping the oldest; a drop forgets one
// account's, and a read begun before it is never kept after it.
func TestSnippetCache(t *testing.T) {
	t.Parallel()
	c := snippetCache{max: 3}
	for i, id := range []string{"a", "b", "c", "d"} {
		c.put("p", 0, id, strconv.Itoa(i))
	}
	c.put("p", 0, "b", "B")
	if _, ok := c.get("p", "a"); ok {
		t.Error("the oldest kept")
	}
	for id, want := range map[string]string{"b": "B", "c": "2", "d": "3"} {
		if v, ok := c.get("p", id); !ok || v != want {
			t.Errorf("%s: %q %v", id, v, ok)
		}
	}
	c.put("w", 0, "e", "4")
	if _, ok := c.get("p", "b"); ok || len(c.m) != 3 || len(c.order) != 3 {
		t.Errorf("past the bound: %v %v", c.m, c.order)
	}
	epoch := c.epochOf("p")
	c.drop("p")
	c.put("p", epoch, "late", "x")
	if _, ok := c.get("p", "late"); ok {
		t.Error("a read from before the drop kept")
	}
	if _, ok := c.get("p", "c"); ok {
		t.Error("dropped account's entry kept")
	}
	if v, ok := c.get("w", "e"); !ok || v != "4" || len(c.order) != 1 {
		t.Errorf("another account's: %q %v %v", v, ok, c.order)
	}
	c.put("p", c.epochOf("p"), "new", "y")
	if v, ok := c.get("p", "new"); !ok || v != "y" {
		t.Error("a read after the drop not kept")
	}
}

// A snippet read that fails is "" for its rows, kept nowhere, logged as
// a count with the account's name and nothing of the mail, and the
// snapshot is otherwise whole.
func TestSnapshotSnippetFails(t *testing.T) {
	// Serial: reads back the process's log.
	env := testmail.Setup(t)
	s := serverFor(t, env.Accounts)
	real, err := exec.LookPath("notmuch")
	if err != nil {
		t.Skip("notmuch not on PATH")
	}
	runs := notmuchScript(t, `printf '%s %s\n' "$NOTMUCH_CONFIG" "$*" >> "$LOG"
[ "$1" = show ] && { echo "Error: everything about id:secret@x" >&2; exit 1; }
exec '`+real+`' "$@"
`, s)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	_, doc := getSnapshot(t, s)
	log.SetOutput(os.Stderr)
	if len(doc.Rows) == 0 || len(doc.Failed) != 0 {
		t.Fatalf("%d rows, failed %v", len(doc.Rows), doc.Failed)
	}
	for _, r := range doc.Rows {
		if r.Snip != "" {
			t.Errorf("%s: %q", r.Subject, r.Snip)
		}
	}
	if !regexp.MustCompile(`snapshot personal: [0-9]+ snippets didn't read`).MatchString(logged.String()) ||
		!regexp.MustCompile(`snapshot work: [0-9]+ snippets didn't read`).MatchString(logged.String()) {
		t.Errorf("log: %s", logged.String())
	}
	for _, never := range []string{"secret", "Error", "@", "id:", "show"} {
		if strings.Contains(logged.String(), never) {
			t.Errorf("the log holds %q: %s", never, logged.String())
		}
	}
	n := len(runs())
	getSnapshot(t, s)
	if shows(runs()[n:])[env.Accounts[0].NotmuchConfig] != 1 {
		t.Error("a failed read was kept")
	}
}

// The bounds as built.
func TestSnapshotProductionBounds(t *testing.T) {
	t.Parallel()
	if PerPage != 50 || snapTextMax != 300 || snippetMax != 240 || snapMsgMax != 1<<10 ||
		snapIDsMax != 500 || snapIDsBytes != 16<<10 || notmuch.TextsMax != 8<<20 {
		t.Errorf("PerPage %d, text %d, snippet %d, msg %d, ids %d and %d, Texts %d",
			PerPage, snapTextMax, snippetMax, snapMsgMax, snapIDsMax, snapIDsBytes, notmuch.TextsMax)
	}
	// A third of the phone listener's write deadline (internal/phone
	// WriteTimeout is PhoneWriteWait).
	if snapshotWait != PhoneWriteWait/3 {
		t.Errorf("snapshotWait %v, PhoneWriteWait %v", snapshotWait, PhoneWriteWait)
	}
	// What New gives a server that a test may set otherwise on its own, as
	// numbers: against their constants they would follow any change.
	s := phoneServer(t)
	for _, b := range []struct {
		name      string
		got, want any
	}{
		{"snapshotMax", s.snapshotMax, 1 << 20},
		{"snapshotWait", s.snapshotWait, 10 * time.Second},
		{"snippets.max", s.snippets.max, 2048},
		{"previewWait", s.previewWait, 500 * time.Millisecond},
		{"statusReadTimeout", s.statusReadTimeout, 10 * time.Second},
		{"scans.bound", s.scans.bound, 20000},
		{"scans.chunk", s.scans.chunk, 2000},
		{"scans.timeout", s.scans.timeout, time.Minute},
		{"laterGrace", laterGrace, time.Second},
	} {
		if b.got != b.want {
			t.Errorf("%s is %v, want %v", b.name, b.got, b.want)
		}
	}
}

// holdNotmuch puts a stand-in notmuch in front of s's real one that,
// when hold (a shell condition) is true, touches the file held and waits:
// until it is killed, or open is called or the test ends, and it runs the
// real one. held goes with the test's directory, so a run nothing joined
// doesn't wait for good.
func holdNotmuch(t *testing.T, s *Server, hold string) (held string, open func(), runs func() []string) {
	t.Helper()
	real, err := exec.LookPath("notmuch")
	if err != nil {
		t.Skip("notmuch not on PATH")
	}
	dir := t.TempDir()
	held, release := filepath.Join(dir, "held"), filepath.Join(dir, "release")
	open = func() { os.WriteFile(release, nil, 0o600) }
	t.Cleanup(open)
	return held, open, notmuchScript(t, `printf '%s %s\n' "$NOTMUCH_CONFIG" "$*" >> "$LOG"
if `+hold+`; then touch '`+held+`'; `+teststand.Loop("[ -e "+teststand.Quote(held)+" ] && [ ! -e "+teststand.Quote(release)+" ]")+`; fi
exec '`+real+`' "$@"
`, s)
}

func waitFile(t *testing.T, path string) {
	t.Helper()
	for range 500 {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s never came", path)
}

// comes is whether the file at path is there before over closes, or a
// hang guard's time is up.
func comes(path string, over <-chan struct{}) bool {
	for end := time.Now().Add(2 * patience); time.Now().Before(end); {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		select {
		case <-over:
			return false
		case <-time.After(10 * time.Millisecond):
		}
	}
	return false
}

// A check-in answers in time whatever mail does: with notmuch held past
// snapshotWait it answers the mark and the oldest shell with an empty
// hash, so the shell still learns a reset or a retire; the snapshot's
// route answers 503. Neither waits for notmuch.
func TestSnapshotDeadline(t *testing.T) {
	// Serial: reads back the process's log.
	env := testmail.Setup(t)
	for name, prep := range map[string]func(*Server){
		"unsorted": func(*Server) {},
		// A sorted account's scan outlives the request; only work's
		// search is held, so the flight ends on its own.
		"sorted": func(s *Server) { w, _ := whyFixture(t); s.Attention = w.Attention },
	} {
		s := serverFor(t, env.Accounts)
		s.snapshotWait = 300 * time.Millisecond
		prep(s)
		_, open, _ := holdNotmuch(t, s, `[ "$1" = search ] && [ "$NOTMUCH_CONFIG" = '`+env.Accounts[1].NotmuchConfig+`' ]`)
		var logged bytes.Buffer
		log.SetOutput(&logged)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })
		f := pairedPhone()
		f.id.Reset = testMark
		var w *httptest.ResponseRecorder
		start := time.Now()
		whileShut(t, name+": the check-in", open, func() { w = doPhone(s.PhoneHandler(f), "GET", PhoneCheckinPath, "", withSession) })
		if d := time.Since(start); d < s.snapshotWait {
			t.Errorf("%s: the check-in gave up after %v", name, d)
		}
		if want := `{"version":1,"session":true,"reset":"` + testMark + `","oldest":1,"snapshot":""}`; w.Code != 200 || w.Body.String() != want {
			t.Errorf("%s: check-in %d %q", name, w.Code, w.Body)
		}
		start = time.Now()
		whileShut(t, name+": the snapshot", open, func() { w = phoneGet(s.PhoneHandler(pairedPhone()), PhoneSnapshotPath) })
		if d := time.Since(start); d < s.snapshotWait {
			t.Errorf("%s: the snapshot gave up after %v", name, d)
		}
		if w.Code != http.StatusServiceUnavailable || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || strings.Contains(w.Body.String(), "{") {
			t.Errorf("%s: snapshot %d %v %q", name, w.Code, w.Header(), w.Body)
		}
		log.SetOutput(os.Stderr)
		if strings.Contains(logged.String(), "didn't read") || !strings.Contains(logged.String(), "in time") {
			t.Errorf("%s: log %s", name, logged.String())
		}
		// The hold was all that stood in the way. What was held ends here.
		open()
		settle(t, s)
		s.snapshotWait = snapshotWait
		if w := phoneGet(s.PhoneHandler(pairedPhone()), PhoneSnapshotPath); w.Code != http.StatusOK {
			t.Errorf("%s: with notmuch let go, the snapshot is %d %q", name, w.Code, w.Body)
		}
	}
}

// A build cancelled during the list or during the snippets is no
// snapshot: an error, not a failed account nor missing snippets, nothing
// logged as either, and nothing it read kept.
func TestSnapshotCancelled(t *testing.T) {
	// Serial: reads back the process's log.
	env := testmail.Setup(t)
	personal, work := env.Accounts[0].NotmuchConfig, env.Accounts[1].NotmuchConfig
	for name, hold := range map[string]string{
		"the list": `[ "$1" = search ]`,
		// personal's snippets read; work's are held.
		"the snippets": `[ "$1" = show ] && [ "$NOTMUCH_CONFIG" = '` + work + `' ]`,
	} {
		s := serverFor(t, env.Accounts)
		held, open, runs := holdNotmuch(t, s, hold)
		ctx, cancel := context.WithCancel(context.Background())
		var logged bytes.Buffer
		log.SetOutput(&logged)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })
		var b []byte
		var err error
		built := make(chan struct{})
		go func() { defer close(built); b, err = s.snapshotBytes(ctx) }()
		// Cancelled once the read is held and not before: a cancel during
		// what comes ahead of it asks nothing of the read.
		if !comes(held, built) {
			open()
			cancel()
			select {
			case <-built:
				t.Fatalf("%s: the read was never held (%d bytes, %v)", name, len(b), err)
			case <-time.After(patience):
				t.Fatalf("%s: the read was never held, and the build never returned", name)
			}
		}
		cancel()
		// With notmuch still held, so by the cancel and nothing else: a read
		// that went on without it would end too, once let go, and the
		// context's error be returned all the same.
		whileShut(t, name+": the cancelled build", open, func() { <-built })
		log.SetOutput(os.Stderr)
		if b != nil || !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %d bytes, %v", name, len(b), err)
		}
		if logged.Len() != 0 {
			t.Errorf("%s: logged %s", name, logged.String())
		}
		if len(s.snippets.m) != 0 {
			t.Errorf("%s: kept %d snippets", name, len(s.snippets.m))
		}
		if name == "the snippets" && shows(runs())[personal] != 1 {
			t.Errorf("personal's snippets weren't read: %q", runs())
		}
	}
}

// More rows than a page holds: a server configured for 60 a page shows
// 51 threads, and the snapshot carries the first 50 of them and says
// there are more.
func TestSnapshotPerPage(t *testing.T) {
	t.Parallel()
	env := testmail.Setup(t)
	msgs := map[string]string{}
	var inbox []string
	for i := range 30 {
		id := fmt.Sprintf("more%02d@x", i)
		msgs[fmt.Sprintf("more%02d", i)] = mailMsg(id, time.Date(2026, 11, 1, 0, i, 0, 0, time.UTC).Format(time.RFC1123Z), fmt.Sprintf("More %02d", i), "", "", "Body.\n")
		inbox = append(inbox, id)
	}
	deliverMail(t, env.Account(t, "personal"), inbox, msgs)
	s := serverFor(t, env.Accounts)
	s.PerPage = 60
	page := getOK(t, s, "/")
	rows, _ := pageRows(page)
	if len(rows) != 51 || strings.Contains(page, `rel="next"`) {
		t.Fatalf("the page: %d rows", len(rows))
	}
	_, doc := getSnapshot(t, s)
	if len(doc.Rows) != PerPage || !doc.More {
		t.Fatalf("%d rows, more %v", len(doc.Rows), doc.More)
	}
	for i, r := range doc.Rows {
		if r.Thread != rows[i].attrs["data-thread"] {
			t.Errorf("row %d: %s, the page's %s", i, r.Thread, rows[i].attrs["data-thread"])
		}
	}
}

// A fold's authors are cut at 300 code points like a row's, on a rune
// boundary.
func TestSnapshotFoldAuthorsCut(t *testing.T) {
	t.Parallel()
	env := testmail.Setup(t)
	name := strings.Repeat("Ωx", 150) + "Ω"
	m := strings.Replace(mailMsg("long@x", "Tue, 01 Dec 2026 09:00:00 +0000", "Long name", "", "", "Hi.\n"), "Sam Ortiz", name, 1)
	deliverMail(t, env.Account(t, "personal"), []string{"long@x"}, map[string]string{"long": m})
	s := serverFor(t, env.Accounts)
	_, f := attnFixture(t)
	f.set("personal", "long@x", attention.Later)
	s.Attention = f
	_, doc := getSnapshot(t, s)
	if len(doc.Fold) == 0 || doc.Fold[0].View != "later" {
		t.Fatalf("folds %+v", doc.Fold)
	}
	if got := doc.Fold[0].Authors; got != string([]rune(name)[:snapTextMax]) {
		t.Errorf("Later's authors, %d code points: %q", utf8.RuneCountInString(got), got)
	}
}

// A row's ts is its message's date, whatever zone the Date header was
// written in; unsorted is the date sorting stopped at when an inbox is
// over the bound, and 0 when none is.
func TestSnapshotDates(t *testing.T) {
	t.Parallel()
	env := testmail.Setup(t)
	personal := env.Account(t, "personal")
	deliverMail(t, personal, []string{"when@x"}, map[string]string{"when": mailMsg("when@x", "Thu, 31 Dec 2026 23:30:00 -0800", "When", "", "", "Hi.\n")})
	s := serverFor(t, env.Accounts)
	w, _ := whyFixture(t)
	s.Attention = w.Attention
	_, doc := getSnapshot(t, s)
	var found bool
	for _, r := range doc.Rows {
		if r.Subject == "When" {
			found = true
			if want := time.Date(2027, 1, 1, 7, 30, 0, 0, time.UTC).Unix(); r.TS != want {
				t.Errorf("ts %d, want %d", r.TS, want)
			}
		}
	}
	if !found || doc.Unsorted != 0 {
		t.Fatalf("found %v, unsorted %d", found, doc.Unsorted)
	}
	s.scans.bound, s.scans.chunk = 4, 3
	var newest []notmuch.ThreadSummary
	if err := json.Unmarshal(personal.Notmuch(t, "search", "--format=json", "--output=summary", "--sort=newest-first", "--exclude=all", "--limit=4", "tag:inbox"), &newest); err != nil || len(newest) != 4 {
		t.Fatalf("%d threads: %v", len(newest), err)
	}
	// The bound isn't part of a scan's key: the next one reads again.
	s.scans.mu.Lock()
	s.scans.done = nil
	s.scans.mu.Unlock()
	_, doc = getSnapshot(t, s)
	if doc.Unsorted <= 0 || doc.Unsorted != newest[3].Timestamp {
		t.Errorf("unsorted %d, the fourth newest %d", doc.Unsorted, newest[3].Timestamp)
	}
}

// The snippet cache through its caller: a build whose notmuch show read
// the old text and is held there while the message changes, the account
// syncs and a second build reads and keeps the new text, keeps nothing
// when it is released; the next build has the new text, from the cache.
func TestSnippetCacheAcrossASync(t *testing.T) {
	t.Parallel()
	env := testmail.Setup(t)
	personal := env.Account(t, "personal")
	deliverMail(t, personal, []string{"cache@x"}, map[string]string{"cache": mailMsg("cache@x", "Wed, 02 Dec 2026 09:00:00 +0000", "Cached", "", "", "Old text.\n")})
	s := serverFor(t, env.Accounts)
	real, err := exec.LookPath("notmuch")
	if err != nil {
		t.Skip("notmuch not on PATH")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "arm"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	runs := notmuchScript(t, `D='`+dir+`'
printf '%s %s\n' "$NOTMUCH_CONFIG" "$*" >> "$LOG"
if [ "$1" = show ] && [ "$NOTMUCH_CONFIG" = '`+personal.NotmuchConfig+`' ] && mv "$D/arm" "$D/held" 2>/dev/null; then
  out=$('`+real+`' "$@") || exit 1
  touch "$D/read"
  `+teststand.Loop(`[ -e "$D/held" ]`)+`
  printf '%s\n' "$out"
  exit 0
fi
exec '`+real+`' "$@"
`, s)
	snip := func(doc snapshotDoc) string {
		for _, r := range doc.Rows {
			if r.Subject == "Cached" {
				return r.Snip
			}
		}
		t.Fatal("no row Cached")
		return ""
	}
	first := make(chan []byte, 1)
	go func() { first <- phoneGet(s.PhoneHandler(pairedPhone()), PhoneSnapshotPath).Body.Bytes() }()
	waitFile(t, filepath.Join(dir, "read"))
	if err := os.WriteFile(filepath.Join(personal.Root, "gmail", "mail", "cur", "cache:2,"), []byte(mailMsg("cache@x", "Wed, 02 Dec 2026 09:00:00 +0000", "Cached", "", "", "New text.\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	s.Synced("personal")
	if _, doc := getSnapshot(t, s); snip(doc) != "New text." {
		t.Fatalf("the second build: %q", snip(doc))
	}
	os.Remove(filepath.Join(dir, "held"))
	var doc snapshotDoc
	if err := json.Unmarshal(<-first, &doc); err != nil || snip(doc) != "Old text." {
		t.Fatalf("the held build: %v %q", err, snip(doc))
	}
	n := len(runs())
	if _, doc := getSnapshot(t, s); snip(doc) != "New text." || shows(runs()[n:])[personal.NotmuchConfig] != 0 {
		t.Errorf("the next build: %q, shows %v", snip(doc), shows(runs()[n:]))
	}
}

// A batch whose notmuch show passes notmuch.TextsMax (a large text
// attachment comes out with it) is snippets that failed: that account's
// rows have none, nothing of it is kept, and it is logged as a count. The
// other account's are read.
func TestSnapshotSnippetsOverTheirBound(t *testing.T) {
	// Serial: reads back the process's log.
	env := testmail.Setup(t)
	personal := env.Account(t, "personal")
	line := strings.Repeat("a", 299) + "\n"
	big := "MIME-Version: 1.0\nContent-Type: multipart/mixed; boundary=b\n"
	body := "--b\nContent-Type: text/plain\n\nThe note.\n--b\nContent-Type: text/plain; name=log.txt\nContent-Disposition: attachment; filename=log.txt\n\n" +
		strings.Repeat(line, notmuch.TextsMax/len(line)+1) + "--b--\n"
	deliverMail(t, personal, []string{"big@x"}, map[string]string{"big": mailMsg("big@x", "Wed, 02 Dec 2026 09:00:00 +0000", "Big log", "", big, body)})
	s := serverFor(t, env.Accounts)
	runs := notmuchLog(t, s)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	_, doc := getSnapshot(t, s)
	log.SetOutput(os.Stderr)
	var work int
	for _, r := range doc.Rows {
		if r.Account == "personal" && r.Snip != "" {
			t.Errorf("%s: %q", r.Subject, r.Snip)
		}
		if r.Account == "work" && r.Snip != "" {
			work++
		}
	}
	if work == 0 || len(doc.Failed) != 0 {
		t.Errorf("%d work snippets, failed %v", work, doc.Failed)
	}
	if !regexp.MustCompile(`snapshot personal: [0-9]+ snippets didn't read`).MatchString(logged.String()) || strings.Contains(logged.String(), "work") {
		t.Errorf("log: %s", logged.String())
	}
	n := len(runs())
	getSnapshot(t, s)
	if got := shows(runs()[n:]); got[personal.NotmuchConfig] != 1 || len(got) != 1 {
		t.Errorf("the next build's shows: %v", got)
	}
}
