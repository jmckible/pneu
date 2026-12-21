package attention

import (
	"strconv"
	"strings"
	"unicode"

	cssinput "github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/css"
	"golang.org/x/net/html"
)

// htmlText is the visible text of an HTML body, at most max runes, for
// the model's input when a message has no plain part (docs/attention.md
// "As built: text for HTML-only mail"). It is extraction, not
// sanitizing: what it returns is text, never markup, and goes only into
// the input's body string, which Input.Encode bounds and cleans.
//
// The markup is read by x/net/html's tokenizer, inline style by
// tdewolff's CSS parser; there is no tree builder. Skipped are the
// elements a reader never sees (skipped), and any element with the
// hidden attribute or an inline style that hides it (cssHides): hidden
// text is how mail talks to a classifier. Without a tree builder, which
// element an end tag closes is a guess; the guesses here only ever keep
// a hidden element open longer than a browser would, never close it
// sooner (closeTag), so where they are wrong text is lost, not hidden
// text shown. Where the tokenizer itself can't follow a browser (foreign
// content, an escaped script), or the nesting passes maxHTMLDepth, the
// text ends there, keeping what came before.
//
// Linear in its input: maxHTMLScan bytes are read at most, and each tag
// costs at most maxHTMLDepth steps of the stack.
func htmlText(src string, max int) string {
	if len(src) > maxHTMLScan {
		src = src[:maxHTMLScan]
	}
	z := html.NewTokenizer(strings.NewReader(src))
	st := &openStack{count: map[string]int{}}
	o := &textOut{max: max}
	raw := "" // the raw-text element whose start tag came just before
	for !o.full() {
		tt := z.Next()
		after := raw
		raw = ""
		switch tt {
		case html.ErrorToken:
			return o.String()
		case html.TextToken:
			// x/net/html v0.65.0 can end a script that entered the
			// escaped state ("<!--") at a </script> a browser doesn't
			// (golang/go#84270; prefetch's scan has the same guard), and
			// read the rest of the script as markup and text.
			if after == "script" && strings.Contains(string(z.Raw()), "<!--") {
				return o.String()
			}
			head := st.top() == "head"
			if st.hidden > 0 && !head {
				continue
			}
			text := z.Text() // once: Text consumes the token's text
			if head && !htmlSpace(text) {
				st.pop() // text closes an open head, as a browser's does
			}
			if st.hidden == 0 {
				o.text(string(text))
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			// A self-closing flag on an HTML element is ignored by a
			// browser: <div hidden/> opens a hidden div.
			name, hasAttr := z.TagName()
			n := string(name)
			hides, open := false, false
			if hasAttr {
				hides, open = attrsHide(z)
			}
			if n == "svg" || n == "math" {
				return o.String()
			}
			if st.top() == "head" && !inHead[n] {
				st.pop()
			}
			if n == "html" || n == "body" {
				// Never open here. A hidden one hides everything, the
				// text before it too: a later <html> or <body> lends the
				// first its attributes.
				if hides {
					return ""
				}
				continue
			}
			st.implied(n)
			if st.hidden == 0 && !hides {
				o.boundary(n)
			}
			if void[n] {
				continue
			}
			// A closed details shows only its summary; this loses that
			// too, and keeps its line break.
			closed := n == "details" && !open
			if !st.push(n, hides || closed || skipped[n]) {
				return o.String()
			}
			raw = n
		case html.EndTagToken:
			name, _ := z.TagName()
			n := string(name)
			if st.hidden == 0 {
				o.boundary(n) // </br> is a <br> to a browser too
			}
			st.closeTag(n)
		}
	}
	return o.String()
}

const (
	// maxHTMLScan bounds the markup read, so the time spent on a body
	// whose text is all hidden is bounded too.
	maxHTMLScan = 1 << 20
	// maxHTMLDepth bounds the stack of open elements; deeper, the text
	// ends.
	maxHTMLDepth = 512
)

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

var (
	// skipped are elements whose text a reader never sees.
	skipped = set("script", "style", "template", "head", "title", "noscript", "iframe", "noembed", "noframes")
	// void elements have no end tag and are never open.
	void = set("area", "base", "basefont", "bgsound", "br", "col", "embed", "frame", "hr", "img", "input", "keygen", "link", "meta", "param", "source", "track", "wbr")
	// inHead are the start tags an open head takes; any other closes it.
	inHead = set("base", "basefont", "bgsound", "link", "meta", "title", "noscript", "script", "style", "template", "head", "html")
	// blocks break the line before and after them.
	blocks = set("address", "article", "aside", "blockquote", "br", "caption", "center", "dd", "details", "dialog", "dir", "div", "dl", "dt",
		"fieldset", "figcaption", "figure", "footer", "form", "h1", "h2", "h3", "h4", "h5", "h6", "header", "hgroup", "hr", "legend", "li",
		"listing", "main", "menu", "nav", "ol", "p", "plaintext", "pre", "search", "section", "summary", "table", "tbody", "tfoot", "thead",
		"tr", "ul", "xmp")
	// cells are separated by a space.
	cells = set("td", "th")
	// closesP are the start tags that close an open p in a browser (in
	// no-quirks mode table would too; mail is often in quirks mode).
	closesP = set("address", "article", "aside", "blockquote", "center", "details", "dialog", "dir", "div", "dl", "dd", "dt", "fieldset",
		"figcaption", "figure", "footer", "form", "h1", "h2", "h3", "h4", "h5", "h6", "header", "hgroup", "hr", "li", "listing", "main",
		"menu", "nav", "ol", "p", "plaintext", "pre", "search", "section", "summary", "ul", "xmp")
	// impliedEnd are the elements a browser closes on its own when an
	// element under them is closed ("generate implied end tags").
	impliedEnd = set("dd", "dt", "li", "optgroup", "option", "p", "rb", "rp", "rt", "rtc")
	// formatting are the elements a browser closes by the adoption
	// agency algorithm.
	formatting = set("a", "b", "big", "code", "em", "font", "i", "nobr", "s", "small", "strike", "strong", "tt", "u")
	// special are the HTML standard's special elements: "any other end
	// tag" is ignored when one of them is open above its match.
	special = set("address", "applet", "area", "article", "aside", "base", "basefont", "bgsound", "blockquote", "body", "br", "button",
		"caption", "center", "col", "colgroup", "dd", "details", "dir", "div", "dl", "dt", "embed", "fieldset", "figcaption", "figure",
		"footer", "form", "frame", "frameset", "h1", "h2", "h3", "h4", "h5", "h6", "head", "header", "hgroup", "hr", "html", "iframe",
		"img", "input", "keygen", "li", "link", "listing", "main", "marquee", "menu", "meta", "nav", "noembed", "noframes", "noscript",
		"object", "ol", "p", "param", "plaintext", "pre", "script", "search", "section", "select", "source", "style", "summary",
		"table", "tbody", "td", "template", "textarea", "tfoot", "th", "thead", "title", "tr", "track", "ul", "wbr", "xmp")
)

// openStack is the elements open, innermost last, and how many of them
// are hidden (skipped or hidden by their attributes).
type openStack struct {
	open   []openElem
	count  map[string]int // open elements by name
	hidden int
}

type openElem struct {
	name   string
	hidden bool
}

func (s *openStack) top() string {
	if len(s.open) == 0 {
		return ""
	}
	return s.open[len(s.open)-1].name
}

// push opens an element; false past maxHTMLDepth.
func (s *openStack) push(name string, hidden bool) bool {
	if len(s.open) >= maxHTMLDepth {
		return false
	}
	s.open = append(s.open, openElem{name, hidden})
	s.count[name]++
	if hidden {
		s.hidden++
	}
	return true
}

func (s *openStack) pop() {
	e := s.open[len(s.open)-1]
	s.open = s.open[:len(s.open)-1]
	s.count[e.name]--
	if e.hidden {
		s.hidden--
	}
}

// implied closes what a start tag closes in a browser when it is the
// innermost element: an open p before a block, an li before an li, a dd
// or dt before either, an option before an option. Each is exactly what
// a browser does there, hidden or not.
func (s *openStack) implied(name string) {
	switch t := s.top(); {
	case closesP[name] && t == "p",
		name == "li" && t == "li",
		(name == "dd" || name == "dt") && (t == "dd" || t == "dt"),
		name == "option" && t == "option":
		s.pop()
	}
}

// closeTag closes the innermost open element named name, and everything
// open inside it, when a browser surely would. With nothing hidden open,
// any guess is safe, so it always does: closing too much can't reveal
// what isn't hidden. With something hidden open, it closes only when
// nothing between is hidden and each element between is one the
// browser's handling of this end tag closes too: for a template,
// anything; for the end tags that close what is open inside them
// (a block, a formatting element through the adoption agency, a table's
// parts), only the elements that close on their own (impliedEnd); for
// any other end tag, only elements that aren't special. Otherwise the
// end tag is ignored, and the hidden element stays open: text lost,
// never shown.
func (s *openStack) closeTag(name string) {
	if s.count[name] == 0 {
		return
	}
	i := len(s.open) - 1
	for s.open[i].name != name {
		i--
	}
	if s.hidden > 0 && name != "template" {
		other := !formatting[name] && !special[name]
		for _, e := range s.open[i+1:] {
			if e.hidden || (other && special[e.name]) || (!other && !impliedEnd[e.name]) {
				return
			}
		}
	}
	for len(s.open) > i {
		s.pop()
	}
}

// attrsHide reports whether a start tag's attributes hide it, a hidden
// attribute or a style that hides (cssHides), and whether it has open
// (a details without it is closed). The first of a repeated style
// counts, as a browser takes it.
func attrsHide(z *html.Tokenizer) (hides, open bool) {
	styled := false
	for more := true; more; {
		var k, v []byte
		k, v, more = z.TagAttr()
		switch string(k) {
		case "hidden":
			hides = true
		case "open":
			open = true
		case "style":
			if !styled {
				styled = true
				hides = hides || cssHides(string(v))
			}
		}
	}
	return hides, open
}

// cssHides reports whether an inline style hides its element's text:
// display none, visibility hidden or collapse, mso-hide all (Outlook's),
// a font size at or near zero (font-size or the font shorthand), opacity
// at or near zero, a transparent color, or a height or width at or near
// zero with overflow hidden or clipped. Later declarations win, and
// !important wins over them, as in a browser. Style sheets aren't
// applied: there is no CSS engine, so a class that hides is missed.
func cssHides(style string) bool {
	var display, visibility, mso, size, opacity, color, box, clip decl
	p := css.NewParser(cssinput.NewInputString(style), true)
	for range len(style) + 2 { // each round reads at least a token
		gt, _, data := p.Next()
		if gt == css.ErrorGrammar {
			if !p.HasParseError() {
				break
			}
			continue // a declaration that doesn't parse is dropped
		}
		if gt != css.DeclarationGrammar {
			continue
		}
		vals, important := cssValues(p.Values())
		if len(vals) == 0 {
			continue
		}
		first := cssUnescape(vals[0].Data)
		switch cssUnescape(data) {
		case "display":
			display.set(first == "none", important)
		case "visibility":
			visibility.set(first == "hidden" || first == "collapse", important)
		case "mso-hide":
			mso.set(first == "all", important)
		case "font-size":
			size.set(cssTiny(vals[0]), important)
		case "font":
			size.set(fontTiny(vals), important)
		case "opacity":
			opacity.set(cssFaint(vals[0]), important)
		case "color":
			color.set(cssClear(vals), important)
		case "height", "max-height", "width", "max-width":
			if cssTiny(vals[0]) {
				box.set(true, important)
			}
		case "overflow", "overflow-x", "overflow-y":
			clip.set(first == "hidden" || first == "clip", important)
		}
	}
	return display.on || visibility.on || mso.on || size.on || opacity.on || color.on || (box.on && clip.on)
}

// decl is one property's effect so far.
type decl struct{ on, important bool }

func (d *decl) set(on, important bool) {
	if important || !d.important {
		*d = decl{on, important}
	}
}

// cssValues is a declaration's value tokens without whitespace and
// without a trailing !important, which it reports.
func cssValues(tokens []css.Token) ([]css.Token, bool) {
	var out []css.Token
	for _, t := range tokens {
		if t.TokenType != css.WhitespaceToken {
			out = append(out, t)
		}
	}
	if n := len(out); n >= 2 && out[n-2].TokenType == css.DelimToken && string(out[n-2].Data) == "!" &&
		out[n-1].TokenType == css.IdentToken && cssUnescape(out[n-1].Data) == "important" {
		return out[:n-2], true
	}
	return out, false
}

// tinyAt is the size at or below which a length hides text, by unit
// (a unitless number is px, as quirks mode reads it); a unit not here
// hides only at zero or below.
var tinyAt = map[string]float64{
	"": 1, "px": 1, "pt": 1, "q": 1, "%": 10,
	"em": 0.1, "rem": 0.1, "ex": 0.2, "ch": 0.2, "cap": 0.2, "ic": 0.1, "lh": 0.1, "rlh": 0.1,
	"mm": 0.3, "cm": 0.03, "in": 0.01, "pc": 0.1,
	"vw": 0.1, "vh": 0.1, "vmin": 0.1, "vmax": 0.1,
}

// cssTiny: a length token at or near zero.
func cssTiny(t css.Token) bool {
	switch t.TokenType {
	case css.NumberToken, css.DimensionToken, css.PercentageToken:
	default:
		return false
	}
	n, unit, ok := cssNumber(cssUnescape(t.Data))
	if !ok {
		return false
	}
	if at, known := tinyAt[unit]; known {
		return n <= at
	}
	return n <= 0
}

// fontTiny: the font shorthand's size is at or near zero. The size is
// its first length or percentage, or a bare 0 (a weight is never 0).
func fontTiny(vals []css.Token) bool {
	for _, t := range vals {
		switch t.TokenType {
		case css.DimensionToken, css.PercentageToken:
			return cssTiny(t)
		case css.NumberToken:
			if n, _, ok := cssNumber(cssUnescape(t.Data)); ok && n == 0 {
				return true
			}
		case css.DelimToken:
			if string(t.Data) == "/" {
				return false
			}
		}
	}
	return false
}

// cssFaint: an opacity at or below a tenth.
func cssFaint(t css.Token) bool {
	n, unit, ok := cssNumber(cssUnescape(t.Data))
	switch {
	case !ok:
		return false
	case t.TokenType == css.NumberToken:
		return n <= 0.1
	case t.TokenType == css.PercentageToken && unit == "%":
		return n <= 10
	}
	return false
}

// cssClear: a color with no alpha: transparent, #rgb0 or #rrggbb00, or an
// rgb()/hsl() family function whose alpha is zero.
func cssClear(vals []css.Token) bool {
	t := vals[0]
	switch t.TokenType {
	case css.IdentToken:
		return cssUnescape(t.Data) == "transparent"
	case css.HashToken:
		h := strings.ToLower(string(t.Data))
		return len(h) == 5 && h[4] == '0' || len(h) == 9 && h[7:] == "00"
	case css.FunctionToken:
		switch cssUnescape(t.Data) {
		case "rgb(", "rgba(", "hsl(", "hsla(", "hwb(", "lab(", "lch(", "oklab(", "oklch(":
		default:
			return false
		}
		var nums []css.Token
		slash := false
		for _, a := range vals[1:] {
			switch a.TokenType {
			case css.RightParenthesisToken:
				if len(nums) == 0 || !slash && len(nums) != 4 {
					return false
				}
				n, _, ok := cssNumber(cssUnescape(nums[len(nums)-1].Data))
				return ok && n <= 0
			case css.NumberToken, css.PercentageToken, css.DimensionToken:
				nums = append(nums, a)
			case css.DelimToken:
				slash = slash || string(a.Data) == "/"
			}
		}
	}
	return false
}

// cssNumber splits a numeric token's text into its number and its unit,
// lowercased.
func cssNumber(s string) (float64, string, bool) {
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.') {
		i++
	}
	if i+1 < len(s) && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if s[j] == '+' || s[j] == '-' {
			j++
		}
		if j < len(s) && s[j] >= '0' && s[j] <= '9' {
			for i = j; i < len(s) && s[i] >= '0' && s[i] <= '9'; i++ {
			}
		}
	}
	n, err := strconv.ParseFloat(s[:i], 64)
	if err != nil {
		return 0, "", false
	}
	return n, strings.ToLower(s[i:]), true
}

