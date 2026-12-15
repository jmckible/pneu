package web

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/attention"
	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/testmail"
)

// jsList is the shell-list.js line `var NAME = [...];` read as a JSON
// list of strings: the script keeps each word list on one line so that
// this test can hold it to the server's words.
func jsList(t *testing.T, src, name string) []string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^  var ` + name + ` = (\[[^\n]*\]);$`).FindStringSubmatch(src)
	if m == nil {
		t.Fatalf("shell-list.js has no one-line %s", name)
	}
	var out []string
	if err := json.Unmarshal([]byte(strings.ReplaceAll(m[1], "'", `"`)), &out); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return out
}

func jsInt(t *testing.T, src, name string) int {
	t.Helper()
	m := regexp.MustCompile(`(?m)^  var ` + name + ` = ([0-9]+)(?: << ([0-9]+))?;$`).FindStringSubmatch(src)
	if m == nil {
		t.Fatalf("shell-list.js has no one-line %s", name)
	}
	n, _ := strconv.Atoi(m[1])
	if m[2] != "" {
		k, _ := strconv.Atoi(m[2])
		n <<= k
	}
	return n
}

func jsonKeys(t reflect.Type) []string {
	var out []string
	for i := range t.NumField() {
		out = append(out, strings.Split(t.Field(i).Tag.Get("json"), ",")[0])
	}
	return out
}

// The shell's validator takes exactly the words, keys and bounds the
// server writes: a word the server adds that the shell lacks would refuse
// every snapshot carrying it, and one the shell has that the server never
// writes would let a value through that nothing means.
func TestShellListWords(t *testing.T) {
	raw, err := webStatic("shell-list.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	sorted := func(s []string) []string { return slices.Sorted(slices.Values(s)) }

	levels := []string{string(attention.Now), string(attention.Today), string(attention.Later), string(attention.Never)}
	for _, l := range levels {
		if _, err := attention.ParseLevel(l); err != nil {
			t.Fatal(err)
		}
	}
	if got := jsList(t, src, "LEVELS"); !slices.Equal(got, levels) {
		t.Errorf("LEVELS %q, the server's %q", got, levels)
	}
	if got, want := jsList(t, src, "DECIDERS"), []string{byUser, byRule, byModel, byAuto, byNone}; !slices.Equal(got, want) {
		t.Errorf("DECIDERS %q, the server's %q", got, want)
	}
	kinds := []string{""}
	for _, w := range kindWords {
		kinds = append(kinds, w)
	}
	if got := jsList(t, src, "WHY_KINDS"); !slices.Equal(sorted(got), sorted(kinds)) {
		t.Errorf("WHY_KINDS %q, the server's %q", got, kinds)
	}
	var by []string
	for _, w := range byWords {
		by = append(by, w)
	}
	if got := jsList(t, src, "WHY_BY"); !slices.Equal(sorted(got), sorted(by)) {
		t.Errorf("WHY_BY %q, the server's %q", got, by)
	}
	// The sections a sectioned Inbox draws, by key.
	var secs []string
	for _, s := range []listSection{{Key: "now"}, {Key: "today"}} {
		secs = append(secs, s.Key)
	}
	if got := jsList(t, src, "SECTIONS"); !slices.Equal(got, secs) {
		t.Errorf("SECTIONS %q", got)
	}
	// The folds: Later and Noise as the tube names them.
	var folds []string
	for _, l := range navViews {
		if l.View == "later" || l.View == "noise" {
			folds = append(folds, l.View+": ['"+l.Name+"', '"+l.Href+"']")
		}
	}
	if want := "  var FOLDS = { " + strings.Join(folds, ", ") + " };\n"; len(folds) != 2 || !strings.Contains(src, want) {
		t.Errorf("FOLDS is not %q", want)
	}

	for name, want := range map[string]int{"MAX_BYTES": snapshotMax, "ROWS_MAX": PerPage, "TEXT_MAX": snapTextMax, "SNIP_MAX": snippetMax,
		"MSG_BYTES": snapMsgMax, "IDS_MAX": snapIDsMax, "IDS_BYTES": snapIDsBytes} {
		if got := jsInt(t, src, name); got != want {
			t.Errorf("%s %d, the server's %d", name, got, want)
		}
	}
	for name, typ := range map[string]reflect.Type{"DOC_KEYS": reflect.TypeFor[snapshotDoc](), "ROW_KEYS": reflect.TypeFor[snapRow](),
		"WHY_KEYS": reflect.TypeFor[snapWhy](), "FOLD_KEYS": reflect.TypeFor[snapFold]()} {
		m := regexp.MustCompile(`(?s)  var ` + name + ` = (\[[^\]]*\]);`).FindStringSubmatch(src)
		if m == nil {
			t.Fatalf("shell-list.js has no %s", name)
		}
		var got []string
		if err := json.Unmarshal([]byte(strings.ReplaceAll(m[1], "'", `"`)), &got); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if want := jsonKeys(typ); !slices.Equal(got, want) {
			t.Errorf("%s %q, the server's %q", name, got, want)
		}
	}
	// The account names the config takes.
	m := regexp.MustCompile(`(?m)^  var ACCOUNT = /(\^[^/\n]*\$)/;$`).FindStringSubmatch(src)
	if m == nil {
		t.Fatal("shell-list.js has no one-line ACCOUNT")
	}
	account := regexp.MustCompile(m[1])
	for _, name := range []string{"personal", "work", "a", "A.b_c-9", "", "-a", ".a", "_a", "a b", "a/b", "é", strings.Repeat("a", 32), strings.Repeat("a", 33),
		"a\n", "a%2F", "a:b"} {
		if account.MatchString(name) != config.ValidName(name) {
			t.Errorf("ACCOUNT and the config differ on %q", name)
		}
	}
}

// The shell's two scripts draw mail only as text: no way of parsing a
// string as markup appears in either, no string is evaluated, and the
// only URLs set on the page are a row's url and a fold's href, which the
// validator built and compared before.
func TestShellTextOnly(t *testing.T) {
	for _, name := range []string{"shell.js", "shell-list.js"} {
		raw, err := webStatic(name)
		if err != nil {
			t.Fatal(err)
		}
		src := string(raw)
		for _, sink := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "DOMParser", "createContextualFragment",
			"setHTMLUnsafe", "parseHTMLUnsafe", "srcdoc", "eval(", "Function(", ".src =", "'src'", "style", "javascript:", "location.href", "location.assign",
			"window.open", "postMessage", "importScripts", "import("} {
			if strings.Contains(src, sink) {
				t.Errorf("%s says %q", name, sink)
			}
		}
		sets := regexp.MustCompile(`setAttribute\('([a-z-]+)', ([^)]*)\)`).FindAllStringSubmatch(src, -1)
		for _, m := range sets {
			if m[1] == "href" && m[2] != "r.url" && m[2] != "f.href" {
				t.Errorf("%s sets href to %s", name, m[2])
			}
			if strings.HasPrefix(m[1], "on") || m[1] == "src" || m[1] == "action" || m[1] == "formaction" {
				t.Errorf("%s sets %s", name, m[1])
			}
		}
		if name == "shell-list.js" && len(sets) == 0 {
			t.Error("shell-list.js sets no attribute: the pattern no longer reads it")
		}
	}
	// The url the validator takes is the one it builds from the row's own
	// account and thread, and a fold's href is one of two constants.
	raw, _ := webStatic("shell-list.js")
	if !strings.Contains(string(raw), "if (r.url !== '/t/' + encodeURIComponent(r.account) + '/' + encodeURIComponent(r.thread)) return false;") {
		t.Error("shell-list.js no longer takes only the url it builds")
	}
}

