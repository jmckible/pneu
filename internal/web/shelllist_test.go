package web

import (
	"encoding/json"
	"fmt"
	"maps"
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
	t.Parallel()
	raw, err := webStatic("shell-list.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	sorted := func(s []string) []string { return slices.Sorted(slices.Values(s)) }

	// A snapshot is Inbox's first page: its sorted rows are the levels
	// Inbox shows, and the rest are folded or not sorted.
	var levels []string
	for _, l := range attnViews["inbox"] {
		levels = append(levels, string(l))
	}
	if got := jsList(t, src, "INBOX_LEVELS"); !slices.Equal(got, levels) {
		t.Errorf("INBOX_LEVELS %q, the server's %q", got, levels)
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
	// usualOf's words, and none for a row with nothing to file.
	if got, want := jsList(t, src, "USUALS"), []string{"", usualArchive, usualTrash}; !slices.Equal(got, want) {
		t.Errorf("USUALS %q, the server's %q", got, want)
	}
	// Each decider's word as whyOf writes it, and none for no verdict; the
	// why is the user's own only for a rule's.
	var by []string
	for _, d := range []string{byUser, byRule, byModel, byAuto} {
		by = append(by, d+": '"+byWords[d]+"'")
	}
	if want := "  var WHY_BY = { " + strings.Join(by, ", ") + " };\n"; len(byWords) != 4 || whyOf(byNone, "") != nil || !strings.Contains(src, want) {
		t.Errorf("WHY_BY is not %q", want)
	}
	for _, d := range []string{byUser, byRule, byModel, byAuto} {
		if w := whyOf(d, ""); w.Mine != (d == "rule") {
			t.Errorf("whyOf(%s).Mine %v: shell-list.js holds mine to the rule's alone", d, w.Mine)
		}
	}
	if !strings.Contains(src, "w.by === WHY_BY[by] && w.mine === (by === 'rule');") {
		t.Error("shell-list.js no longer holds why.by and why.mine to the decider")
	}
	// The sections a sectioned Inbox draws, by key, with their names and
	// icons, and the level each holds.
	secs := []*listSection{sectionNow, sectionToday}
	if got := jsList(t, src, "SECTIONS"); !slices.Equal(got, []string{secs[0].Key, secs[1].Key}) || !slices.Equal(got, levels) {
		t.Errorf("SECTIONS %q", got)
	}
	var names []string
	for _, s := range secs {
		names = append(names, s.Key+": ['"+s.Name+"', '"+s.Icon+"']")
	}
	if want := "  var SECTION_NAMES = { " + strings.Join(names, ", ") + " };\n"; !strings.Contains(src, want) {
		t.Errorf("SECTION_NAMES is not %q", want)
	}
	// The folds: Later and Noise as the tube names them, in its order.
	var folds, order []string
	for _, l := range navViews {
		if l.View == "later" || l.View == "noise" {
			folds = append(folds, l.View+": ['"+l.Name+"', '"+l.Href+"']")
			order = append(order, l.View)
		}
	}
	if want := "  var FOLDS = { " + strings.Join(folds, ", ") + " };\n"; len(folds) != 2 || !strings.Contains(src, want) {
		t.Errorf("FOLDS is not %q", want)
	}
	if got := jsList(t, src, "FOLD_ORDER"); !slices.Equal(got, order) {
		t.Errorf("FOLD_ORDER %q, the tube's %q", got, order)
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
// string as markup appears in either, no string is evaluated, no URL or
// style is set as a property, and every attribute set is one of a short
// list, by a literal name: in shell-list.js, the exact (name, value)
// pairs below, the only URLs a row's url and a fold's href, which the
// validator built and compared before, and the only classes literals.
func TestShellTextOnly(t *testing.T) {
	t.Parallel()
	sinks := []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "DOMParser", "createContextualFragment",
		"setHTMLUnsafe", "parseHTMLUnsafe", "srcdoc", "eval(", "Function(", ".src", "'src'", "style", "javascript:", "location.href", "location.assign",
		"window.open", "postMessage", "importScripts", "import(", ".action", ".formAction", ".ping", ".title",
		".className", ".dataset", ".attributes", "setAttributeNS", "toggleAttribute", "setAttributeNode", "['setAttribute']",
		"Reflect.", "Object.assign(", "Object.defineProperty("}
	allowed := map[string][]string{
		"shell-list.js": {
			"e.setAttribute('class', cls)",
			"li.setAttribute('data-sec', sec)",
			"li.setAttribute('data-attn', r.attn)",
			"li.setAttribute('data-sec', r.sec)",
			"a.setAttribute('href', r.url)",
			"time.setAttribute('datetime', new Date(r.ts * 1000).toISOString())",
		},
		"shell-act.js": {
			"page.els.status.setAttribute('class', '')",
			"page.els.status.setAttribute('class', kind === 'error' ? 'show error' : 'show')",
			"b.setAttribute('type', 'button')",
			"b.setAttribute('class', 'acts')",
			"b.setAttribute('aria-label', 'Actions')",
		},
	}
	// shell.js's own attributes, each on its own element or the root,
	// none of them a URL.
	names := []string{"data-admitted", "data-copy", "data-sync", "data-checkin", "data-loading", "data-scrolled", "data-leaving", "hidden", "data-sections", "data-empty",
		"data-mark", "data-pull", "data-browser", "data-unread"}
	call := regexp.MustCompile(`([A-Za-z_.]+)\.setAttribute\((.*)\);`)
	propWrite := regexp.MustCompile(`\.(href|src|action|formAction|srcdoc|ping|target|title|id|className|cssText|style)\s*(=[^=]|\+=)`)
	for _, name := range []string{"shell.js", "shell-list.js", "shell-act.js"} {
		raw, err := webStatic(name)
		if err != nil {
			t.Fatal(err)
		}
		src := string(raw)
		for _, sink := range sinks {
			said := src
			if name == "shell.js" && sink == "location.assign" {
				// The one way a tap leaves; what it may name is
				// TestWorkerPairsAgree's.
				said = strings.Replace(src, "location.assign(w.to);", "", 1)
			}
			if name == "shell-act.js" && sink == ".action" {
				// An undo entry's action, read; a form's would be written,
				// which propWrite finds.
				said = strings.NewReplacer("resp.action,", "", "e.action", "").Replace(src)
			}
			if strings.Contains(said, sink) {
				t.Errorf("%s says %q", name, sink)
			}
		}
		if m := propWrite.FindString(src); m != "" {
			t.Errorf("%s writes %q", name, m)
		}
		var got []string
		for _, l := range strings.Split(src, "\n") {
			if !strings.Contains(l, "setAttribute(") {
				continue
			}
			m := call.FindAllStringSubmatch(l, -1)
			if len(m) != 1 || strings.Count(l, "setAttribute(") != 1 {
				t.Errorf("%s: a setAttribute this test can't read: %s", name, strings.TrimSpace(l))
				continue
			}
			got = append(got, m[0][1]+".setAttribute("+m[0][2]+")")
			if name == "shell.js" {
				lit := regexp.MustCompile(`^'([a-z-]+)', (?:'[a-z]*'|state|status|motion)$`).FindStringSubmatch(m[0][2])
				if lit == nil || !slices.Contains(names, lit[1]) {
					t.Errorf("shell.js sets %s", m[0][2])
				}
			}
		}
		if want, ok := allowed[name]; ok && !slices.Equal(got, want) {
			t.Errorf("%s sets\n%s\nwant\n%s", name, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	// touch.js draws the mark by a number of hundredths, in one place, and
	// a swiped row (swiping) by a number of px from the finger or a
	// literal: its face's transform and the literal attributes here.
	raw, _ := webStatic("touch.js")
	swipe := regexp.MustCompile(`(?ms)^  function swiping\(.*?^  \}$`).FindString(string(raw))
	var draws []string
	for _, l := range strings.Split(swipe, "\n") {
		if strings.Contains(l, "setAttribute(") || strings.Contains(l, ".style") || strings.Contains(l, "createElement(") {
			draws = append(draws, strings.TrimSpace(l))
		}
	}
	if want := []string{
		"s.face.style.transform = '';",
		"var ground = document.createElement('span');",
		"ground.setAttribute('class', 'ground');",
		"ground.setAttribute('data-act', act);",
		"if (right) ground.setAttribute('data-way', 'right');",
		"swiped.li.setAttribute('data-swipe', past ? 'past' : 'on');",
		"swiped.face.style.transform = 'translateX(' + far + 'px)';",
		"s.li.setAttribute('data-swipe', 'gone');",
		"s.face.style.transform = s.right ? 'translateX(100%)' : 'translateX(-100%)';",
		"if (still) s.li.setAttribute('hidden', '');",
		"s.li.setAttribute('data-swipe', 'back');",
		"s.face.style.transform = 'translateX(0)';",
	}; !slices.Equal(draws, want) {
		t.Errorf("touch.js draws a swipe by\n%s\nwant\n%s", strings.Join(draws, "\n"), strings.Join(want, "\n"))
	}
	// The empty mark turned (dialing) is drawn by numbers, and the heading's
	// letters are DIAL's names (rolling).
	dial := regexp.MustCompile(`(?ms)^  function dialing\(.*?^  \}$`).FindString(string(raw))
	if strings.Count(dial, ".style") != 0 || strings.Count(dial, ".textContent") != 0 || strings.Count(dial, "rolling(") != 1 ||
		!strings.Contains(dial, "word = rolling(h, name(shown), name(by));") ||
		!strings.Contains(dial, "function name(by) { return DIAL[((from + by) % 3 + 3) % 3][1]; }") ||
		!strings.Contains(dial, "g.setAttribute('transform', 'translate(0 ' + y.toFixed(3) + ') rotate(' + (d.angle - b.at * DIAL_STEP).toFixed(2) + ')');") ||
		!strings.Contains(dial, "line.setAttribute('d', pairs[k] ? between(pairs[k][0], pairs[k][1], b.far) : '');") {
		t.Error("touch.js draws the dial another way")
	}
	if strings.Count(string(raw), "strokeDashoffset") != 1 || !strings.Contains(string(raw), "el.style.strokeDashoffset = now === 100 ? '' : String(now / 100);") {
		t.Error("touch.js draws the mark another way")
	}
	// shell-act.js makes one button of its own, a row's Actions, and
	// draws no words itself.
	raw, _ = webStatic("shell-act.js")
	src := string(raw)
	if strings.Count(src, "createElement(") != 1 || strings.Count(src, "createElement('button')") != 1 ||
		strings.Contains(src, ".textContent = ") {
		t.Error("shell-act.js makes other elements")
	}
	// The toast's words, which may be mail's (a subject), are toast.js's to
	// draw: as text alone, in elements el makes of a literal tag.
	raw, _ = webStatic("toast.js")
	src = string(raw)
	for _, sink := range sinks {
		if sink != ".className" && strings.Contains(src, sink) {
			t.Errorf("toast.js says %q", sink)
		}
	}
	if strings.Count(src, "createElement(") != 1 || strings.Count(src, ".textContent = ") != 1 || !strings.Contains(src, "if (text) e.textContent = text;") {
		t.Error("toast.js draws its words another way")
	}
	for _, m := range regexp.MustCompile(`\bel\(([^,)]*)`).FindAllStringSubmatch(src, -1) {
		if !slices.Contains([]string{"tag", "'span'", "'button'", "'kbd'"}, m[1]) {
			t.Errorf("toast.js makes %s", m[1])
		}
	}
	raw, _ = webStatic("shell-list.js")
	src = string(raw)
	// The url the validator takes is the one it builds from the row's own
	// account and thread, and a fold's href is one of two constants.
	if !strings.Contains(src, "if (r.url !== '/t/' + encodeURIComponent(r.account) + '/' + encodeURIComponent(r.thread)) return false;") {
		t.Error("shell-list.js no longer takes only the url it builds")
	}
	if !strings.Contains(src, "return f.name === want[0] && f.href === want[1] &&") {
		t.Error("shell-list.js no longer takes only a fold's own href")
	}
	// Nothing draws the fold (docs/inbox.md, 6): its authors are only
	// validated, and of Later's entry the controls read the count and more.
	if strings.Count(src, "f.authors") != 1 || strings.Count(src, "f.href") != 1 || strings.Contains(src, "data-fold") ||
		!strings.Contains(src, "return f ? { n: Number(f.count.replace(/,/g, '')), more: f.more, unread: f.unread } : { n: 0, more: doc.fold.some(function (x) { return x.more; }), unread: false };") {
		t.Error("shell-list.js draws from the fold")
	}
	// A class is a literal, or a literal and the words of a row's flags.
	if strings.Count(src, "createElement(") != 1 || !strings.Contains(src, "var e = document.createElement(tag);") {
		t.Error("shell-list.js makes elements other than through el")
	}
	classes := []string{"", "null", "'sec'", "'face'", "'nm'", "'authors'", "'count'", "'date'", "'subject'", "'snip'", "'who'", "'n'", "'sr-only'",
		"'row' + (r.unread ? ' unread' : '') + (r.flagged ? ' flagged' : '') + (r.attach ? ' attach' : '')"}
	n := 0
	for _, c := range jsCalls(src, "el") {
		n++
		if len(c) == 0 || !slices.Contains([]string{"'li'", "'a'", "'span'", "'time'"}, c[0]) {
			t.Errorf("el(%s)", strings.Join(c, ", "))
			continue
		}
		cls := ""
		if len(c) > 1 {
			cls = c[1]
		}
		if !slices.Contains(classes, cls) {
			t.Errorf("el gives the class %s", cls)
		}
	}
	if n < 10 {
		t.Errorf("el is called %d times: the pattern no longer reads it", n)
	}
}

// jsCalls is each call of the function name in src (not a method), as
// its top-level arguments, split at commas outside brackets and quotes.
func jsCalls(src, name string) [][]string {
	var out [][]string
	at := regexp.MustCompile(`(^|[^A-Za-z0-9_.$])` + name + `\(`)
	for _, m := range at.FindAllStringIndex(src, -1) {
		i := m[1]
		if strings.HasPrefix(src[m[0]:], "function") || strings.HasSuffix(src[:m[0]+1], "function ") {
			continue
		}
		var args []string
		depth, start, quote := 0, i, byte(0)
		for ; i < len(src); i++ {
			ch := src[i]
			if quote != 0 {
				if ch == '\\' {
					i++
				} else if ch == quote {
					quote = 0
				}
				continue
			}
			switch ch {
			case '\'', '"':
				quote = ch
			case '(', '[', '{':
				depth++
			case ')', ']', '}':
				if depth == 0 {
					if a := strings.TrimSpace(src[start:i]); a != "" || len(args) > 0 {
						args = append(args, a)
					}
					out = append(out, args)
					i = len(src)
					continue
				}
				depth--
			case ',':
				if depth == 0 {
					args = append(args, strings.TrimSpace(src[start:i]))
					start = i + 1
				}
			}
		}
	}
	return out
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
	t.Parallel()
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
	t.Parallel()
	long := strings.Repeat("m", snapMsgMax) + "@x"
	var rows, plain []snapRow
	// Each row its own thread: a snapshot names a thread once.
	own := func(r snapRow) snapRow {
		r.Thread = fmt.Sprintf("%016x", len(rows)+len(plain)+1)
		r.URL = "/t/personal/" + r.Thread
		return r
	}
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
		it.Attn, it.AttnBy, it.msg, it.sec = attention.Now, byModel, c.msg, sectionNow
		it.why = whyOf(byModel, attention.KindBulk)
		r := own(snapRowOf(it, "the snippet"))
		if !r.Heavy || r.Msg != "" || len(r.IDs) != 0 || len(r.Rest) != 0 || r.By != "model" || r.Why == nil || r.Snip != "the snippet" {
			t.Errorf("%s: %+v", name, r)
		}
		rows = append(rows, r)
	}
	// Ids the shell wouldn't take as they are, in a row nothing sorted.
	for name, c := range map[string]struct{ matched, other []string }{
		"unsorted, no matched ids":  {nil, []string{"r@x"}},
		"an empty id":               {[]string{"m@x", ""}, nil},
		"a control character":       {[]string{"m\x01@x"}, nil},
		"a C1 control character":    {[]string{"m\u0085@x"}, nil},
		"an id twice":               {[]string{"m@x", "m@x"}, nil},
		"an id matched and not":     {[]string{"m@x"}, []string{"m@x"}},
		"a control character, rest": {[]string{"m@x"}, []string{"r\t@x"}},
	} {
		r := own(snapRowOf(threadOf(name, "a", c.matched, c.other), "the snippet"))
		if !r.Heavy || r.Msg != "" || len(r.IDs) != 0 || len(r.Rest) != 0 || r.Snip != "the snippet" {
			t.Errorf("%s: %+v", name, r)
		}
		plain = append(plain, r)
	}
	it := threadOf("decided", "a", []string{"m@x"}, []string{"r@x"})
	it.Attn, it.AttnBy, it.msg, it.sec = attention.Now, byUser, "m@x", sectionNow
	it.why = whyOf(byUser, "")
	// A sorted row with ids always has a usual (usualOf), and one sent
	// without would be refused: it goes out heavy.
	if r := snapRowOf(it, ""); !r.Heavy || len(r.IDs) != 0 || len(r.Rest) != 0 {
		t.Errorf("a sorted row with no usual: %+v", r)
	}
	it.usual = usualTrash
	if r := own(snapRowOf(it, "")); r.Heavy || r.Msg != "m@x" || r.Usual != usualTrash {
		t.Errorf("a row its own message decided: %+v", r)
	} else {
		rows = append(rows, r)
	}
	doc := func(rows []snapRow) []byte {
		b, err := json.Marshal(snapshotDoc{Version: 1, Accounts: []string{"personal"}, Failed: []string{}, Sections: rows[0].Attn != "", Rows: rows, Fold: []snapFold{}})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	// A row as it would be without the rule.
	bare := rows[0]
	bare.Heavy, bare.Msg, bare.IDs, bare.Rest = false, "r@x", []string{"m@x"}, []string{"r@x"}
	// And one with a control character in an id.
	ctl := plain[0]
	ctl.Heavy, ctl.IDs = false, []string{"m\x01@x"}
	// And the decided row with no usual.
	blank := rows[len(rows)-1]
	blank.Usual = ""
	got := shellTakes(t, [][]byte{doc(rows), doc([]snapRow{bare}), doc(plain), doc([]snapRow{ctl}), doc([]snapRow{blank})})
	if want := []string{"6 rows 0 failed 5 heavy", "refused", "7 rows 0 failed 7 heavy", "refused", "refused"}; !slices.Equal(got, want) {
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
	b, _ := getSnapshot(t, s)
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

// The copy's database is pneu-local, version 1, one store, meta, opened
// in one place, and it holds three keys: copy, erase and reset. Nothing
// else of the phone's storage is named (TestWorkerPairsAgree).
func TestShellListStore(t *testing.T) {
	t.Parallel()
	raw, err := webStatic("shell-list.js")
	if err != nil {
		t.Fatal(err)
	}
	code := stripComments(string(raw))
	for want, n := range map[string]int{"indexedDB.open('pneu-local', 1)": 1, "indexedDB": 1, "createObjectStore('meta')": 1, "createObjectStore": 1,
		"d.transaction('meta', mode)": 1, ".transaction(": 1, "deleteObjectStore": 0, "objectStore('meta')": 1, ".objectStore(": 1} {
		if got := strings.Count(code, want); got != n {
			t.Errorf("shell-list.js says %q %d times, want %d", want, got, n)
		}
	}
	keys := map[string]bool{}
	reads := regexp.MustCompile(`st\.(get|delete)\('([a-z]+)'\)`).FindAllStringSubmatch(code, -1)
	puts := regexp.MustCompile(`st\.put\([^\n]*, '([a-z]+)'\);`).FindAllStringSubmatch(code, -1)
	for _, m := range reads {
		keys[m[2]] = true
	}
	for _, m := range puts {
		keys[m[1]] = true
	}
	calls := strings.Count(code, ".get(") + strings.Count(code, ".delete(") + strings.Count(code, ".put(")
	if calls != len(reads)+len(puts) || len(reads) == 0 || len(puts) == 0 {
		t.Errorf("shell-list.js makes %d store calls, %d of them on a literal key", calls, len(reads)+len(puts))
	}
	if got := slices.Sorted(maps.Keys(keys)); !slices.Equal(got, []string{"copy", "erase", "reset"}) {
		t.Errorf("shell-list.js's store keys %q", got)
	}
	for _, other := range []string{".clear(", ".add(", "getAll", "openCursor", "openKeyCursor", "createIndex", ".count("} {
		if strings.Contains(code, other) {
			t.Errorf("shell-list.js says %q", other)
		}
	}
}

// The hostile corpus draws the shell's list on a page of its own
// (testdata/hostile/shell-list-page.html), which copies the shell's
// icons: the copy is the template the shell document serves, or the
// corpus would pass on icons the shell no longer has.
func TestShellListCorpusIcons(t *testing.T) {
	t.Parallel()
	sh, err := embeddedShell()
	if err != nil {
		t.Fatal(err)
	}
	corpus, err := os.ReadFile(filepath.Join("..", "..", "testdata", "hostile", "shell-list-page.html"))
	if err != nil {
		t.Fatal(err)
	}
	icons := func(name string, doc []byte) string {
		_, rest, ok := strings.Cut(string(doc), `<template id="icons">`)
		body, _, end := strings.Cut(rest, `</template>`)
		if !ok || !end {
			t.Fatalf("%s has no icons template", name)
		}
		return strings.Join(strings.Fields(strings.ReplaceAll(body, "><", "> <")), " ")
	}
	if got, want := icons("the corpus page", corpus), icons("the shell", sh.page); got != want {
		t.Errorf("the corpus page's icons aren't the shell's:\n%s\nwant\n%s", got, want)
	}
}

// The shell's page transitions are app.css's phone ones, rule for rule:
// either page may be the one that slides.
func TestShellTransitions(t *testing.T) {
	t.Parallel()
	read := func(name string) string {
		b, err := webStatic(name)
		if err != nil {
			t.Fatal(err)
		}
		return regexp.MustCompile(`(?s)/\*.*?\*/\s*`).ReplaceAllString(string(b), "")
	}
	app, shell := read("app.css"), read("shell.css")
	rules := regexp.MustCompile(`(?m)^(:root\[data-phone\][^{}]*::view-transition[^{}]*\{[^{}]*\}|@keyframes page-[a-z]+ \{.*\}|@view-transition \{.*\}|:root \{ view-transition-name: none; \})$`)
	want, got := rules.FindAllString(app, -1), rules.FindAllString(shell, -1)
	if len(want) != 36 || !slices.Equal(got, want) {
		t.Errorf("shell.css's transitions\n%s\napp.css's (%d)\n%s", strings.Join(got, "\n"), len(want), strings.Join(want, "\n"))
	}
	if !strings.Contains(shell, "@media (prefers-reduced-motion: reduce) { @view-transition { navigation: none; } }\n") {
		t.Error("shell.css slides under Reduce Motion")
	}
	for _, n := range regexp.MustCompile(`view-transition-name: ([a-z]+)`).FindAllStringSubmatch(shell, -1) {
		for _, part := range []string{"old", "new"} {
			if n[1] != "none" && n[1] != "page" && !strings.Contains(app, ":root[data-phone]::view-transition-"+part+"("+n[1]+")") {
				t.Errorf("shell.css names %s, and app.css says nothing of its %s picture", n[1], part)
			}
		}
	}
	// Each surface is named for itself, once: two elements with one name
	// abort the transition, and glass under a named ancestor has only that
	// to blur. The capsule is views on both, whichever page draws it.
	names := func(name, css string) map[string]string {
		got := map[string]string{}
		for _, r := range regexp.MustCompile(`([^{}]*)\{([^{}]*)\}`).FindAllStringSubmatch(css, -1) {
			for _, n := range regexp.MustCompile(`view-transition-name: ([a-z-]+);`).FindAllStringSubmatch(r[2], -1) {
				sel := strings.TrimSpace(r[1])
				if _, dup := got[sel]; dup {
					t.Errorf("%s names %s twice", name, sel)
				}
				got[sel] = n[1]
			}
		}
		seen := map[string]string{}
		for sel, n := range got {
			if was, dup := seen[n]; dup && n != "none" {
				t.Errorf("%s gives %s to %s and %s", name, n, was, sel)
			}
			seen[n] = sel
		}
		return got
	}
	wantShell := map[string]string{":root": "none", ":root[data-phone] main": "page", ":root[data-phone] #nav": "bar", ":root[data-phone] #to-find": "strip",
		":root[data-phone] #piles": "views", ":root[data-phone] #to-compose": "compose", ":root[data-phone] #status": "toast",
		":root[data-phone][data-switch] main > h1": "title", ":root[data-phone][data-switch=mark] .empty-mark,\n:root[data-phone] #moving": "mark"}
	wantApp := map[string]string{":root": "none", "#tube .cap": "tube-cap", ":root.reply-hold #panes": "reply-panes", ":root[data-phone] body:not(.split) #page,\n:root[data-phone] body:not(:has(#page)) #panes > main:only-of-type": "page",
		":root[data-phone] :is(#bar, #nav)": "bar", ":root[data-phone] :is(#strip, #to-find)": "strip", ":root[data-phone] #status": "toast", ":root[data-phone] #to-compose": "compose", ":root[data-phone] #piles": "views",
		":root[data-phone][data-switch] #head > h1": "title", ":root[data-phone][data-switch=mark] .empty-mark,\n:root[data-phone] #moving": "mark"}
	if got := names("shell.css", shell); !maps.Equal(got, wantShell) {
		t.Errorf("shell.css names %v, want %v", got, wantShell)
	}
	if got := names("app.css", app); !maps.Equal(got, wantApp) {
		t.Errorf("app.css names %v, want %v", got, wantApp)
	}
}

// TestShellControls: the floating controls' ground is the tokens' glass,
// which phone-tokens.css makes solid under Reduce Transparency and
// Increase Contrast, and nothing overrides by force. phone-sheets.css has
// them for the shell and the online lists both; shell.css and app.css add
// no ground.
func TestShellControls(t *testing.T) {
	t.Parallel()
	read := func(name string) string {
		b, err := webStatic(name)
		if err != nil {
			t.Fatal(err)
		}
		return regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(b), "")
	}
	css := read("phone-sheets.css")
	glass := "  background: var(--glass);\n  -webkit-backdrop-filter: var(--blur);\n  backdrop-filter: var(--blur);\n"
	// The capsule (docs/inbox.md, 6) is one surface: its glass is the
	// round buttons' rule, and its two halves have no ground of their own
	// (background: none, in their one rule and nowhere else). No later
	// rule touches a control's ground.
	var grounds, sels []string
	for _, r := range regexp.MustCompile(`([^{}]*#(?:controls|piles|to-views|to-later|to-home|later-n|to-find|to-compose)\b[^{}]*)\{([^{}]*)\}`).FindAllStringSubmatch(css+read("shell.css")+read("app.css"), -1) {
		if strings.Contains(r[1], "::after") {
			continue // the page fading out under them
		}
		sel, body := strings.TrimSpace(r[1]), r[2]
		if sel == "body[data-phone] #piles > :is(button, a)" && strings.Count(body, "  background: none;\n") == 1 {
			body = strings.Replace(body, "  background: none;\n", "", 1)
		}
		if strings.Contains(body, "background") || strings.Contains(body, "backdrop-filter") || strings.Contains(body, "box-shadow") {
			grounds = append(grounds, r[2])
			sels = append(sels, sel)
		}
	}
	if len(grounds) != 1 || !strings.Contains(grounds[0], glass) || !strings.Contains(grounds[0], "  box-shadow: var(--float-shadow);\n") || strings.Contains(css, "!important") {
		t.Errorf("the controls' ground: %q", grounds)
	}
	if !slices.Equal(sels, []string{"body[data-phone] #controls > :is(#piles, button)"}) {
		t.Errorf("the glass is on %q", sels)
	}
	// The row's question (its container query) is asked in
	// --control's own number: a query can't read a property.
	if !strings.Contains(css, "--control: 48px;") || !strings.Contains(css, "@container controls (width < 48px) {") {
		t.Error("the row's container query and --control disagree")
	}
}

// TestPhoneListStrip: Inbox's first heading and the sweep's strip on
// Later and Noise are one height with one hairline, and Now's rows are
// any row's, so a switch between the three moves no first row
// (docs/phone-native.md "Ruled", 2026-12-31).
func TestPhoneListStrip(t *testing.T) {
	t.Parallel()
	var css string
	for _, name := range []string{"app.css", "phone-sheets.css", "shell.css"} {
		b, err := webStatic(name)
		if err != nil {
			t.Fatal(err)
		}
		css += regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(b), "")
	}
	strips := map[string]int{"body[data-phone] main li.sec:first-child": 0, "body[data-phone] main.list > .sweep": 0}
	for _, r := range regexp.MustCompile(`([^{}]*)\{([^{}]*)\}`).FindAllStringSubmatch(css, -1) {
		sel := strings.TrimSpace(r[1])
		if _, ok := strips[sel]; ok {
			strips[sel]++
			for _, want := range []string{"box-sizing: border-box;", "min-height: var(--lead);", "padding: 0 16px;", "border-bottom: 0.5px solid var(--sep);"} {
				if !strings.Contains(r[2], want) {
					t.Errorf("%s lacks %s", sel, want)
				}
			}
		}
		if strings.HasPrefix(sel, "body[data-phone]") && regexp.MustCompile(`\.row[^ ]*\[data-(?:attn|sec)`).MatchString(sel) {
			t.Errorf("a row drawn by its section: %s", sel)
		}
	}
	for sel, n := range strips {
		if n != 1 {
			t.Errorf("%d rules for %s", n, sel)
		}
	}
	// As Now's last row goes, Today takes the strip's shape: what is drawn
	// next has it first, and must find it where it is.
	rise := regexp.MustCompile(`(?m)^body\[data-phone\] main ol:not\(:has\(> li\[data-attn=now\]:not\(\.leaving, \.removing, \[data-leaving\]\)\)\) > li\.sec\[data-sec=today\] \{ ([^}]*) \}`).FindStringSubmatch(css)
	if want := "min-height: var(--lead); padding: 0 16px; border-bottom: 0.5px solid var(--sep);"; rise == nil || rise[1] != want {
		t.Errorf("Today rising into the strip: %q, want %q", rise, want)
	}
	// The sweep's button is drawn as the heading it stands in for.
	for _, want := range []struct{ sel, decls string }{
		{"body[data-phone] main li.sec", "gap: 7px; font-size: var(--t-title3); line-height: var(--lh-title3); font-weight: 700;"},
		{"body[data-phone] .sweep-all", "gap: 7px; font-size: var(--t-title3); line-height: var(--lh-title3); font-weight: 700; background: none;"},
		{"body[data-phone] main li.sec .ico", "position: relative; top: -1px; width: 19px; height: 19px;"},
		{"body[data-phone] .sweep-all .ico", "position: relative; top: -1px; width: 19px; height: 19px;"},
	} {
		m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(want.sel) + ` \{([^}]*)\}`).FindStringSubmatch(css)
		if m == nil {
			t.Errorf("no rule for %s", want.sel)
			continue
		}
		for _, d := range strings.SplitAfter(want.decls, ";") {
			if !strings.Contains(m[1], strings.TrimSpace(d)) {
				t.Errorf("%s lacks %s", want.sel, d)
			}
		}
	}
}

// TestShellGestures: what shell.css, and phone-sheets.css for the online
// lists too, have the swipe and the pull stand on.
// The navigation row, with the mark a pull draws, hidden in the document
// (TestPhoneShell), shows only on an admitted launch; a row leaves the browser the way up and down
// alone; and what a swipe bares takes no touch.
func TestShellGestures(t *testing.T) {
	t.Parallel()
	var css string
	for _, name := range []string{"phone-sheets.css", "shell.css"} {
		b, err := webStatic(name)
		if err != nil {
			t.Fatal(err)
		}
		css += regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(b), "")
	}
	var shown, ways []string
	for _, r := range regexp.MustCompile(`([^{}]*)\{([^{}]*)\}`).FindAllStringSubmatch(css, -1) {
		sel := strings.TrimSpace(r[1])
		if regexp.MustCompile(`#nav(?:-mark)?(?:[^ ]*)$|#nav\)\[hidden\]$`).MatchString(sel) && strings.Contains(r[2], "display") {
			shown = append(shown, sel+" {"+r[2]+"}")
		}
		if strings.Contains(sel, "li.row") && strings.Contains(r[2], "touch-action") {
			ways = append(ways, sel+" "+regexp.MustCompile(`touch-action: [^;]*;`).FindString(r[2]))
		}
	}
	if !slices.Equal(shown, []string{"html[data-admitted] :is(main, #controls, #nav)[hidden] { display: block; }"}) {
		t.Errorf("what shows the navigation row: %q", shown)
	}
	if !slices.Equal(ways, []string{"body[data-phone] li.row touch-action: pan-y;"}) {
		t.Errorf("the rows' touch-action: %q", ways)
	}
	if !regexp.MustCompile(`body\[data-phone\] li\.row > \.ground \{[^}]*pointer-events: none; \}`).MatchString(css) {
		t.Error("the ground takes a touch")
	}
}
