package prefetch

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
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
			`<xmp><img src="` + b + `"></xmp><iframe><img src="` + b + `"></iframe>` +
			`<noembed><img src="` + b + `"></noembed><noframes><img src="` + b + `"></noframes><img src="` + a + `">`, []string{a}},
		{"plaintext ends", `<img src="` + a + `"><plaintext><img src="` + b + `">`, []string{a}},
		{"template's own style", `<template><style>.x{background:url(` + b + `)}</style></template><img src="` + a + `">`, []string{a}},
		{"unterminated template", `<img src="` + a + `"><template><img src="` + b + `">`, []string{a}},
		{"stray template end", `</template><img src="` + a + `">`, []string{a}},
		{"self-closing template still opens", `<template/><img src="` + b + `"></template><img src="` + a + `">`, []string{a}},
		{"slash between attributes", `<img/src="` + a + `"/>`, []string{a}},
		{"= opening a name", `<img =x src="` + a + `">`, []string{a}},
		{"unterminated style gives nothing", `<img src="` + a + `"><style>.x{background:url(` + b + `)}`, []string{a}},
		{"style ended inside its end tag", `<style>.x{background:url(` + b + `)}</style`, nil},
		// Where the standard's recovery differs from the hand-written
		// scanner's (2026-12, which ended the scan at the first, and took
		// the img inside the second).
		{"comment ended by --!>", `<!-- x --!><img src="` + a + `">`, []string{a}},
		{"nested template", `<template><template></template><img src="` + b + `"></template><img src="` + a + `">`, []string{a}},

		// Where the tokenizer can't match the browser's parse, the scan
		// ends. x/net/html v0.65.0 reads this script as ending at its
		// first </script> (token.go, scriptDataEscapedLessThanSign goes
		// back to scriptData after "< "); a browser stays escaped, and the
		// img is script text. When x/net fixes it (golang/go#84270), the
		// escaped-script cases can expect what follows the script.
		{"escaped script: the upstream input", `<img src="` + b + `"><script><!--< <script></script><img src="` + a + `"></script>`, []string{b}},
		{"escaped script ends", `<script><!--<script></script><img src="` + b + `"></script>--></script><img src="` + a + `">`, nil},
		{"escaped script in a template ends", `<template><script><!--< <script></script></template><img src="` + a + `"></script></template>`, nil},
		{"script without <!-- read on", `<script>if (a < b) x()</script><img src="` + a + `">`, []string{a}},
		{"svg ends", `<img src="` + b + `"><svg><style/></svg><a href=url(` + a + `)>Link</a><img src="` + c + `">`, []string{b}},
		{"svg CDATA in a template ends", `<template><svg><![CDATA[></template>]]></svg><img src="` + a + `"></template>`, nil},
		{"math CDATA in a template ends", `<template><math><![CDATA[></template>]]></math><img src="` + a + `"></template>`, nil},
		{"self-closing svg ends", `<svg/><img src="` + a + `">`, nil},
		{"noscript ends", `<noscript><p title="</noscript><img src=` + a + `>">`, nil},
		{"select ends", `<select><xmp><p title="</xmp>"><img src="` + a + `">`, nil},

		// A value decoded as the tokenizer decodes an attribute: the
		// standard's whole table and its attribute rule (D10).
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
		{"numeric without ;", `<img src="https://x.example/&#97.png">`, []string{"https://x.example/a.png"}},
		{"another named reference", `<img src="https://x.example/p?a=1&copy;">`, []string{"https://x.example/p?a=1©"}},
		{"the five named references", `<img src="https://x.example/p?a=&quot;&apos;&lt;&gt;&amp;">`, []string{`https://x.example/p?a="'<>&`}},
		{"&quot; round a style url", `<div style="background:url(&quot;` + a + `&quot;)">`, []string{a}},
		{"&quot without ;", `<img src="https://x.example/p?a=&quot">`, []string{`https://x.example/p?a="`}},
		{"&QUOT;", `<img src="https://x.example/p?a=&QUOT;">`, []string{`https://x.example/p?a="`}},
		{"&lt without ;", `<img src="https://x.example/p?a=&lt.">`, []string{"https://x.example/p?a=<."}},
		{"numeric past 32 bits", `<img src="https://example.com/&#4294967393;.png">`, []string{"https://example.com/\uFFFD.png"}},
		{"eight digits", `<img src="https://x.example/&#00000097;.png">`, []string{"https://x.example/a.png"}},
		{"seven digits", `<img src="https://x.example/&#0000097;&#x0000062;.png">`, []string{"https://x.example/ab.png"}},
		{"past ASCII", `<img src="https://x.example/&#xe9;.png">`, []string{"https://x.example/é.png"}},
		{"astral", `<img src="https://x.example/&#x1F600;.png">`, []string{"https://x.example/\U0001F600.png"}},
		{"past U+10FFFF", `<img src="https://x.example/&#x110061;.png">`, []string{"https://x.example/\uFFFD.png"}},
		{"windows-1252", `<img src="https://x.example/&#x80;.png">`, []string{"https://x.example/€.png"}},
		{"control declines", `<img src="https://x.example/&#31;.png">`, nil},
		{"DEL declines", `<img src="https://x.example/&#127;.png">`, nil},
		{"~ is printable", `<img src="https://x.example/&#126;.png">`, []string{"https://x.example/~.png"}},
		{"NUL", `<img src="https://x.example/&#0;.png">`, []string{"https://x.example/\uFFFD.png"}},
		{"&times at the end", `<img src="https://x.example/p?a=1&times">`, []string{"https://x.example/p?a=1×"}},
		{"&times before a letter stays", `<img src="https://x.example/p?a=1&timesx=2&notit;">`, []string{"https://x.example/p?a=1&timesx=2&notit;"}},
		{"&amp without ;", `<img src="https://x.example/p&amp">`, []string{"https://x.example/p&"}},
		{"&AMP;", `<img src="https://x.example/p?a&AMP;b=1">`, []string{"https://x.example/p?a&b=1"}},
		{"a decoded src is remote: no srcset", `<img src="https://x.example/&copy;" srcset="` + a + `">`, []string{"https://x.example/©"}},
		{"a style with another reference", `<div style="background:url(` + a + `)&nbsp;">`, []string{a}},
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
		// The CSS standard's recovery, where the hand-written scanner took
		// nothing from the first and b from the second.
		{"url ended by the text", `<div style="background:url(` + a + `"><div style="background:url('` + b + `">`, []string{a, b}},
		{"quoted url ended by the text keeps its )", `<div style='background:url("https://x.example/a)'>`, []string{"https://x.example/a)"}},
		{"a comment after a quoted url ends the text", `<div style='background:url("` + a + `"/*) url(` + b + `) */)'>`, nil},
		{"a quoted bad url in a prelude ends the text", `<style>@media (x: url("` + a + `"/*) url(` + b + `) */)) {} .y{background:url(` + c + `)}</style>`, nil},
		{"a quoted bad url ends the text", `<style>.x{background:url("` + a + `" x)} .y{background:url(` + b + `)}</style>`, nil},
		{"escaped at-rule ends the text", `<style>.x{background:url(` + a + `)} @font\2d face{src:url(` + b + `)} .y{background:url(` + c + `)}</style>`, []string{a}},
		{"escaped property ends the text", `<div style="\2d -foo:url(` + a + `)">`, nil},
		{"escaped function ends the text", `<div style="background:u\72l(url(` + a + `))">`, nil},
		{"escaped selector read on", `<style>.sm\:w-full{background:url(` + a + `)}</style>`, []string{a}},
		{"a bad url's remnants", `<style>.x{background:url(https://x.example/ a; y:url(` + b + `)} .y{background:url(` + a + `)}</style>`, []string{a}},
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

