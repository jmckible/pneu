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
// costs at most twice maxHTMLDepth steps of the stack.
func htmlText(src string, max int) string {
	return scanHTML(src, max, &openStack{count: map[string]int{}})
}

// scanHTML is htmlText over an empty stack, whose steps a test reads.
func scanHTML(src string, max int, st *openStack) string {
	if len(src) > maxHTMLScan {
		src = src[:maxHTMLScan]
	}
	z := html.NewTokenizer(strings.NewReader(src))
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
	// closesP are the start tags that always close an open p in a
	// browser. Not form: a second <form> is ignored while one is open.
	// Not table: in quirks mode, which mail often is, it doesn't.
	closesP = set("address", "article", "aside", "blockquote", "center", "details", "dialog", "dir", "div", "dl", "dd", "dt", "fieldset",
		"figcaption", "figure", "footer", "h1", "h2", "h3", "h4", "h5", "h6", "header", "hgroup", "hr", "li", "listing", "main",
		"menu", "nav", "ol", "p", "plaintext", "pre", "search", "section", "summary", "ul", "xmp")
	// blockEnd are the end tags a browser handles by closing the
	// elements that close on their own, then the block, when it is in
	// scope.
	blockEnd = set("address", "article", "aside", "blockquote", "center", "details", "dialog", "dir", "div", "dl", "fieldset",
		"figcaption", "figure", "footer", "header", "hgroup", "listing", "main", "menu", "nav", "ol", "pre", "search", "section",
		"summary", "ul")
)

// openStack is the elements open, innermost last, and how many of them
// are hidden (skipped or hidden by their attributes).
type openStack struct {
	open   []openElem
	count  map[string]int // open elements by name
	hidden int
	steps  int // elements pushed, popped or looked at: what maxHTMLDepth bounds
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
	s.steps++
	s.open = append(s.open, openElem{name, hidden})
	s.count[name]++
	if hidden {
		s.hidden++
	}
	return true
}

