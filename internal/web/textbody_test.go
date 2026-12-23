package web

import (
	"html"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jmckible/pneu/internal/notmuch"
)

func TestRenderTextEscaping(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{`<script>alert(1)</script> & "q" 'a'`, "&lt;script&gt;alert(1)&lt;/script&gt; &amp; &#34;q&#34; &#39;a&#39;\n"},
		{`</pre><img src=x onerror=alert(1)>`, "&lt;/pre&gt;&lt;img src=x onerror=alert(1)&gt;\n"},
		{"<blockquote class=\"q\">", "&lt;blockquote class=&#34;q&#34;&gt;\n"},
		{"", ""},
		{"a\r\nb\r\n", "a\nb\n"},
	}
	for _, c := range cases {
		if got := string(RenderText(c.in, false, false)); got != c.want {
			t.Errorf("%q:\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestRenderTextLinks(t *testing.T) {
	t.Parallel()
	a := func(u string) string { return `<a href="` + u + `" target="_blank" rel="noopener">` + u + `</a>` }
	cases := []struct{ in, want string }{
		{"see https://example.com/x.", "see " + a("https://example.com/x") + ".\n"},
		{"(http://example.com/a_(b))", "(" + a("http://example.com/a_(b)") + ")\n"},
		{"q https://e.com/?a=1&b=<2>", "q " + a("https://e.com/?a=1&amp;b=") + "&lt;2&gt;\n"},
		{`x https://e.com/"onmouseover="alert(1)`, "x " + a("https://e.com/") + "&#34;onmouseover=&#34;alert(1)\n"},
		{"javascript:alert(1) and ftp://x", "javascript:alert(1) and ftp://x\n"},
		{"bare https:// alone", "bare https:// alone\n"},
		{"HTTPS://E.COM, then", a("HTTPS://E.COM") + ", then\n"},
		{"xhttps://e.com/x", "xhttps://e.com/x\n"},
		{"'https://e.com/x' and https://e.com/it's", "&#39;" + a("https://e.com/x") + "&#39; and " + a("https://e.com/it&#39;s") + "\n"},
		{"\u201chttps://e.com/x\u201d", "\u201c" + a("https://e.com/x") + "\u201d\n"},
		{"https://e.com/x\u2026", a("https://e.com/x") + "\u2026\n"},
		// Brackets go in only in balanced pairs, three deep at most.
		{"https://e.com/{x} https://e.com/[x]", a("https://e.com/{x}") + " " + a("https://e.com/[x]") + "\n"},
		{"https://e.com/a(b https://e.com/a)b", a("https://e.com/a") + "(b " + a("https://e.com/a") + ")b\n"},
		{"https://e.com/(((a)))", a("https://e.com/(((a)))") + "\n"},
		{"https://e.com/((((a))))", a("https://e.com/") + "((((a))))\n"},
		// Only RFC 3987's characters: no |, ^, \\ or invalid UTF-8.
		{"https://e.com/a|b", a("https://e.com/a") + "|b\n"},
		{"https://e.com/a^b", a("https://e.com/a") + "^b\n"},
		{"https://e.com/a\\b", a("https://e.com/a") + "\\b\n"},
		{"https://e.com/a\xffb", a("https://e.com/a") + "\xffb\n"},
		{"https://e.com/\u00fcber", a("https://e.com/\u00fcber") + "\n"},
		{"https://\u00a0", "https://\u00a0\n"},
	}
	// Unicode's white space ends a URL, not only ASCII's.
	for _, r := range []rune{0x85, 0xa0, 0x2000, 0x200b, 0x2028, 0x202f, 0x3000, 0xfeff} {
		in := "https://e.com/x" + string(r) + "y"
		cases = append(cases, struct{ in, want string }{in, a("https://e.com/x") + string(r) + "y\n"})
	}
	for _, c := range cases {
		if got := string(RenderText(c.in, false, false)); got != c.want {
			t.Errorf("%q:\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestRenderTextQuotes(t *testing.T) {
	t.Parallel()
	in := "Top\n> one\n> > two <b>\n>> two again\n> back\nend\n"
	want := "Top\n" +
		`<blockquote class="q">one` + "\n" +
		`<blockquote class="q">two &lt;b&gt;` + "\n" + "two again\n" + `</blockquote>` +
		"back\n" + `</blockquote>` +
		"end\n"
	if got := string(RenderText(in, false, false)); got != want {
		t.Errorf("\n got %q\nwant %q", got, want)
	}
	// Unclosed quote at the end still balances.
	if got := string(RenderText(">> deep", false, false)); got != `<blockquote class="q"><blockquote class="q">deep`+"\n</blockquote></blockquote>" {
		t.Errorf("%q", got)
	}
	// Leading spaces before '>' are not a quote.
	if got := string(RenderText("  > code", false, false)); got != "  &gt; code\n" {
		t.Errorf("%q", got)
	}
}

func TestRenderTextFlowed(t *testing.T) {
	t.Parallel()
	in := "This is a soft \nwrapped line.\n>quoted soft \n>continues\n>> deeper\n-- \nsig \nline\n \nx"
	want := "This is a soft wrapped line.\n" +
		`<blockquote class="q">quoted soft continues` + "\n" +
		`<blockquote class="q">deeper` + "\n" + `</blockquote></blockquote>` +
		"-- \nsig line\n" + "\nx\n"
	// A lone " " is space-stuffing around an empty line, not a soft break.
	if got := string(RenderText(in, true, false)); got != want {
		t.Errorf("\n got %q\nwant %q", got, want)
	}
	// delsp=yes removes the space at the soft break.
	if got := string(RenderText("Zusammen \ngeschrieben", true, true)); got != "Zusammengeschrieben\n" {
		t.Errorf("delsp: %q", got)
	}
	// A soft line followed by a different quote depth doesn't join.
	if got := string(RenderText("a \n>b", true, false)); got != "a \n"+`<blockquote class="q">b`+"\n</blockquote>" {
		t.Errorf("depth change: %q", got)
	}
}

func TestMatchedIDs(t *testing.T) {
	t.Parallel()
	s := func(v string) *string { return &v }
	cases := []struct {
		in   *string
		want []string
	}{
		{nil, nil},
		{s("id:a@b"), []string{"a@b"}},
		{s("id:a@b id:c/d@e"), []string{"a@b", "c/d@e"}},
		{s(`id:"we""ird (x)@y" id:plain@z`), []string{`we"ird (x)@y`, "plain@z"}},
		{s(`thread:0001`), nil},
		{s(`id:"unterminated`), nil},
	}
	for _, c := range cases {
		if got := matchedIDs(c.in); !slices.Equal(got, c.want) {
			t.Errorf("%v: %q", c.in, got)
		}
	}
}

func TestGmailURL(t *testing.T) {
	t.Parallel()
	got := gmailURL("robin@hale.example", []string{"/mail/personal/gmail/mail/cur/19c8698f3401dced:2,S"})
	if got != "https://mail.google.com/mail/?authuser=robin%40hale.example#all/19c8698f3401dced" {
		t.Error(got)
	}
	// Not a lieer filename: no link rather than a wrong one.
	if got := gmailURL("x@y", []string{"/mail/cur/1700000000.M1P2.host:2,S"}); got != "" {
		t.Error(got)
	}
	if got := gmailURL("x@y", nil); got != "" {
		t.Error(got)
	}
}

func TestAnalyzeMultipartText(t *testing.T) {
	t.Parallel()
	// mixed(text/plain body, inline text/plain footer, image without cid) -> footer folded, image attached.
	m := &notmuch.Message{Body: []notmuch.Part{{
		ID: 1, ContentType: "multipart/mixed", Children: []notmuch.Part{
			{ID: 2, ContentType: "text/plain", Content: "body", HasContent: true},
			{ID: 3, ContentType: "text/plain", Content: "footer <x>", HasContent: true},
			{ID: 4, ContentType: "image/png", ContentID: "unused@x"},
		},
	}}}
	a := analyze(m)
	if a.Kind != "text" || string(a.Text) != "body\n\nfooter &lt;x&gt;\n" {
		t.Errorf("text %q", a.Text)
	}
	if len(a.Attachments) != 1 || a.Attachments[0] != (attachment{4, "part-4.png", "image/png"}) {
		t.Errorf("attachments %v", a.Attachments)
	}
	// alternative(plain, related(html, cid image)) -> html body, referenced image hidden.
	m = &notmuch.Message{Body: []notmuch.Part{{
		ID: 1, ContentType: "multipart/alternative", Children: []notmuch.Part{
			{ID: 2, ContentType: "text/plain", Content: "plain", HasContent: true},
			{ID: 3, ContentType: "multipart/related", Children: []notmuch.Part{
				{ID: 4, ContentType: "text/html", Content: `<img src="CID:Logo@x">`, HasContent: true},
				{ID: 5, ContentType: "image/png", ContentID: "logo@x", Filename: "logo.png"},
			}},
		},
	}}}
	a = analyze(m)
	if a.Kind != "html" || a.Body.ID != 4 || len(a.Attachments) != 0 {
		t.Errorf("html analysis %+v", a)
	}
}

func TestRenderTextFold(t *testing.T) {
	t.Parallel()
	const open = `<details class="qfold"><summary title="Show quoted text">···</summary>`
	cases := []struct {
		name, in, want string
	}{
		{"trailing quote with attribution",
			"Sounds good.\n\nOn Tue, Oct 7, 2026 at 3:00 PM Ann <a@x.example> wrote:\n> Lunch?\n>\n> Ann\n\n",
			"Sounds good.\n" + open + "\nOn Tue, Oct 7, 2026 at 3:00 PM Ann &lt;a@x.example&gt; wrote:\n" +
				`<blockquote class="q">Lunch?` + "\n\nAnn\n</blockquote>\n</details>"},
		{"wrapped attribution",
			"Yes.\nOn Tue, Oct 7, 2026 at 3:00 PM Ann <\na@x.example> wrote:\n> Lunch?\n",
			"Yes.\n" + open + "On Tue, Oct 7, 2026 at 3:00 PM Ann &lt;\na@x.example&gt; wrote:\n" +
				`<blockquote class="q">Lunch?` + "\n</blockquote></details>"},
		{"no attribution, nested",
			"Yes.\n> > deep\n> top\n",
			"Yes.\n" + open + `<blockquote class="q"><blockquote class="q">deep` + "\n</blockquote>top\n</blockquote></details>"},
		{"outlook copy",
			"Fine by me.\n\n-----Original Message-----\nFrom: Ann <a@x.example>\nSent: Tuesday\nSubject: RE: lunch\n\nLunch?\n",
			"Fine by me.\n" + open + "\n-----Original Message-----\nFrom: Ann &lt;a@x.example&gt;\nSent: Tuesday\nSubject: RE: lunch\n\nLunch?\n</details>"},
		{"outlook web copy",
			"Fine.\n________________________________\nFrom: Ann\nSent: Tuesday\n> x\n",
			"Fine.\n" + open + "________________________________\nFrom: Ann\nSent: Tuesday\n" + `<blockquote class="q">x` + "\n</blockquote></details>"},
		{"own colon line stays out",
			"Hi.\nHere is the list:\n> a\n> b\n",
			"Hi.\nHere is the list:\n" + open + `<blockquote class="q">a` + "\nb\n</blockquote></details>"},
		{"inline reply stays",
			"> Lunch?\nYes.\n> Where?\nThere.\n",
			`<blockquote class="q">Lunch?` + "\n</blockquote>Yes.\n" + `<blockquote class="q">Where?` + "\n</blockquote>There.\n"},
		{"all quote stays",
			"On Tue Ann wrote:\n> Lunch?\n",
			"On Tue Ann wrote:\n" + `<blockquote class="q">Lunch?` + "\n</blockquote>"},
		{"forward stays",
			"FYI\n\n---------- Forwarded message ---------\nFrom: Ann\nDate: Tue\nSubject: lunch\n> x\n",
			"FYI\n\n---------- Forwarded message ---------\nFrom: Ann\nDate: Tue\nSubject: lunch\n" + `<blockquote class="q">x` + "\n</blockquote>"},
		{"outlook forward stays",
			"FYI\n-----Original Message-----\nFrom: Ann\nSent: Tue\nSubject: FW: lunch\nbody\n",
			"FYI\n-----Original Message-----\nFrom: Ann\nSent: Tue\nSubject: FW: lunch\nbody\n"},
		{"apple forward stays",
			"FYI\nBegin forwarded message:\n> From: Ann\n",
			"FYI\nBegin forwarded message:\n" + `<blockquote class="q">From: Ann` + "\n</blockquote>"},
	}
	for _, c := range cases {
		if got := string(renderText(c.in, false, false, true, false)); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
	// Without fold, nothing changes.
	in := cases[0].in
	if got, want := string(renderText(in, false, false, false, false)), string(RenderText(in, false, false)); got != want || strings.Contains(got, "details") {
		t.Errorf("unfolded: %q", got)
	}
}

// wrapAt hard-wraps s greedily at column w characters, as a mail client
// does.
func wrapAt(s string, w int) string {
	var b strings.Builder
	n := 0
	for i, word := range strings.Fields(s) {
		if i > 0 && n+1+utf8.RuneCountInString(word) > w {
			b.WriteByte('\n')
			n = 0
		} else if i > 0 {
			b.WriteByte(' ')
			n++
		}
		b.WriteString(word)
		n += utf8.RuneCountInString(word)
	}
	return b.String()
}

const (
	lodgePara   = "The lodge has room for twelve people across six cabins, and the main hall seats everyone for dinner. Breakfast is served from seven until nine each morning, and the kitchen can handle most dietary needs given a week's notice."
	weatherPara = "If the weather turns, we will call three days ahead and you can pick new dates or take the full refund, whichever suits the group better."
)

// The phone's unwrapping (docs/phone-native.md, "Unwrapping plain text"):
// a body hard-wrapped at a column is joined back into paragraphs, and every
// shape a reader set line by line stays exactly as it came.
func TestRenderTextUnwrap(t *testing.T) {
	t.Parallel()
	lodge, weather := wrapAt(lodgePara, 72), wrapAt(weatherPara, 72)
	if !strings.Contains(lodge, "\n") || !strings.Contains(weather, "\n") {
		t.Fatal("the fixtures aren't wrapped")
	}
	joined := []struct{ name, in, want string }{
		{"two paragraphs", lodge + "\n\n" + weather + "\n", lodgePara + "\n\n" + weatherPara + "\n"},
		{"wrapped at 64", wrapAt(lodgePara, 64) + "\n", lodgePara + "\n"},
		{"trailing spaces trimmed at the join", strings.ReplaceAll(weather, "\n", "  \n"), weatherPara},
		{"a line past 80 doesn't set the column", lodge + "\n\n" + strings.Repeat("long ", 17), lodgePara + "\n\n" + strings.Repeat("long ", 17)},
		{"characters, not bytes", wrapAt("Größe überall: "+lodgePara, 72), "Größe überall: " + lodgePara},
		{"quote around it stays", "> " + strings.ReplaceAll(lodge, "\n", "\n> ") + "\n" + weather,
			string(RenderText("> "+strings.ReplaceAll(lodge, "\n", "\n> "), false, false)) + weatherPara + "\n"},
	}
	for _, c := range joined {
		want := c.want
		if !strings.Contains(want, "<blockquote") {
			want = string(RenderText(c.want, false, false))
		}
		if got := string(renderText(c.in, false, false, false, true)); got != want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, want)
		}
	}
	// A link too long to fit after the words before it, on its own line in
	// the middle of a paragraph.
	const link = "https://larchlodge.example/contracts/2026/november-offsite/sign?ref=kai"
	urlOwn := wrapAt("The contract is ready to sign whenever you are: "+link+" and "+weatherPara, 72)
	if !strings.Contains(urlOwn, "\n"+link+"\n") {
		t.Fatalf("the link isn't on its own line: %q", urlOwn)
	}
	// Each of these follows a paragraph that does join, so the column is
	// set; the shape itself keeps its lines.
	kept := []struct{ name, in string }{
		{"postal address", "Larch Lodge\n1200 Old Mill Road, Suite 4\nSpringfield, OR 97477\nUnited States"},
		{"list with markers", "- boots for the trail walk on Saturday morning before we eat\n- a warm coat\n* gloves\n+ a hat\n• a torch\n1. first\n2) second"},
		{"list without markers", "Bring:\nboots\na warm coat\ngloves and a hat"},
		{"verse", "The woods are lovely, dark and deep,\nBut I have promises to keep,\nAnd miles to go before I sleep."},
		{"flush-left code", "func main() {\nfmt.Println(\"hello, world, from a much longer line of code here\")\n}"},
		{"single-spaced table", "Name Qty Price\nBoots 2 120.00\nCoat 1 240.00"},
		{"sign-off after a full line", strings.Replace(lodge, "\n", "\n", -1) + "\nThanks,\nKai"},
		{"one short line in the middle", "The lodge has room for twelve people across six cabins, and the main\nhall.\nBreakfast is served from seven until nine each morning, and the kitchen\ncan handle most dietary needs given a week's notice."},
		{"a URL's line and the lines around it", urlOwn},
		{"a URL inside a line", wrapAt("The contract is ready to sign whenever you are at https://larchlodge.example/c and the deposit is due on the first.", 72)},
		{"the words above a bare link", wrapAt("Confirm the booking with the button below so we can hold the cabins for your group through the weekend.", 72) +
			"\n\nhttps://larchlodge.example/confirm?b=1104"},
		{"indented", "  " + strings.ReplaceAll(lodge, "\n", "\n  ")},
		{"a paragraph indent", " " + strings.TrimPrefix(wrapAt("x"+lodgePara, 72), "x")},
		{"a wrapped list item", wrapAt("- "+weatherPara, 72) + "\n\n" + wrapAt("12) "+weatherPara, 72) + "\n\n" + wrapAt("• "+weatherPara, 72)},
		{"a short line before a long word", "Owen's notes are attached:\nlarch-lodge-accessibility-and-wheelchair-access-review-2026.pdf is the one"},
		{"two spaces inside", strings.Replace(lodge, " ", "  ", 1)},
		{"a tab inside", strings.Replace(lodge, " ", "\t", 1)},
		{"a rule", strings.Repeat("=", 72) + "\n" + weather},
		{"quoted", "> " + strings.ReplaceAll(lodge, "\n", "\n> ")},
		{"signature", "-- \n" + lodge + "\n\n" + weather},
		{"signature without its space", "--\n" + lodge},
	}
	for _, c := range kept {
		in := weather + "\n\n" + c.in + "\n"
		want := string(RenderText(weatherPara+"\n\n"+c.in+"\n", false, false))
		if got := string(renderText(in, false, false, false, true)); got != want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, want)
		}
	}
	// A column under 60 unwraps nothing (a line past 80 doesn't set it);
	// nor does a flowed body.
	for _, in := range []string{
		wrapAt(lodgePara, 58) + "\n\n" + wrapAt(weatherPara, 58),
		wrapAt(lodgePara, 50) + "\n\n" + strings.Repeat("long ", 17),
	} {
		if got, want := string(renderText(in, false, false, false, true)), string(RenderText(in, false, false)); got != want {
			t.Errorf("narrow:\n got %q\nwant %q", got, want)
		}
	}
	flowed := strings.ReplaceAll(lodge, "\n", " \n") + "\n\n" + weather
	if got, want := string(renderText(flowed, true, false, false, true)), string(RenderText(flowed, true, false)); got != want {
		t.Errorf("flowed:\n got %q\nwant %q", got, want)
	}
	// Without the option every body is as RenderText renders it.
	for _, c := range append(kept, struct{ name, in string }{"joinable", lodge + "\n\n" + weather}) {
		if got, want := string(renderText(c.in, false, false, false, false)), string(RenderText(c.in, false, false)); got != want {
			t.Errorf("%s, option off:\n got %q\nwant %q", c.name, got, want)
		}
	}
}

// Unwrapped text reaches the page only through linkify's escaping.
func TestRenderTextUnwrapEscaping(t *testing.T) {
	t.Parallel()
	para := `The <script>alert(1)</script> tag & its friends, "quoted" and 'single', should never close an attribute or open an element in the page, whatever the line.`
	in := wrapAt(para, 70)
	if !strings.Contains(in, "\n") {
		t.Fatal("not wrapped")
	}
	got := string(renderText(in, false, false, false, true))
	want := html.EscapeString(para) + "\n"
	if got != want || strings.ContainsAny(got, `<>"'`) {
		t.Errorf("\n got %q\nwant %q", got, want)
	}
}

// The fold is found on the lines as they came: with the option on it
// starts at the same logical line, only what is above it is unwrapped,
// and nothing from it on is joined.
func TestRenderTextUnwrapFold(t *testing.T) {
	t.Parallel()
	const open = `<details class="qfold"><summary title="Show quoted text">···</summary>`
	lodge, weather := wrapAt(lodgePara, 72), wrapAt(weatherPara, 72)
	for _, c := range []struct{ name, in, before, after string }{
		{"attribution", weather + "\n\nOn Wed, 07 Oct 2026 11:53:00 -0700, Owen Pryce wrote:\n> " + strings.ReplaceAll(lodge, "\n", "\n> ") + "\n",
			weatherPara + "\n", "\nOn Wed, 07 Oct 2026 11:53:00 -0700, Owen Pryce wrote:\n"},
		{"outlook copy", weather + "\n\n-----Original Message-----\nFrom: Owen Pryce\nSent: Wednesday\n\n" + lodge + "\n",
			weatherPara + "\n", "\n-----Original Message-----\nFrom: Owen Pryce\nSent: Wednesday\n\n" + html.EscapeString(lodge) + "\n</details>"},
		{"attribution under a full line", weather + "\nOn Wed, 07 Oct 2026 11:53:00 -0700, Owen Pryce wrote:\n> " + strings.ReplaceAll(lodge, "\n", "\n> ") + "\n",
			weatherPara + "\n", "On Wed, 07 Oct 2026 11:53:00 -0700, Owen Pryce wrote:\n"},
	} {
		on, off := string(renderText(c.in, false, false, true, true)), string(renderText(c.in, false, false, true, false))
		bOn, aOn, ok1 := strings.Cut(on, open)
		_, aOff, ok2 := strings.Cut(off, open)
		if !ok1 || !ok2 {
			t.Fatalf("%s: no fold:\n%q\n%q", c.name, on, off)
		}
		first := func(s string) string { l, _, _ := strings.Cut(strings.TrimLeft(s, "\n"), "\n"); return l }
		if first(aOn) != first(aOff) || !strings.HasPrefix(aOn, "\n") != !strings.HasPrefix(aOff, "\n") {
			t.Errorf("%s: the fold moved:\n on %q\noff %q", c.name, aOn, aOff)
		}
		if bOn != html.EscapeString(c.before) || !strings.HasPrefix(aOn, c.after) {
			t.Errorf("%s:\n got %q | %q\nwant %q | %q…", c.name, bOn, aOn, c.before, c.after)
		}
	}
}

// Only a message's own top-level text body known not to be flowed
// unwraps: an inline text part, a forwarded message's text, a multipart
// message's body (its format unknown) and a flowed body don't.
func TestAnalyzeUnwrap(t *testing.T) {
	t.Parallel()
	lodge, weather := wrapAt(lodgePara, 72), wrapAt(weatherPara, 72)
	// file is a message file whose header is a From: field and then h.
	file := func(h string) []string {
		p := filepath.Join(t.TempDir(), "m")
		h = "From: a@x.example\n" + h
		if err := os.WriteFile(p, []byte(h+"\n"+lodge+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return []string{p}
	}
	single := func(files []string) *notmuch.Message {
		return &notmuch.Message{Filename: files, Body: []notmuch.Part{{ID: 1, ContentType: "text/plain", Content: lodge + "\n", HasContent: true}}}
	}
	plain := string(RenderText(lodge+"\n", false, false))
	for _, c := range []struct {
		name string
		m    *notmuch.Message
		want string
	}{
		{"known plain", single(file("Content-Type: text/plain; charset=utf-8\n")), string(RenderText(lodgePara+"\n", false, false))},
		{"no Content-Type", single(file("")), string(RenderText(lodgePara+"\n", false, false))},
		{"flowed", single(file("Content-Type: text/plain; format=flowed\n")), string(RenderText(lodge+"\n", true, false))},
		{"no file", single(nil), plain},
		{"unreadable file", single([]string{filepath.Join(t.TempDir(), "gone")}), plain},
		{"a malformed field after it", single(file("Content-Type: text/plain\nnot a header field\n")), plain},
		{"an invalid Content-Type", single(file("Content-Type: text/plain; charset\n")), plain},
		{"an empty Content-Type", single(file("Content-Type:\n")), plain},
		{"two Content-Types", single(file("Content-Type: text/plain\nContent-Type: text/plain; format=flowed\n")), plain},
		{"inline part", &notmuch.Message{Filename: file("Content-Type: multipart/mixed; boundary=b\n"), Body: []notmuch.Part{{
			ID: 1, ContentType: "multipart/mixed", Children: []notmuch.Part{
				{ID: 2, ContentType: "text/plain", Content: lodge + "\n", HasContent: true},
				{ID: 3, ContentType: "text/plain", Content: weather + "\n", HasContent: true},
			}}}}, plain + "\n" + string(RenderText(weather+"\n", false, false))},
		{"forward", &notmuch.Message{Filename: file("Content-Type: multipart/mixed; boundary=b\n"), Body: []notmuch.Part{{
			ID: 1, ContentType: "multipart/mixed", Children: []notmuch.Part{
				{ID: 2, ContentType: "text/plain", Content: lodge + "\n", HasContent: true},
				{ID: 3, ContentType: "message/rfc822", Messages: []notmuch.Embedded{{
					Headers: map[string]string{"From": "Owen"},
					Body:    []notmuch.Part{{ID: 4, ContentType: "text/plain", Content: weather + "\n", HasContent: true}},
				}}},
			}}}}, plain + string(RenderText(forwardHeader(map[string]string{"From": "Owen"}), false, false)) + string(RenderText(weather+"\n", false, false))},
	} {
		if got := string(analyzeFold(c.m, false, true).Text); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
		if c.name == "known plain" {
			if got := string(analyzeFold(c.m, false, false).Text); got != plain {
				t.Errorf("option off: %q", got)
			}
		}
	}
}

// The fixture's hard-wrapped message joins on the phone's thread page and
// is exactly as it came on the desk's, its fold the same on both.
func TestThreadUnwrap(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	thread := threadURL(t, s, "/", "November offsite venue")
	desk := getOK(t, s, thread)
	w := phoneGet(s.PhoneHandler(pairedPhone()), thread)
	if w.Code != 200 {
		t.Fatalf("phone: %d", w.Code)
	}
	phone := w.Body.String()
	wrapped := "I&#39;m holding the first weekend of November for you until Friday. The\n" +
		"contract follows in a separate email; the only open item is the headcount,\n" +
		"which can change up to two weeks out without a fee.\n\n" +
		"If the weather turns, we&#39;ll call three days ahead and you can pick new\n" +
		"dates or take the refund.\n\nKai\n"
	unwrapped := "I&#39;m holding the first weekend of November for you until Friday. The " +
		"contract follows in a separate email; the only open item is the headcount, " +
		"which can change up to two weeks out without a fee.\n\n" +
		"If the weather turns, we&#39;ll call three days ahead and you can pick new " +
		"dates or take the refund.\n\nKai\n"
	if !strings.Contains(desk, "<pre>"+wrapped+`<details class="qfold">`) {
		t.Errorf("desk: the body changed")
	}
	if !strings.Contains(phone, "<pre>"+unwrapped+`<details class="qfold">`) {
		t.Errorf("phone: the body didn't unwrap")
	}
	fold := func(page string) string {
		_, rest, _ := strings.Cut(page, "<pre>"+"I&#39;m holding")
		_, rest, _ = strings.Cut(rest, `<details class="qfold">`)
		body, _, _ := strings.Cut(rest, "</pre>")
		return body
	}
	if f := fold(desk); f == "" || f != fold(phone) {
		t.Errorf("the fold differs:\ndesk  %q\nphone %q", f, fold(phone))
	}
}

// flowedParams knows the format only from a header read to its end with
// no Content-Type or exactly one, valid and nonempty; flowed and delsp are
// what they always were, from the first Content-Type.
func TestFlowedParamsKnown(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, raw            string
		flowed, delsp, known bool
	}{
		{"plain", "Content-Type: text/plain; charset=utf-8\n\nbody\n", false, false, true},
		{"flowed", "Content-Type: text/plain; format=flowed; delsp=yes\n\nbody\n", true, true, true},
		{"none", "From: a@x.example\n\nbody\n", false, false, true},
		{"none, header cut short", "From: a@x.example", false, false, false},
		{"cut short", "Content-Type: text/plain; format=flowed; delsp=yes", true, true, false},
		{"a malformed field after it", "Content-Type: text/plain; format=flowed; delsp=yes\nnot a header field\n\nbody\n", true, true, false},
		{"a malformed field first", "not a header field\nContent-Type: text/plain\n\nbody\n", false, false, false},
		{"empty", "Content-Type:\n\nbody\n", false, false, false},
		{"invalid", "Content-Type: text/plain; charset\n\nbody\n", false, false, false},
		{"not text/plain", "Content-Type: text/html\n\nbody\n", false, false, false},
		{"two, plain first", "Content-Type: text/plain\nContent-Type: text/plain; format=flowed\n\nbody\n", false, false, false},
		{"two, flowed first", "Content-Type: text/plain; format=flowed\nContent-Type: text/plain\n\nbody\n", true, false, false},
	} {
		p := filepath.Join(t.TempDir(), "m")
		if err := os.WriteFile(p, []byte(c.raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if f, d, k := flowedParams(p); f != c.flowed || d != c.delsp || k != c.known {
			t.Errorf("%s: got %v %v %v, want %v %v %v", c.name, f, d, k, c.flowed, c.delsp, c.known)
		}
	}
}

// fill is exactly n characters of four-letter words.
func fill(n int) string {
	s := strings.TrimSpace(strings.Repeat("abcd ", n/5))
	for len(s) < n {
		s += "x"
	}
	return s
}

// The unwrapping's rules one at a time, each beside a paragraph that sets
// W at 72 and joins.
func TestRenderTextUnwrapRules(t *testing.T) {
	t.Parallel()
	set, setJoined := fill(72)+"\n"+fill(70)+"\nend", fill(72)+" "+fill(70)+" end"
	feff, nbsp, emsp, one := string(rune(0xfeff)), string(rune(0xa0)), string(rune(0x2003)), string(rune(0x661))
	link := "https://larchlodge.example/contracts/2026/november-offsite/sign?ref=kai&n="
	link += strings.Repeat("7", 78-len(link))
	confirm := wrapAt("Confirm the booking with the button below so we can hold the cabins for your group through the weekend.", 72)
	from := "From: Owen Pryce <owen.pryce@"
	from += strings.Repeat("r", 68-len(from)-len(".example>")) + ".example>"
	// in is unwrapped to want; with W, set goes first and joins.
	type tc struct {
		name, in, want string
		w              bool
	}
	same := func(name, in string) tc { return tc{name, in, in, true} }
	joins := func(name, in, want string) tc { return tc{name, in, want, true} }
	cases := []tc{
		// The column's bounds.
		{"W exactly 60", fill(60) + "\n" + fill(60) + "\nend", fill(60) + " " + fill(60) + " end", false},
		{"W 59", fill(59) + "\n" + fill(59) + "\nend", fill(59) + "\n" + fill(59) + "\nend", false},
		{"W exactly 80", fill(80) + "\n" + fill(80) + "\nend", fill(80) + " " + fill(80) + " end", false},
		same("a line of 81 neither sets W nor joins", fill(81)+"\n"+fill(81)+"\nend"),
		same("long records", fill(100)+"\n"+fill(120)),
		// A full line.
		joins("W - 25 long", fill(47)+"\n"+strings.Repeat("y", 25)+" end", fill(47)+" "+strings.Repeat("y", 25)+" end"),
		same("W - 26 long", fill(46)+"\n"+strings.Repeat("y", 26)+" end"),
		same("the next word fits", fill(65)+"\nyyyyyy end"),
		joins("the next word doesn't fit", fill(65)+"\nyyyyyyy end", fill(65)+" yyyyyyy end"),
		{"the next word ends at Unicode white space", fill(65) + "\n" + fill(65) + "\nend\n\n" + fill(60) + "\ngo" + emsp + "home",
			fill(65) + " " + fill(65) + " end\n\n" + fill(60) + "\ngo" + emsp + "home", false},
		// Quoted lines don't set W.
		{"a quoted line longer than W", "> " + fill(78) + "\n\n" + fill(64) + "\n" + fill(64) + "\nend",
			"> " + fill(78) + "\n\n" + fill(64) + " " + fill(64) + " end", false},
		{"a quoted line would make W", "> " + fill(60) + "\n\n" + fill(59) + "\nabcdefgh end",
			"> " + fill(60) + "\n\n" + fill(59) + "\nabcdefgh end", false},
		// Kept lines.
		joins("no marker", wrapAt("x "+weatherPara, 72), "x "+weatherPara),
		same("Unicode digits", fill(71)+"\n"+one+". Depart at nine"),
		joins("a word where the marker was", fill(71)+"\nDepart at nine", fill(71)+" Depart at nine"),
		joins("no URL, as linkify sees it", fill(62)+" https://"+nbsp+"\nnext words here", fill(62)+" https:// next words here"),
		same("a URL, as linkify sees it", fill(62)+" https://a.example\nnext words here"),
		joins("a typist's sentence spacing", fill(30)+".  Then "+fill(32)+"\n"+fill(30)+"!  And "+fill(33)+"\nend?  Yes.",
			fill(30)+".  Then "+fill(32)+" "+fill(30)+"!  And "+fill(33)+" end?  Yes."),
		same("two spaces after a colon", fill(71)+"\nName:  Kai Larsen"),
		same("two spaces after a colon, a number", fill(71)+"\nAmount:  12"),
		same("three spaces after a sentence", fill(71)+"\nDone.   Then more"),
		same("two spaces after a sentence, a digit", fill(71)+"\nDone.  12 people"),
		same("two spaces after a comma", fill(30)+",  "+fill(38)+"\nend"),
		same("a reply's headers", from+"\nSent: Thursday, December 10, 2026, at 8:21 AM\nTo: Kai\nSubject: November offsite"),
		// A link's line, and the words above a bare link.
		same("a blank line of U+FEFF above a bare link", "If you need help making changes please ask us before this Friday.\nConfirm booking\n\n"+feff+"\n\nhttps://a.example\nMore: https://b.example"),
		{"links and rules don't set W", wrapAt(lodgePara, 72) + "\n\n" + confirm + "\n\n" + link + "\n\n" + strings.Repeat("=", 78) + "\n\n" + wrapAt(weatherPara, 72),
			lodgePara + "\n\n" + confirm + "\n\n" + link + "\n\n" + strings.Repeat("=", 78) + "\n\n" + weatherPara, false},
	}
	for _, m := range []string{"*", "+", "|", "1.", "1)", "•", "-"} {
		cases = append(cases, same("marker "+m, wrapAt(m+" "+weatherPara, 72)))
	}
	for _, h := range []string{"From", "Sent", "To", "Cc", "Bcc", "Subject", "Date", "Reply-To"} {
		cases = append(cases, same(h+":", fill(71)+"\n"+h+": Owen"))
	}
	if len(link) != 78 || len(from) != 68 {
		t.Fatalf("fixtures: link %d, from %d", len(link), len(from))
	}
	for _, c := range cases {
		in, want := c.in+"\n", c.want+"\n"
		if c.w {
			in, want = set+"\n\n"+in, setJoined+"\n\n"+want
		}
		if got, w := string(renderText(in, false, false, false, true)), string(RenderText(want, false, false)); got != w {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, w)
		}
	}
	// A reply's headers are the fold, and nothing from it on is joined.
	in := "OK\n" + from + "\nSent: Thursday, December 10, 2026, at 8:21 AM\n"
	if got, want := string(renderText(in, false, false, true, true)), string(renderText(in, false, false, true, false)); got != want || !strings.Contains(got, "qfold") {
		t.Errorf("headers at the fold:\n got %q\nwant %q", got, want)
	}
}