// The scan is linear for every input: on inputs built to make a
// rescanning tokenizer quadratic, sixteen times the input takes about
// sixteen times as long, never the 256 a quadratic scan would. The
// tokenizers are x/net/html's and tdewolff's, so their steps can't be
// counted, and allocations don't count a rescan: the test times them, in
// CPU time on the scan's own thread, which a loaded machine's wait for a
// core doesn't move as it moves the wall clock. Each case closes its tag,
// quote or element where the code it names runs only on a closed one. A
// busy sibling core or a cold cache still slows a run, so each size takes
// the best of five runs, interleaved, and a case fails only if three such
// comparisons all exceed the bound.
func TestURLsLinear(t *testing.T) {
	const small, large = 1 << 16, 1 << 20
	for _, tc := range []struct {
		name                string
		before, unit, after string
	}{
		{"unterminated quotes", "", `<a b="`, ""},
		{"quotes closed late", `<img x="`, `'`, `">`},
		{"< runs", "", "<", ""},
		{"</ runs", "", "</", ""},
		{"<! runs", "", "<!", ""},
		{"<!-- runs", "", "<!--", ""},
		{"tag starts", "", "<a", ""},
		{"attributes", "<img ", "a=b ", ">"},
		{"distinct attributes", "<img ", "", ">"}, // built below
		{"repeated attributes", "<img ", `src="x" `, ">"},
		{"</scrip near-misses", "<script>", "</scrip", "</script>"},
		{"</script near-misses", "<script>", "</scripta", "</script>"},
		{"escaped script starts", "<script><!--", "<script>", "</script>"},
		{"escaped script ends", "<script><!--", "<script></script>", "</script>"},
		{"</style near-misses", "<style>", "</styl", "</style>"},
		{"nested comments", "", "<!--<!--", ""},
		{"comment dashes", "<!--", "--!>-", ""},
		{"nested templates", "", "<template>", ""},
		{"a megabyte of url(", "<style>", "url(", "</style>"},
		{"url( in an attribute", `<div style="`, "url(", `">`},
		{"url(' unterminated", "<style>", "url('", "</style>"},
		{"url( spaces", "<style>", "url(   ", "</style>"},
		{"url( escapes", "<style>", `url(\`, "</style>"},
		{"urls", "<style>", "url(x)", "</style>"},
		{"quoted urls", "<style>", `url("x")`, "</style>"},
		{"css comments", "<style>", "/*/", "</style>"},
		{"css strings", "<style>", `"\`, "</style>"},
		{"css escapes", "<style>", `\`, "</style>"},
		{"css numbers", "<style>", "1e", "</style>"},
		{"css unicode ranges", "<style>", "u+", "</style>"},
		{"at-rules", "<style>", "@a ", "</style>"},
		{"font-face", "<style>@font-face{", "{", "</style>"},
		{"custom properties", "<style>.x{", "--a:(;", "</style>"},
		{"nested preludes", "<style>@a ", "([{", "</style>"},
		{"ampersands", `<img src="https://x.example/`, "&a", `">`},
		{"numeric refs", `<img src="https://x.example/`, "&#1", `">`},
		{"long numeric refs", `<img src="https://x.example/`, "&#11111111", `">`},
		{"named refs", `<img src="https://x.example/`, "&quot;", `">`},
		{"legacy name prefixes", `<img src="https://x.example/`, "&timesb", `">`},
		{"srcset commas", `<img srcset="`, ",", `">`},
		{"pixel style", `<img width=1 src="https://x.example/a.png" style="`, "widt", `">`},
		{"many images", "", `<img src="https://x.example/a.png">`, ""},
		{"many backgrounds", "", `<td background="https://x.example/a.png">`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			build := func(n int) string {
				var body string
				if tc.unit == "" {
					var sb strings.Builder
					for i := 0; sb.Len() < n; i++ {
						fmt.Fprintf(&sb, "a%d ", i)
					}
					body = sb.String()
				} else {
					body = strings.Repeat(tc.unit, n/len(tc.unit)+1)
				}
				return tc.before + body[:n] + tc.after
			}
			in := [2]string{build(small), build(large)}
			runtime.LockOSThread() // a subtest is a goroutine of its own
			defer runtime.UnlockOSThread()
			var s, l time.Duration
			for range 3 {
				best := [2]time.Duration{1 << 62, 1 << 62}
				for range 5 {
					for i, html := range in {
						start := threadCPU(t)
						URLs(html)
						best[i] = min(best[i], threadCPU(t)-start)
					}
				}
				s, l = best[0], best[1]
				if l <= 64*s+5*time.Millisecond {
					return
				}
			}
			t.Errorf("%v for %d bytes, %v for %d", s, small, l, large)
		})
	}
}

// threadCPU is the CPU time the calling thread has had, user and system;
// the caller holds its thread (runtime.LockOSThread), or the goroutine
// could move between the readings. It is clock_gettime's thread clock,
// which brings the count up to date as it reads: getrusage's moves only
// at the scheduler's tick.
func threadCPU(t *testing.T) time.Duration {
	t.Helper()
	const clockThreadCPUTime = 3 // Linux's CLOCK_THREAD_CPUTIME_ID, which syscall doesn't name
	var ts syscall.Timespec
	if _, _, errno := syscall.Syscall(syscall.SYS_CLOCK_GETTIME, clockThreadCPUTime, uintptr(unsafe.Pointer(&ts)), 0); errno != 0 {
		t.Fatal(errno)
	}
	return time.Duration(ts.Nano())
}

// No input panics the scan or makes it answer what it never takes.
func FuzzURLs(f *testing.F) {
	for _, s := range []string{
		`<img src="` + a + `" srcset="` + b + `">`,
		`<style>@font-face{src:url(` + a + `)} .x{background:url("` + b + `")}</style>`,
		`<div style="--x:url(` + a + `);background:url(` + b + `">`,
		`<template><img src="` + a + `"></template><script><!--<script></script>`,
		`<svg><style/></svg><noscript><select><math><![CDATA[x]]>`,
		`<div style='background:url("` + a + `"/*) url(` + b + `) */)'>`,
		`<img src="https://x.example/&#x110061;&timesx;&copy">`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, html string) {
		got := URLs(html)
		if len(got) > MaxURLs {
			t.Fatalf("%d URLs", len(got))
		}
		seen := map[string]bool{}
		for _, u := range got {
			if !takeable(u) || seen[u] {
				t.Fatalf("took %q", u)
			}
			seen[u] = true
		}
	})
}
