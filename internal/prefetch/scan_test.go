package prefetch

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const (
	a = "https://cdn.example.com/a.png"
	b = "https://cdn.example.com/b.png"
	c = "https://cdn.example.com/c.png"
)

// Every rule of the tokenizer (docs/trackers.md, "Settled for 4d").
func TestURLs(t *testing.T) {
	for _, tc := range []struct {
		name, html string
		want       []string
	}{
		// What is taken, and where.
		{"img src", `<img src="` + a + `">`, []string{a}},
		{"single quotes and none", `<img src='` + a + `'><IMG SRC=` + b + `>`, []string{a, b}},
		{"unquoted to >", `<img src=` + a + `>x`, []string{a}},
		{"any case scheme", `<img src="HTTPS://cdn.example.com/a.png">`, []string{"HTTPS://cdn.example.com/a.png"}},
		{"not https", `<img src="http://cdn.example.com/a.png"><img src="//cdn.example.com/a.png"><img src="data:image/png;base64,xx">`, nil},
		{"whitespace trimmed", "<img src=\"\n " + a + " \t\">", []string{a}},
		{"whitespace inside", `<img src="https://cdn.example.com/a b.png">`, nil},
		{"control inside", "<img src=\"https://cdn.example.com/a\x01.png\">", nil},
		{"too long", `<img src="https://cdn.example.com/` + strings.Repeat("x", 2048) + `">`, nil},
		{"at most 2048", `<img src="https://x.example/` + strings.Repeat("x", 2048-len("https://x.example/")) + `">`, []string{"https://x.example/" + strings.Repeat("x", 2048-len("https://x.example/"))}},
		{"not utf-8", "<img src=\"https://cdn.example.com/\xff.png\">", nil},
		{"distinct, in order", `<img src="` + b + `"><img src="` + a + `"><img src="` + b + `">`, []string{b, a}},
		{"first of a repeated name wins", `<img src="` + a + `" SRC="` + b + `">`, []string{a}},
		{"first wins even empty", `<img src src="` + a + `">`, nil},
		{"srcset with no src", `<img srcset="` + a + ` 1x, ` + b + ` 2x">`, []string{a}},
		{"srcset beside a data: src", `<img src="data:image/gif;base64,R0" srcset="` + a + ` 600w">`, []string{a}},
		{"srcset beside a remote src", `<img src="` + b + `" srcset="` + a + ` 1x">`, []string{b}},
		{"srcset beside an http src", `<img src="http://x.example/p.png" srcset="` + a + `">`, nil},
		{"srcset beside a //src", `<img src="//x.example/p.png" srcset="` + a + `">`, nil},
		{"srcset first candidate only", `<img srcset=", ,` + a + `,, ` + b + `">`, []string{a}},
		{"srcset first not https", `<img srcset="data:x 1x, ` + a + ` 2x">`, nil},
		{"video poster", `<video poster="` + a + `"></video>`, []string{a}},
		{"background on a table cell", `<table background="` + a + `"><tr background="` + b + `"><td background="` + c + `">`, []string{a, b, c}},
		{"background on body and th", `<body background="` + a + `"><th background="` + b + `">`, []string{a, b}},
		{"background elsewhere", `<div background="` + a + `"><p background="` + b + `">`, nil},
		{"never an href", `<a href="` + a + `">x</a><link href="` + b + `">`, nil},
		{"never a source", `<picture><source srcset="` + a + `"><img src="` + b + `"></picture>`, []string{b}},
		{"never a div src", `<div src="` + a + `">`, nil},
		{"never poster off video", `<img poster="` + a + `">`, nil},
		{"<image> is an img", `<image src="` + a + `"><IMAGE srcset="` + b + `"><image src="` + c + `" width="1" height="1">`, []string{a, b}},

		// Markup.
		{"comment", `<!-- <img src="` + a + `"> --><img src="` + b + `">`, []string{b}},
		{"abrupt comments", `<!--><img src="` + a + `"><!---><img src="` + b + `">`, []string{a, b}},
		{"unterminated comment ends", `<img src="` + a + `"><!-- <img src="` + b + `">`, []string{a}},
		{"doctype and pi", `<!DOCTYPE html><?xml x="<img src=` + b + `>"?><img src="` + a + `">`, []string{a}},
		{"bogus end", `</ <img src="` + b + `"> x><img src="` + a + `">`, []string{a}},
		{"end tag gives nothing", `</img src="` + a + `"><img src="` + b + `">`, []string{b}},
		{"end tag read with quotes", `</p title="x>y"><img src="` + a + `">`, []string{a}},
		{"> inside a quoted value", `<img alt="a>b" src="` + a + `">`, []string{a}},
		{"unterminated quote ends", `<img src="` + a + `"><img alt="x src="` + b + `">`, []string{a}},
		{"unterminated tag ends", `<img src="` + a + `"><img src="` + b + `"`, []string{a}},
		{"lone <", `a < b <3 <<img src="` + a + `">`, []string{a}},
		{"script skipped", `<script>"<img src='` + b + `'>"</script><img src="` + a + `">`, []string{a}},
		{"script end any case", `<script>x</SCRIPT ><img src="` + a + `">`, []string{a}},
		{"script near-miss end", `<script></scripty><img src="` + b + `"></script/><img src="` + a + `">`, []string{a}},
		{"unterminated script ends", `<img src="` + a + `"><script><img src="` + b + `">`, []string{a}},
		{"each raw element", `<textarea><img src="` + b + `"></textarea><title><img src="` + b + `"></title><template><img src="` + b + `"></template>` +
			`<noscript><img src="` + b + `"></noscript><xmp><img src="` + b + `"></xmp><iframe><img src="` + b + `"></iframe>` +
			`<noembed><img src="` + b + `"></noembed><noframes><img src="` + b + `"></noframes><img src="` + a + `">`, []string{a}},
		{"plaintext ends", `<img src="` + a + `"><plaintext><img src="` + b + `">`, []string{a}},

		// A value decoded as an attribute is, or declined (D10).
		{"&amp;", `<img src="https://x.example/p?a=1&amp;b=2">`, []string{"https://x.example/p?a=1&b=2"}},
		{"&timestamp= as written", `<img src="https://x.example/p?a=1&timestamp=2">`, []string{"https://x.example/p?a=1&timestamp=2"}},
		{"&amp= as written", `<img src="https://x.example/p?x&amp=2">`, []string{"https://x.example/p?x&amp=2"}},
		{"& alone", `<img src="https://x.example/p?a=1& b">`, nil}, // the space, not the &
		{"& before a non-alnum", `<img src="https://x.example/p?a&&b=1&-">`, []string{"https://x.example/p?a&&b=1&-"}},
		{"& at the end", `<img src="https://x.example/p&">`, []string{"https://x.example/p&"}},
		{"&= stays", `<img src="https://x.example/p?&=1">`, []string{"https://x.example/p?&=1"}},
		{"decimal reference", `<img src="https://x.example/&#97;.png">`, []string{"https://x.example/a.png"}},
		{"hex reference", `<img src="&#X68;ttps://x.example/&#x61;.png">`, []string{"https://x.example/a.png"}},
		{"&# with no digit stays", `<img src="https://x.example/&#x.png&#;">`, []string{"https://x.example/&#x.png&#;"}},
		{"numeric without ; declines", `<img src="https://x.example/&#97.png">`, nil},
		{"another named reference declines", `<img src="https://x.example/p?a=1&copy;">`, nil},
		{"the five named references", `<img src="https://x.example/p?a=&quot;&apos;&lt;&gt;&amp;">`, []string{`https://x.example/p?a="'<>&`}},
		{"&quot; round a style url", `<div style="background:url(&quot;` + a + `&quot;)">`, []string{a}},
		{"&quot without ; declines", `<img src="https://x.example/p?a=&quot">`, nil},
		{"&QUOT; declines", `<img src="https://x.example/p?a=&QUOT;">`, nil},
		{"&lt without ; declines", `<img src="https://x.example/p?a=&lt.">`, nil},
		{"numeric past 32 bits declines", `<img src="https://example.com/&#4294967393;.png">`, nil},
		{"eight digits decline", `<img src="https://x.example/&#00000097;.png">`, nil},
		{"seven digits", `<img src="https://x.example/&#0000097;&#x0000062;.png">`, []string{"https://x.example/ab.png"}},
		{"past ASCII declines", `<img src="https://x.example/&#xe9;.png">`, nil},
		{"astral declines", `<img src="https://x.example/&#x1F600;.png">`, nil},
		{"past U+10FFFF declines", `<img src="https://x.example/&#x110061;.png">`, nil},
		{"control declines", `<img src="https://x.example/&#31;.png">`, nil},
		{"DEL declines", `<img src="https://x.example/&#127;.png">`, nil},
		{"~ is printable", `<img src="https://x.example/&#126;.png">`, []string{"https://x.example/~.png"}},
		{"NUL declines", `<img src="https://x.example/&#0;.png">`, nil},
		{"&times declines", `<img src="https://x.example/p?a=1&times">`, nil},
		{"&amp without ; declines", `<img src="https://x.example/p&amp">`, nil},
		{"&AMP; declines", `<img src="https://x.example/p?a&AMP;b=1">`, nil},
		{"a declined src says nothing of srcset", `<img src="https://x.example/&copy;" srcset="` + a + `">`, nil},
		{"decoded then trimmed", `<img src="&#32;` + a + `">`, []string{a}},

		// CSS (D11).
		{"style attribute url", `<div style="background:url(` + a + `)">`, []string{a}},
		{"style quoted url", `<td style="background-image:url('` + a + `'); x:url( &quot;` + b + `&quot; )">`, []string{a, b}},
		{"style quoted url, no named ref", `<td style="background-image:url( '` + a + `' )">`, []string{a}},
		{"style attribute decoded", `<div style="background:url(https://x.example/p?a=1&amp;b=2)">`, []string{"https://x.example/p?a=1&b=2"}},
		{"URL( any case", `<div style="background:URL(` + a + `)">`, []string{a}},
		{"not part of a longer name", `<div style="x:myurl(` + a + `); y:-url(` + b + `)">`, nil},
		{"style text", `<style>.x{background:url("` + a + `")} .y{background:url(` + b + `)}</style>`, []string{a, b}},
		{"style text not decoded", `<style>.x{background:url(https://x.example/p?a&amp;b)}</style>`, []string{"https://x.example/p?a&amp;b"}},
		{"style comment", `<style>/* url(` + b + `) */ .x{background:url(` + a + `)}</style>`, []string{a}},
		{"unterminated css comment ends that text", `<style>.x{background:url(` + a + `)} /* url(` + b + `)</style><img src="` + c + `">`, []string{a, c}},
		{"string outside url skipped", `<style>.x{content:"url(` + b + `)"} .y{content:'a\'url(` + b + `)'}</style>`, nil},
		{"image-set string", `<style>.x{background:image-set("` + b + `" 1x)}</style>`, nil},
		{"image-set url", `<style>.x{background:image-set(url(` + a + `) 1x)}</style>`, []string{a}},
		{"@import gives nothing", `<style>@import url(` + b + `); @namespace x url(` + b + `); .x{background:url(` + a + `)}</style>`, []string{a}},
		{"@font-face skipped", `<style>@font-face{font-family:x;src:url(` + b + `)} .x{background:url(` + a + `)}</style>`, []string{a}},
		{"@FONT-FACE any case", `<style>@FONT-FACE { src: url(` + b + `) }</style>`, nil},
		{"@font-face string with brace", `<style>@font-face{font-family:"}";src:url(` + b + `)}</style>`, nil},
		{"@supports prelude read with its nesting", `<style>@supports (background: url(data:image/png;base64,xx)) and (x: url(` + b + `)) { .x { background: url(` + a + `) } }</style>`, []string{a}},
		{"a prelude's brackets and braces", `<style>@x [a;b] ({;}) url(` + b + `); .x{background:url(` + a + `)}</style>`, []string{a}},
		{"a prelude's string", `<style>@x "a;{" url(` + b + `); .x{background:url(` + a + `)}</style>`, []string{a}},
		{"an unclosed prelude ends the text", `<style>@supports (x: url(` + b + `); .x{background:url(` + a + `)}</style><img src="` + c + `">`, []string{c}},
		{"@media block read", `<style>@media (min-width: 600px) { .x { background: url(` + a + `) } }</style>`, []string{a}},
		{"custom property gives nothing", `<style>.x{--bg:url(` + b + `);background:url(` + a + `)}</style>`, []string{a}},
		{"custom property with a block", `<style>.x{--y:{ a: url(` + b + `) }; background:url(` + a + `)}</style>`, []string{a}},
		{"custom property in a style attribute", `<div style="--bg: url(` + b + `)">`, nil},
		{"var use", `<div style="background: var(--bg, url(` + a + `))">`, []string{a}},
		{"bare with a backslash", `<div style="background:url(https://x.example/a\).png)">`, nil},
		{"quoted with a backslash", `<div style='background:url("https://x.example/a\".png")'>`, nil},
		{"bare with whitespace inside", `<div style="background:url(https://x.example/ a.png)">`, nil},
		{"bare with a quote inside", `<div style="background:url(https://x.example/a'.png)">`, nil},
		{"bare with a paren inside", `<div style="background:url(https://x.example/(a).png)">`, nil},
		{"url not closed", `<div style="background:url('` + a + `' x)">`, nil},
		{"unterminated style ends", `<img src="` + a + `"><style>.x{background:url(` + b + `)}`, []string{a}},
		{"style end any case", `<style>.x{}</STYLE><img src="` + a + `">`, []string{a}},
		{"style string holding the end tag", `<style>.x{content:"</style>"}<img src="` + a + `">`, []string{a}},

		// A declared pixel isn't fetched.
		{"1x1", `<img src="` + a + `" width="1" height="1">`, nil},
		{"width alone", `<img src="` + a + `" width="0">`, nil},
		{"3px", `<img src="` + a + `" height="3px" width=" 2 PX ">`, nil},
		{"3.0", `<img src="` + a + `" width="3.0">`, nil},
		{"3.5 is not", `<img src="` + a + `" width="3.5">`, []string{a}},
		{"4 is not", `<img src="` + a + `" width="4" height="1">`, []string{a}},
		{"a divider", `<img src="` + a + `" width="600" height="1">`, []string{a}},
		{"auto is not plain", `<img src="` + a + `" width="1" height="auto">`, []string{a}},
		{"style names width", `<img src="` + a + `" width="1" height="1" style="width:600px">`, []string{a}},
		{"style names height", `<img src="` + a + `" width="1" height="1" style="max-HEIGHT:none">`, []string{a}},
		{"style that hides only", `<img src="` + a + `" style="display:none">`, []string{a}},
		{"pixel srcset", `<img srcset="` + a + `" width="1" height="1">`, nil},
		{"pixel's style url still read", `<img src="` + a + `" width="1" height="1" style="background:url(` + b + `)">`, []string{b}},
		{"no dimensions", `<img src="` + a + `">`, []string{a}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := URLs(tc.html); !slices.Equal(got, tc.want) {
				t.Errorf("%s\ngot  %q\nwant %q", tc.html, got, tc.want)
			}
		})
	}
}