// shellTakes runs shell-list.js's validator under node on each body and
// says, for each, "refused" or its rows, failed accounts and heavy rows.
func shellTakes(t *testing.T, bodies [][]byte) []string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	dir := t.TempDir()
	var files []string
	for i, b := range bodies {
		p := filepath.Join(dir, strconv.Itoa(i)+".json")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		files = append(files, p)
	}
	list, err := filepath.Abs("../../web/static/shell-list.js")
	if err != nil {
		t.Fatal(err)
	}
	script := `const P = require(process.argv[1]); const fs = require('fs');
for (const f of process.argv.slice(2)) {
  const t = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(fs.readFileSync(f));
  const d = P.snapshot(t);
  console.log(d === null ? 'refused' : d.rows.length + ' rows ' + d.failed.length + ' failed ' + d.rows.filter((r) => r.heavy).length + ' heavy');
}`
	out, err := exec.Command(node, append([]string{"-e", script, list}, files...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != len(files) {
		t.Fatalf("node said:\n%s", out)
	}
	return lines
}

// The validator in shell-list.js takes every snapshot the server writes
// from the fixture: sorted, unsorted, a failed account's partial one and
// a heavy row's, as the bytes the route sends.
func TestShellListTakesSnapshots(t *testing.T) {
	lines := shellTakes(t, fixtureSnapshots(t))
	var failed, heavy bool
	for i, l := range lines {
		if l == "refused" {
			t.Errorf("the shell refused the server's snapshot %d", i)
		}
		failed = failed || !strings.Contains(l, " 0 failed")
		heavy = heavy || !strings.HasSuffix(l, " 0 heavy")
	}
	if !failed || !heavy {
		t.Errorf("the fixtures lack a partial or a heavy snapshot:\n%s", strings.Join(lines, "\n"))
	}
}

// A sorted row whose deciding message the shell couldn't take as one of
// its ids (none matched, none decided, one of the thread's others, an id
// past its bound) goes out heavy with no msg and no ids, so the phone
// takes the snapshot and can't act on that row; a row the shell would
// refuse, sent as it was, would refuse the whole snapshot.
func TestSnapshotRowsTheShellTakes(t *testing.T) {
	long := strings.Repeat("m", snapMsgMax) + "@x"
	var rows []snapRow
	for name, c := range map[string]struct {
		matched, other []string
		msg            string
	}{
		"no matched ids":    {nil, []string{"r@x"}, ""},
		"no deciding id":    {[]string{"m@x"}, []string{"r@x"}, ""},
		"an unmatched id":   {[]string{"m@x"}, []string{"r@x"}, "r@x"},
		"an id of no row's": {[]string{"m@x"}, nil, "z@x"},
		"an id past 1 KiB":  {[]string{long}, nil, long},
	} {
		it := threadOf(name, "a", c.matched, c.other)
		it.Attn, it.AttnBy, it.msg = attention.Later, byModel, c.msg
		it.why = whyOf(byModel, attention.KindBulk)
		r := snapRowOf(it, "the snippet")
		if !r.Heavy || r.Msg != "" || len(r.IDs) != 0 || len(r.Rest) != 0 || r.By != "model" || r.Why == nil || r.Snip != "the snippet" {
			t.Errorf("%s: %+v", name, r)
		}
		rows = append(rows, r)
	}
	it := threadOf("decided", "a", []string{"m@x"}, []string{"r@x"})
	it.Attn, it.AttnBy, it.msg = attention.Now, byUser, "m@x"
	if r := snapRowOf(it, ""); r.Heavy || r.Msg != "m@x" {
		t.Errorf("a row its own message decided: %+v", r)
	} else {
		rows = append(rows, r)
	}
	doc := func(rows []snapRow) []byte {
		b, err := json.Marshal(snapshotDoc{Version: 1, Accounts: []string{"personal"}, Failed: []string{}, Rows: rows, Fold: []snapFold{}})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	// A row as it would be without the rule.
	bare := rows[0]
	bare.Heavy, bare.Msg, bare.IDs, bare.Rest = false, "r@x", []string{"m@x"}, []string{"r@x"}
	got := shellTakes(t, [][]byte{doc(rows), doc([]snapRow{bare})})
	if want := []string{"6 rows 0 failed 5 heavy", "refused"}; !slices.Equal(got, want) {
		t.Errorf("the shell: %q, want %q", got, want)
	}
}

// fixtureSnapshots is the snapshot route's bytes over the fixture mail:
// sorted, unsorted, levels only, with one account failed, and with a
// heavy row.
func fixtureSnapshots(t *testing.T) [][]byte {
	var out [][]byte
	env := testmail.Setup(t)
	for _, prep := range []func(*Server){
		func(s *Server) { w, _ := whyFixture(t); s.Attention = w.Attention },
		func(*Server) {},
		func(s *Server) { _, f := attnFixture(t); s.Attention = f },
	} {
		s := serverFor(t, env.Accounts)
		prep(s)
		b, _ := getSnapshot(t, s)
		out = append(out, b)
	}

	accts := slices.Clone(env.Accounts)
	accts[1].NotmuchConfig = filepath.Join(t.TempDir(), "gone", "notmuch-config")
	s := serverFor(t, accts)
	w, _ := whyFixture(t)
	s.Attention = w.Attention
	log.SetOutput(io.Discard)
	b, _ := getSnapshot(t, s)
	log.SetOutput(os.Stderr)
	out = append(out, b)

	heavy := testmail.Setup(t)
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
	deliverMail(t, heavy.Account(t, "personal"), inbox, msgs)
	s = serverFor(t, heavy.Accounts)
	_, f := attnFixture(t)
	f.set("personal", "big007@x", attention.Now)
	s.Attention = verdictAttention{f, map[string]attention.Verdict{"big007@x": {Attention: attention.Now, By: attention.ByModel}}}
	b, _ = getSnapshot(t, s)
	return append(out, b)
}