func (s *openStack) pop() {
	s.steps++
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
// what isn't hidden. With something hidden open, it closes only the
// innermost element, and only when the end tag names it exactly, which
// a browser does too; or for </template>, which a browser closes
// whatever is open inside it; or for a block's end tag (blockEnd) when
// all that is open inside the block is p, li, dd or dt, none of them
// hidden, which a browser closes for it ("generate implied end tags",
// the block being in scope). Any other end tag is ignored, and what is
// hidden stays hidden: a browser may keep open what this would close
// (<span hidden><b><p>A</b></span>B leaves the p open in the span), so
// text is lost, never shown.
func (s *openStack) closeTag(name string) {
	if s.count[name] == 0 {
		return
	}
	i := len(s.open) - 1
	for s.open[i].name != name {
		s.steps++
		i--
	}
	if s.hidden > 0 && i != len(s.open)-1 && name != "template" {
		if !blockEnd[name] {
			return
		}
		for _, e := range s.open[i+1:] {
			s.steps++
			if e.hidden || !(e.name == "p" || e.name == "li" || e.name == "dd" || e.name == "dt") {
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
// at or near zero, a transparent colour, or a height or width at or near
// zero with overflow hidden or clipped on either axis. Each property's
// last declaration wins, and !important wins over the rest, as in a
// browser. A value of one of these properties that isn't read here in
// full counts as hiding: a keyword not on its list, a function (calc,
// var, min and the rest; only colour's rgb() family is read), a
// backslash escape, a shorthand that doesn't parse. So an unknown value
// never clears an earlier hide, and where a browser might hide, this
// does. Style sheets aren't applied: there is no CSS engine, so a class
// that hides is missed.
func cssHides(style string) bool {
	var display, visibility, mso, size, opacity, color decl
	var height, maxHeight, width, maxWidth, clipX, clipY decl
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
		known := cssPlain(vals) // no escape, no function but rgb()'s family
		switch cssUnescape(data) {
		case "display":
			display.set(!known || displayHides(vals), important)
		case "visibility":
			visibility.set(!known || !oneIdent(vals, visibilityShows), important)
		case "mso-hide":
			mso.set(!known || !oneIdent(vals, msoShows), important)
		case "font-size":
			size.set(!known || sizeHides(vals), important)
		case "font":
			size.set(fontHides(vals), important) // its family may be escaped
		case "opacity":
			opacity.set(!known || opacityHides(vals), important)
		case "color":
			color.set(!known || colorHides(vals), important)
		case "height":
			height.set(!known || boxTiny(vals), important)
		case "max-height":
			maxHeight.set(!known || boxTiny(vals), important)
		case "width":
			width.set(!known || boxTiny(vals), important)
		case "max-width":
			maxWidth.set(!known || boxTiny(vals), important)
		case "overflow":
			x, y := overflowClips(vals)
			clipX.set(!known || x, important)
			clipY.set(!known || y, important)
		case "overflow-x":
			x, y := overflowClips(vals)
			clipX.set(!known || x || y || len(vals) != 1, important)
		case "overflow-y":
			x, y := overflowClips(vals)
			clipY.set(!known || x || y || len(vals) != 1, important)
		}
	}
	tiny := height.on || maxHeight.on || width.on || maxWidth.on
	return display.on || visibility.on || mso.on || size.on || opacity.on || color.on || (tiny && (clipX.on || clipY.on))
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

// cssPlain: a value this reads in full may be judged; one with a
// backslash escape, or a function other than the rgb() family's, isn't.
// An empty value isn't either: a browser drops it, keeping the earlier.
func cssPlain(vals []css.Token) bool {
	if len(vals) == 0 {
		return false
	}
	for _, t := range vals {
		if strings.IndexByte(string(t.Data), '\\') >= 0 {
			return false
		}
		if t.TokenType == css.FunctionToken && !colorFuncs[strings.ToLower(string(t.Data))] {
			return false
		}
	}
	return true
}

var (
	// cssGlobal are the keywords every property takes; none hides here
	// (an element inheriting a hidden parent's value is hidden already).
	cssGlobal = set("inherit", "initial", "unset", "revert", "revert-layer")
	// displayShows are display's keywords other than none.
	displayShows = set("block", "inline", "inline-block", "flex", "inline-flex", "grid", "inline-grid", "table", "inline-table",
		"table-row", "table-cell", "table-row-group", "table-header-group", "table-footer-group", "table-column",
		"table-column-group", "table-caption", "list-item", "flow", "flow-root", "contents", "run-in", "ruby", "ruby-base",
		"ruby-text", "ruby-base-container", "ruby-text-container", "math", "-webkit-box", "-webkit-inline-box", "-ms-flexbox",
		"-ms-inline-flexbox", "-moz-box", "-moz-inline-box")
	visibilityShows = set("visible")
	msoShows        = set("none")
	// sizeKeywords are font-size's keywords; none is near zero.
	sizeKeywords = set("xx-small", "x-small", "small", "medium", "large", "x-large", "xx-large", "xxx-large", "larger", "smaller", "math")
	// fontPrefix are the font shorthand's keywords before its size:
	// style, variant, weight and width.
	fontPrefix = set("normal", "italic", "oblique", "small-caps", "bold", "bolder", "lighter", "ultra-condensed", "extra-condensed",
		"condensed", "semi-condensed", "semi-expanded", "expanded", "extra-expanded", "ultra-expanded")
	// fontSystem are the font shorthand's system fonts, a whole value.
	fontSystem = set("caption", "icon", "menu", "message-box", "small-caption", "status-bar")
	// boxShows are a length's keywords for height, width and their max-.
	boxShows = set("auto", "none", "fit-content", "min-content", "max-content", "stretch", "-webkit-fill-available", "-moz-available")
	// overflowShows are overflow's keywords that don't clip.
	overflowShows = set("visible", "auto", "scroll", "overlay")
	// colorFuncs are the colour functions colorHides reads.
	colorFuncs = set("rgb(", "rgba(", "hsl(", "hsla(", "hwb(", "lab(", "lch(", "oklab(", "oklch(")
	// colorNames are CSS's named colours (transparent apart) and
	// currentcolor.
	colorNames = set("currentcolor", "aliceblue", "antiquewhite", "aqua", "aquamarine", "azure", "beige", "bisque", "black",
		"blanchedalmond", "blue", "blueviolet", "brown", "burlywood", "cadetblue", "chartreuse", "chocolate", "coral",
		"cornflowerblue", "cornsilk", "crimson", "cyan", "darkblue", "darkcyan", "darkgoldenrod", "darkgray", "darkgreen",
		"darkgrey", "darkkhaki", "darkmagenta", "darkolivegreen", "darkorange", "darkorchid", "darkred", "darksalmon",
		"darkseagreen", "darkslateblue", "darkslategray", "darkslategrey", "darkturquoise", "darkviolet", "deeppink",
		"deepskyblue", "dimgray", "dimgrey", "dodgerblue", "firebrick", "floralwhite", "forestgreen", "fuchsia", "gainsboro",
		"ghostwhite", "gold", "goldenrod", "gray", "green", "greenyellow", "grey", "honeydew", "hotpink", "indianred", "indigo",
		"ivory", "khaki", "lavender", "lavenderblush", "lawngreen", "lemonchiffon", "lightblue", "lightcoral", "lightcyan",
		"lightgoldenrodyellow", "lightgray", "lightgreen", "lightgrey", "lightpink", "lightsalmon", "lightseagreen",
		"lightskyblue", "lightslategray", "lightslategrey", "lightsteelblue", "lightyellow", "lime", "limegreen", "linen",
		"magenta", "maroon", "mediumaquamarine", "mediumblue", "mediumorchid", "mediumpurple", "mediumseagreen",
		"mediumslateblue", "mediumspringgreen", "mediumturquoise", "mediumvioletred", "midnightblue", "mintcream", "mistyrose",
		"moccasin", "navajowhite", "navy", "oldlace", "olive", "olivedrab", "orange", "orangered", "orchid", "palegoldenrod",
		"palegreen", "paleturquoise", "palevioletred", "papayawhip", "peachpuff", "peru", "pink", "plum", "powderblue", "purple",
		"rebeccapurple", "red", "rosybrown", "royalblue", "saddlebrown", "salmon", "sandybrown", "seagreen", "seashell", "sienna",
		"silver", "skyblue", "slateblue", "slategray", "slategrey", "snow", "springgreen", "steelblue", "tan", "teal", "thistle",
		"tomato", "turquoise", "violet", "wheat", "white", "whitesmoke", "yellow", "yellowgreen")
)

// oneIdent: the value is one keyword, from shows or a global one.
func oneIdent(vals []css.Token, shows map[string]bool) bool {
	if len(vals) != 1 || vals[0].TokenType != css.IdentToken {
		return false
	}
	k := cssUnescape(vals[0].Data)
	return shows[k] || cssGlobal[k]
}

// displayHides: none, or anything but display's other keywords.
func displayHides(vals []css.Token) bool {
	if oneIdent(vals, nil) {
		return false
	}
	for _, t := range vals {
		if t.TokenType != css.IdentToken || !displayShows[cssUnescape(t.Data)] {
			return true
		}
	}
	return false
}

// sizeHides: a font-size at or near zero, or not one this reads.
func sizeHides(vals []css.Token) bool {
	if len(vals) != 1 {
		return true
	}
	if t := vals[0]; t.TokenType == css.IdentToken {
		return !oneIdent(vals, sizeKeywords)
	}
	return cssTiny(vals[0])
}

// fontHides: the font shorthand's size is at or near zero, or the value
// doesn't read as [style variant weight width]* size[/line-height]
// family, a system font or a global keyword. A function anywhere, or an
// escape before the family, is a value not read; the family alone may
// hold escapes (CJK font names are often written so).
func fontHides(vals []css.Token) bool {
	if oneIdent(vals, fontSystem) {
		return false
	}
	head := fontSizeAt(vals) // the last token before the family
	if head+1 < len(vals) && vals[head+1].TokenType == css.DelimToken && string(vals[head+1].Data) == "/" {
		head += 2 // and its line height
	}
	for j, t := range vals {
		if t.TokenType == css.FunctionToken || j <= head && strings.IndexByte(string(t.Data), '\\') >= 0 {
			return true
		}
	}
	i := fontSizeAt(vals)
	if i == len(vals) {
		return true // no size
	}
	t := vals[i]
	switch t.TokenType {
	case css.IdentToken:
		if !sizeKeywords[cssUnescape(t.Data)] {
			return true
		}
	case css.NumberToken:
		n, _, ok := cssNumber(cssUnescape(t.Data))
		return !ok || n <= 0
	case css.DimensionToken, css.PercentageToken:
		if cssTiny(t) {
			return true
		}
	default:
		return true
	}
	return i+1 == len(vals) // a size with no family doesn't parse
}

// fontSizeAt is the index of the font shorthand's size: the first token
// after its style, variant, weight and width; len(vals) with none.
func fontSizeAt(vals []css.Token) int {
	i := 0
	for ; i < len(vals) && i < 5; i++ {
		t := vals[i]
		if t.TokenType == css.IdentToken && fontPrefix[cssUnescape(t.Data)] {
			// oblique may take an angle.
			if cssUnescape(t.Data) == "oblique" && i+1 < len(vals) && vals[i+1].TokenType == css.DimensionToken {
				if _, unit, ok := cssNumber(cssUnescape(vals[i+1].Data)); ok && (unit == "deg" || unit == "grad" || unit == "rad" || unit == "turn") {
					i++
				}
			}
			continue
		}
		if t.TokenType == css.NumberToken {
			// A weight is 1 to 1000; a bare 0 is the size.
			if n, _, ok := cssNumber(cssUnescape(t.Data)); ok && n >= 1 && n <= 1000 {
				continue
			}
		}
		break
	}
	return i
}

// opacityHides: an opacity at or below a tenth, or not one this reads.
func opacityHides(vals []css.Token) bool {
	if oneIdent(vals, nil) {
		return false
	}
	if len(vals) != 1 {
		return true
	}
	t := vals[0]
	n, unit, ok := cssNumber(cssUnescape(t.Data))
	switch {
	case !ok:
		return true
	case t.TokenType == css.NumberToken:
		return n <= 0.1
	case t.TokenType == css.PercentageToken && unit == "%":
		return n <= 10
	}
	return true
}

// boxTiny: a height or width at or near zero, or not one this reads.
func boxTiny(vals []css.Token) bool {
	if len(vals) != 1 {
		return true
	}
	if vals[0].TokenType == css.IdentToken {
		return !oneIdent(vals, boxShows)
	}
	return cssTiny(vals[0])
}

// overflowClips: whether overflow's value clips each axis (one keyword
// for both, or x then y); anything not read clips both.
func overflowClips(vals []css.Token) (x, y bool) {
	clips := func(t css.Token) bool {
		return t.TokenType != css.IdentToken || !oneIdent([]css.Token{t}, overflowShows)
	}
	switch len(vals) {
	case 1:
		c := clips(vals[0])
		return c, c
	case 2:
		return clips(vals[0]), clips(vals[1])
	}
	return true, true
}

// tinyAt is the size at or below which a length hides text, by unit
// (a unitless number is px, as quirks mode reads it).
var tinyAt = map[string]float64{
	"": 1, "px": 1, "pt": 1, "q": 1, "%": 10,
	"em": 0.1, "rem": 0.1, "ex": 0.2, "ch": 0.2, "cap": 0.2, "ic": 0.1, "lh": 0.1, "rlh": 0.1,
	"mm": 0.3, "cm": 0.03, "in": 0.01, "pc": 0.1,
	"vw": 0.1, "vh": 0.1, "vmin": 0.1, "vmax": 0.1,
}

// cssTiny: a length token at or near zero, or one this doesn't read (a
// unit not in tinyAt, a token that isn't a number).
func cssTiny(t css.Token) bool {
	switch t.TokenType {
	case css.NumberToken, css.DimensionToken, css.PercentageToken:
	default:
		return true
	}
	n, unit, ok := cssNumber(cssUnescape(t.Data))
	if !ok {
		return true
	}
	at, known := tinyAt[unit]
	return !known || n <= at
}

// colorHides: a colour with no alpha (transparent, #rgb0, #rrggbb00, an
// rgb() family function with alpha zero), or one this doesn't read: a
// keyword that isn't a named colour, a hex of another length, a function
// whose arguments aren't plain numbers.
func colorHides(vals []css.Token) bool {
	t := vals[0]
	switch t.TokenType {
	case css.IdentToken:
		return len(vals) != 1 || !oneIdent(vals, colorNames)
	case css.HashToken:
		h := strings.ToLower(string(t.Data))
		if len(vals) != 1 || len(h) < 1 || h[0] != '#' {
			return true
		}
		for i := 1; i < len(h); i++ {
			if !isHex(h[i]) {
				return true
			}
		}
		switch len(h) {
		case 4, 7:
			return false
		case 5:
			return h[4] == '0'
		case 9:
			return h[7:] == "00"
		}
		return true
	case css.FunctionToken:
		var nums []css.Token
		slash := false
		for j, a := range vals[1:] {
			switch a.TokenType {
			case css.RightParenthesisToken:
				if j+2 != len(vals) || len(nums) < 3 {
					return true
				}
				if !slash && len(nums) != 4 {
					return false // no alpha: opaque
				}
				n, _, ok := cssNumber(cssUnescape(nums[len(nums)-1].Data))
				return !ok || n <= 0
			case css.NumberToken, css.PercentageToken, css.DimensionToken:
				nums = append(nums, a)
			case css.CommaToken:
			case css.DelimToken:
				if string(a.Data) != "/" {
					return true
				}
				slash = true
			case css.IdentToken:
				if cssUnescape(a.Data) != "none" {
					return true
				}
				nums = append(nums, a)
			default:
				return true
			}
		}
	}
	return true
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