// The scan ends at the hundredth distinct URL.
func TestURLsCap(t *testing.T) {
	var sb strings.Builder
	for i := range 150 {
		fmt.Fprintf(&sb, `<img src="https://x.example/%d.png"><img src="https://x.example/0.png">`, i)
	}
	got := URLs(sb.String())
	if len(got) != MaxURLs || got[0] != "https://x.example/0.png" || got[99] != "https://x.example/99.png" {
		t.Errorf("%d: %q … %q", len(got), got[0], got[len(got)-1])
	}
}

// The scan is linear for every input: the bytes it examines, counted,
// stay within a constant of the input's length on inputs built to make a
// rescanning tokenizer quadratic.
func TestURLsLinear(t *testing.T) {
	const n = 1 << 20
	rep := func(s string) string { return strings.Repeat(s, n/len(s)+1)[:n] }
	for _, tc := range []struct{ name, html string }{
		{"unterminated quotes", rep(`<a b="`)},
		{"quotes closed late", `<img x="` + rep(`'`) + `">`},
		{"< runs", rep("<")},
		{"</ runs", rep("</")},
		{"<! runs", rep("<!")},
		{"<!-- runs", rep("<!--")},
		{"tag starts", rep("<a")},
		{"attributes", "<img " + rep("a=b ") + ">"},
		{"repeated attributes", "<img " + rep(`src="x" `) + ">"},
		{"</scrip near-misses", "<script>" + rep("</scrip")},
		{"</script near-misses", "<script>" + rep("</scripta")},
		{"</style near-misses", "<style>" + rep("</styl")},
		{"nested comments", rep("<!--<!--")},
		{"comment dashes", "<!--" + rep("--!>-")},
		{"a megabyte of url(", "<style>" + rep("url(")},
		{"url( in an attribute", `<div style="` + rep("url(") + `">`},
		{"url(' unterminated", "<style>" + rep("url('")},
		{"url( spaces", "<style>" + rep("url(   ")},
		{"css comments", "<style>" + rep("/*/")},
		{"css strings", "<style>" + rep(`"\`)},
		{"at-rules", "<style>" + rep("@a ")},
		{"font-face", "<style>@font-face{" + rep("{")},
		{"custom properties", "<style>.x{" + rep("--a:(;")},
		{"ampersands", `<img src="https://x.example/` + rep("&a") + `">`},
		{"numeric refs", `<img src="https://x.example/` + rep("&#1") + `">`},
		{"long numeric refs", `<img src="https://x.example/` + rep("&#11111111") + `">`},
		{"named refs", `<img src="https://x.example/` + rep("&quot;") + `">`},
		{"nested preludes", "<style>@a " + rep("([{")},
		{"srcset commas", `<img srcset="` + rep(",") + `">`},
		{"pixel style", `<img width=1 style="` + rep("widt") + `">`},
		{"many images", rep(`<img src="https://x.example/a.png">`)},
		{"many backgrounds", rep(`<td background="https://x.example/a.png">`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &scanner{text: tc.html, seen: map[string]bool{}}
			s.run()
			if s.work > 8*len(tc.html)+64 {
				t.Errorf("%d bytes examined for %d of input", s.work, len(tc.html))
			}
		})
	}
}