// cssUnescape is a CSS identifier's text with its escapes decoded (a
// backslash and up to six hex digits and one whitespace, or a backslash
// and any other character), lowercased: d\isplay is display to a
// browser.
func cssUnescape(b []byte) string {
	s := string(b)
	if !strings.Contains(s, `\`) {
		return strings.ToLower(s)
	}
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			out.WriteByte(s[i])
			continue
		}
		i++
		j := i
		for j < len(s) && j-i < 6 && isHex(s[j]) {
			j++
		}
		if j == i {
			out.WriteByte(s[i])
			continue
		}
		r, _ := strconv.ParseUint(s[i:j], 16, 32)
		if r == 0 || r > unicode.MaxRune || r >= 0xd800 && r <= 0xdfff {
			r = unicode.ReplacementChar
		}
		out.WriteRune(rune(r))
		if j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\n' || s[j] == '\r' || s[j] == '\f') {
			j++
		}
		i = j - 1
	}
	return strings.ToLower(out.String())
}

func isHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

// htmlSpace: only the HTML standard's ASCII whitespace.
func htmlSpace(b []byte) bool {
	for _, c := range b {
		if c != ' ' && c != '\t' && c != '\n' && c != '\f' && c != '\r' {
			return false
		}
	}
	return true
}

// textOut collects the text, a rune budget at most: whitespace runs
// collapse to one space, block boundaries to one line break, nothing
// leading, and no control or format character (a zero-width preheader
// pad) is kept or counted.
type textOut struct {
	b          strings.Builder
	n, max     int
	space, brk bool
}

func (o *textOut) full() bool { return o.n >= o.max }

func (o *textOut) String() string { return o.b.String() }

// boundary marks what a tag named n puts between texts.
func (o *textOut) boundary(n string) {
	switch {
	case blocks[n]:
		o.brk = true
	case cells[n]:
		o.space = true
	}
}

func (o *textOut) text(s string) {
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			o.space = true
			continue
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			continue
		}
		if o.n > 0 {
			switch {
			case o.brk:
				o.put('\n')
			case o.space:
				o.put(' ')
			}
		}
		o.brk, o.space = false, false
		o.put(r)
		if o.full() {
			return
		}
	}
}

func (o *textOut) put(r rune) {
	if o.full() {
		return
	}
	o.b.WriteRune(r)
	o.n++
}
