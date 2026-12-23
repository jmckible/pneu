package attention

import (
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jmckible/pneu/internal/cputest"
)

func TestHTMLText(t *testing.T) {
	for _, c := range []struct{ name, html, want string }{
		{"paragraphs", "<p>One</p><p>Two</p>", "One\nTwo"},
		{"br", "a<br>b<br/>c</br>d", "a\nb\nc\nd"},
		{"whitespace", "  a \n\t b&nbsp;&nbsp;c  ", "a b c"},
		{"entities", "Fish &amp; chips &lt;b&gt; &#x263A; &copy;", "Fish & chips <b> ☺ ©"},
		{"inline", "<p>Your <b>order</b> <a href=x>shipped</a>.</p>", "Your order shipped."},
		{"cells", "<table><tr><td>Total</td><td>$5</td></tr><tr><td>Tax</td><td>$1</td></tr></table>", "Total $5\nTax $1"},
		{"blocks collapse", "<div><div><p>a</p></div></div><div><h1>b</h1></div>", "a\nb"},
		{"a document", "<!doctype html><html><head><meta charset=utf-8><title>T</title><style>p{color:red}</style></head><body><p>Hi</p></body></html>", "Hi"},
		{"comments", "a<!-- hidden -->b<!--[if mso]>c<![endif]-->", "ab"},
		{"zero-width pad", "Sale\u200c\u200b\u00ad\u2060 now", "Sale now"},
		{"control", "a\x01b\x7fc", "abc"},

		{"script", "a<script>document.write('b')</script>c", "ac"},
		{"style", "a<style>.x{}</style>c", "ac"},
		{"template", "a<template><p>b</p></template>c", "ac"},
		{"title", "a<title>b</title>c", "ac"},
		{"noscript", "a<noscript>b</noscript>c", "ac"},
		{"iframe", "a<iframe>b</iframe>c", "ac"},
		{"head unclosed", "<head><title>t</title><p>body", "body"},
		{"text closes head", "<head>shown", "shown"},
		{"svg ends it", "a<svg><text>b</text></svg>c", "a"},
		{"math ends it", "a<math><mi>b</mi></math>c", "a"},

		{"hidden attribute", "a<div hidden>b</div>c", "ac"},
		{"hidden until found", "a<p hidden=until-found>b</p>c", "ac"},
		{"display none", `a<span style="display:none">b</span>c`, "ac"},
		{"display none spaced", `a<span style=" DISPLAY : None ; color:red">b</span>c`, "ac"},
		{"display none important", `a<span style="display:none !important">b</span>c`, "ac"},
		{"display comment", `a<span style="display:/**/none">b</span>c`, "ac"},
		{"display escaped", `a<span style="d\isplay:n\6f ne">b</span>c`, "ac"},
		{"display entity", `a<span style="display&#58;none">b</span>c`, "ac"},
		{"display later wins", `a<span style="display:none;display:inline">b</span>c`, "abc"},
		{"important wins", `a<span style="display:none!important;display:inline">b</span>c`, "ac"},
		{"first style wins", `a<span style="color:red" style="display:none">b</span>c`, "abc"},
		{"visibility", `a<span style="visibility:hidden">b</span>c`, "ac"},
		{"font-size 0", `a<span style="font-size:0">b</span>c`, "ac"},
		{"font-size 1px", `a<span style="font-size:1px">b</span>c`, "ac"},
		{"font-size 0em", `a<span style="font-size:0em">b</span>c`, "ac"},
		{"font-size 12px", `a<span style="font-size:12px">b</span>c`, "abc"},
		{"font shorthand", `a<span style="font:0/0 a">b</span>c`, "ac"},
		{"font weight", `a<span style="font:700 14px Arial">b</span>c`, "abc"},
		{"opacity", `a<span style="opacity:0">b</span>c`, "ac"},
		{"opacity half", `a<span style="opacity:.5">b</span>c`, "abc"},
		{"transparent", `a<span style="color:transparent">b</span>c`, "ac"},
		{"rgba zero", `a<span style="color:rgba(255,255,255,0)">b</span>c`, "ac"},
		{"rgb slash zero", `a<span style="color:rgb(0 0 0 / 0%)">b</span>c`, "ac"},
		{"rgb opaque", `a<span style="color:rgb(0,0,0)">b</span>c`, "abc"},
		{"hash alpha", `a<span style="color:#ffffff00">b</span>c`, "ac"},
		{"mso-hide", `a<span style="mso-hide:all">b</span>c`, "ac"},
		{"preheader", `<div style="max-height:0;overflow:hidden;mso-hide:all">Preview text&zwnj;&nbsp;&zwnj;</div><p>Body</p>`, "Body"},
		{"zero box clipped", `a<div style="height:0;overflow:hidden">b</div>c`, "ac"},
		{"zero box shows", `a<span style="height:0">b</span>c`, "abc"},
		{"closed details", "a<details><summary>s</summary>b</details>c", "a\nc"},
		{"open details", "a<details open><summary>s</summary>b</details>c", "a\ns\nb\nc"},
		{"hidden br", "a<br hidden>b", "ab"},

		// A value not read in full hides; the last declaration wins.
		{"bogus after none", `a<span style="display:none;display:bogus">b</span>c`, "ac"},
		{"inherit after none", `a<span style="display:none;display:inherit">b</span>c`, "abc"},
		{"either axis clips", `a<div style="height:0;overflow:visible hidden">b</div>c`, "ac"},
		{"later height", `a<span style="height:0;height:30px;overflow:hidden">b</span>c`, "abc"},
		{"later overflow", `a<span style="height:0;overflow:hidden;overflow:visible">b</span>c`, "abc"},
		{"calc opacity", `a<span style="opacity:calc(0)">b</span>c`, "ac"},
		{"calc font-size", `a<span style="font-size:calc(0px)">b</span>c`, "ac"},
		{"var display", `a<span style="display:var(--d)">b</span>c`, "ac"},
		{"clamp width", `a<span style="width:clamp(0px,0px,0px);overflow:hidden">b</span>c`, "ac"},
		{"env font-size", `a<span style="font-size:env(x)">b</span>c`, "ac"},
		{"escaped colour", `a<span style="color:#fff\30">b</span>c`, "ac"},
		{"oblique angle", `a<span style="font:oblique 25deg 0px Arial">b</span>c`, "ac"},
		{"escaped family", `a<span style="font:14px '\5FAE\8F6F\96C5\9ED1'">b</span>c`, "abc"},
		{"named colour", `a<span style="color:red">b</span>c`, "abc"},
		{"rgb colour", `a<span style="color:rgb(51, 51, 51)">b</span>c`, "abc"},
		{"hidden body", "a<body style=display:none>b", ""},
		{"hidden html", `<html hidden><p>a`, ""},

		// Hidden elements close where a browser closes them.
		{"nested hidden", "<div hidden><p>a<p>b</div>c", "c"},
		{"self-closing is ignored", "<div hidden/>a</div>b", "b"},
		{"block closes p", "<p hidden>a<div>b</div>", "b"},
		{"li closes li", "<ul><li hidden>a<li>b</ul>", "b"},
		// A browser shows b here, the adoption agency moving the p out of
		// the b; with the p left open in a hidden span (below) it doesn't.
		// Only the end tag of the innermost element closes it.
		{"formatting over a block", "<b hidden><p>a</b>b", ""},
		{"adoption agency in hidden", "<span hidden><b><p>A</b></span>B", ""},
		{"second form", "<form><p hidden>A<form>B", ""},
		{"block over hidden p", "<div><p hidden>a</div>b", ""},
		{"block over li", "<ul hidden><li>a<li>b</ul>c", "c"},
		{"hidden under inline", "<span><b hidden>a</span>b", ""},
		{"other end over special", "<span hidden><p>a</span>b", ""},
		{"block end over inline", "<div hidden><span>a</div>b", ""},
		{"end tag of nothing", "<div hidden>a</span>b</div>c", "c"},
		{"table in hidden", "<div hidden><table><tr><td>a</div>b", ""},
		{"template end", "<div hidden><template></div>a</template>b", ""},
		{"stray head", "<p>a</p><head><style>x</style><p>b", "a\nb"},
		{"no hidden, any nesting", "<div><span><table><tr><td>a</span></div>b", "a\nb"},

		// The tokenizer's escaped script state (golang/go#84270) ends it.
		{"escaped script", "a<script><!--< <script></script>b</script>c", "a"},
	} {
		if got := htmlText(c.html, 2000); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// The budget is runes of what is sent, met exactly, and the scan stops
// there; a body never costs more than linear time, nested or not.
func TestHTMLTextBounds(t *testing.T) {
	long := "<p>" + strings.Repeat("é ", 5000)
	if got := htmlText(long, 2000); utf8.RuneCountInString(got) != 2000 {
		t.Errorf("budget: %d runes", utf8.RuneCountInString(got))
	}
	if got := htmlText("<p>abc</p>", 2); got != "ab" {
		t.Errorf("small budget: %q", got)
	}
	// Past the depth bound the text ends.
	deep := strings.Repeat("<span>", maxHTMLDepth) + "a" + strings.Repeat("<span>", 10) + "b"
	if got := htmlText(deep, 2000); got != "a" {
		t.Errorf("deep: %q", got)
	}
	// The stack's work is bounded per tag, by the depth and not by how
	// much is open or how long the body is; the tokenizers' work, which
	// can't be counted here, grows with the size (cputest).
	for _, c := range []struct {
		name, before, unit string
		perTag             int // the most stack steps a tag may cost
	}{
		{"hidden, deep, ignored ends", "<div hidden>" + strings.Repeat("<table>", maxHTMLDepth-2), "</div>", maxHTMLDepth},
		{"hidden, deep, ends refused last", "<div hidden><div>" + strings.Repeat("<li><dd>", maxHTMLDepth/2-2) + "<b hidden>", "</div>", 2 * maxHTMLDepth},
		{"unclosed blocks", "", "<p><div>", 2},
		{"hidden spans", "", `<span style="display:none;font:0/0 a;color:rgba(0,0,0,0)">`, 1},
		{"opened and closed", "<div hidden>", "<p><b></b></p>", 1},
		{"all hidden, long", "<div hidden>", "x ", 1},
	} {
		build := func(size int) string { return c.before + strings.Repeat(c.unit, (size-len(c.before))/len(c.unit)) }
		large := build(maxHTMLScan)
		st := &openStack{count: map[string]int{}}
		cputest.Within(t, 5*time.Second, func() { scanHTML(large, 2000, st) })
		if most := c.perTag * strings.Count(large, "<"); st.steps > most {
			t.Errorf("%s: %d stack steps, want at most %d", c.name, st.steps, most)
		}
		t.Run(c.name, func(t *testing.T) {
			cputest.Linear(t, func(src string) { htmlText(src, 2000) }, build(maxHTMLScan/64), build(maxHTMLScan/4))
		})
	}
	// An end tag for each of far more tags than the depth bound: the scan
	// ends at the bound, however many follow.
	st := &openStack{count: map[string]int{}}
	scanHTML("<div hidden>"+strings.Repeat("<table>", 60000)+strings.Repeat("</div>", 60000), 2000, st)
	if st.steps != maxHTMLDepth {
		t.Errorf("past the depth: %d stack steps, want %d", st.steps, maxHTMLDepth)
	}
	// One tag with a huge attribute set, then many small attributed tags
	// (the tokenizer clears its attribute-name map per tag): the time
	// grows with the size, not its square.
	shape := func(size int) string {
		var b strings.Builder
		b.WriteString("<p")
		for i := 0; b.Len() < size/2; i++ {
			b.WriteString(" a" + strconv.Itoa(i) + "=1")
		}
		b.WriteString(">")
		for b.Len() < size {
			b.WriteString("<img a=1>")
		}
		return b.String()
	}
	t.Run("attributes", func(t *testing.T) {
		cputest.Linear(t, func(src string) { htmlText(src, 2000) }, shape(maxHTMLScan/16), shape(maxHTMLScan))
	})
	// Nothing past maxHTMLScan is read.
	if got := htmlText(strings.Repeat(" ", maxHTMLScan)+"late", 2000); got != "" {
		t.Errorf("past the scan: %q", got)
	}
}

func TestCSSHides(t *testing.T) {
	for style, want := range map[string]bool{
		"":                                     false,
		"color:red":                            false,
		"display:none":                         true,
		"display:NONE":                         true,
		"display:block":                        false,
		"display:":                             true,
		"display none":                         false,
		"x:y;display:none":                     true,
		"{display:none}":                       false,
		"display:none;}":                       true,
		"visibility:collapse":                  true,
		"font-size:0.05em":                     true,
		"font-size:0.5em":                      false,
		"font-size:5%":                         true,
		"font-size:-1px":                       true,
		"font-size:1e-3px":                     true,
		"font-size:1em":                        false,
		"opacity:5%":                           true,
		"opacity:0.1":                          true,
		"opacity:0.2":                          false,
		"max-width:0;overflow-x:clip":          true,
		"width:1px;height:1px;overflow:hidden": true,
		"height:0":                             false,
		"overflow:hidden":                      false,
		"color:#fff0":                          true,
		"color:#fff":                           false,
		`dis\70 lay:none`:                      true,
	} {
		if got := cssHides(style); got != want {
			t.Errorf("%q: %v, want %v", style, got, want)
		}
	}
}
