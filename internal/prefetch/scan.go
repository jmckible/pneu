package prefetch

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/css"
	"golang.org/x/net/html"
)

// MaxURLs is the most URLs URLs answers: the scan ends at the hundredth.
const MaxURLs = 100

// maxURLBytes is the longest URL taken (imgproxy's contract).
const maxURLBytes = 2048

// URLs is the https image URLs a message's HTML body names where the
// page's frame would load them (docs/trackers.md, "Settled for 4d", the
// tokenizer): distinct, in document order, at most MaxURLs. The markup is
// read by x/net/html's tokenizer and CSS by tdewolff's lexer, so tags,
// attributes, character references, raw text and CSS tokens are each
// read as the standard reads them; what is kept here is only which of
// them the page would load. It never reads an href. Where the tokenizer
// can't match the browser's parse, the scan ends there, keeping what it
// found before: a miss waits for a click, a URL the page never loads
// would be a fetch the contract forbids.
func URLs(body string) []string {
	s := &scanner{seen: map[string]bool{}}
	z := html.NewTokenizer(strings.NewReader(body))
	template := 0 // depth of open <template>s, whose contents are inert
	raw := ""     // the raw-text element whose start tag came just before
	var styleText *string
	for !s.full() {
		tt := z.Next()
		after := raw
		raw = ""
		pending := styleText
		styleText = nil
		switch tt {
		case html.ErrorToken:
			// The input ended, inside a tag or not: a tag it ends inside
			// gives nothing, nor a <style> it ends inside.
			return s.out
		case html.TextToken:
			switch after {
			case "script":
				// x/net/html v0.65.0 leaves the escaped state on "<"
				// followed by anything but "/" or a letter (token.go's
				// scriptDataEscapedLessThanSign goes to scriptData, where
				// the standard stays escaped), so in
				// <script><!--< <script></script><img src=…></script>
				// it ends the script at the first </script> where a
				// browser doesn't. Any script that enters the escaped
				// state may be misread: end the scan. When x/net fixes
				// it (golang/go#84270), this and TestURLs's "escaped script"
				// cases go.
				if strings.Contains(string(z.Raw()), "<!--") {
					return s.out
				}
			case "style":
				if template == 0 {
					t := string(z.Text())
					styleText = &t // read only once its end tag comes
				}
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			// A self-closing flag on any of these is ignored by a browser.
			name, hasAttr := z.TagName()
			switch n := string(name); n {
			case "svg", "math", "noscript", "select":
				// Foreign content (CDATA, a self-closing <style>, raw
				// text that isn't), a <noscript> the frame's parser reads
				// as markup (scripting is off) and whose end tag a table
				// inside can swallow, and a <select>, whose parse
				// ignores or moves the tags inside it: each needs the
				// tree builder, which the scan doesn't have.
				return s.out
			case "template":
				template++
				continue
			case "script", "style":
				raw = n
			}
			if template == 0 && hasAttr {
				s.element(string(name), readAttrs(z))
			}
		case html.EndTagToken:
			// The tokenizer reads an end tag's attributes, quotes and all,
			// and they give nothing.
			name, _ := z.TagName()
			switch string(name) {
			case "style":
				if pending != nil {
					s.css(*pending)
				}
			case "template":
				if template > 0 {
					template--
				}
			}
		}
	}
	return s.out
}

// scanner is one URLs call.
type scanner struct {
	out  []string
	seen map[string]bool
}

// full: the scan has its MaxURLs.
func (s *scanner) full() bool { return len(s.out) >= MaxURLs }

// take keeps u if it is a URL the scan takes: https://, at most
// maxURLBytes of valid UTF-8, no ASCII whitespace or control.
func (s *scanner) take(u string) {
	if s.full() || !takeable(u) || s.seen[u] {
		return
	}
	s.seen[u] = true
	s.out = append(s.out, u)
}

func takeable(u string) bool {
	if len(u) > maxURLBytes || !hasPrefixFold(u, "https://") || !utf8.ValidString(u) {
		return false
	}
	for i := 0; i < len(u); i++ {
		if c := u[i]; c <= ' ' || c == 0x7f {
			return false
		}
	}
	return true
}

// hasPrefixFold: s begins with prefix, ASCII letters in any case (prefix
// is lowercase).
func hasPrefixFold(s, prefix string) bool {
	if len(s) < len(prefix) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		if lower(s[i]) != prefix[i] {
			return false
		}
	}
	return true
}

func lower(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r' }

// backgrounds are the elements whose background attribute is taken.
var backgrounds = map[string]bool{
	"body": true, "table": true, "thead": true, "tbody": true, "tfoot": true, "tr": true, "td": true, "th": true,
}

// attrs are the attributes a decision reads, keys lowercased and values
// decoded as the tokenizer gives them (the first of a repeated name).
type attrs map[string]string

// wanted are the attribute names a decision reads; the rest are let go.
var wanted = map[string]bool{
	"src": true, "srcset": true, "poster": true, "background": true, "style": true, "width": true, "height": true,
}

func readAttrs(z *html.Tokenizer) attrs {
	a := attrs{}
	for more := true; more; {
		var k, v []byte
		k, v, more = z.TagAttr()
		if key := string(k); wanted[key] {
			if _, dup := a[key]; !dup {
				a[key] = string(v)
			}
		}
	}
	return a
}

// element takes what a start tag's attributes give.
func (s *scanner) element(name string, a attrs) {
	switch {
	case name == "img" || name == "image":
		// The parser makes an <image> an img.
		if !pixel(a) {
			src, hasSrc := a["src"]
			remote := false
			if hasSrc {
				v := trim(src)
				s.take(v)
				remote = hasPrefixFold(v, "https://") || hasPrefixFold(v, "http://") || hasPrefixFold(v, "//")
			}
			if set, ok := a["srcset"]; ok && !remote {
				s.take(firstCandidate(set))
			}
		}
	case name == "video":
		if v, ok := a["poster"]; ok {
			s.take(trim(v))
		}
	case backgrounds[name]:
		if v, ok := a["background"]; ok {
			s.take(trim(v))
		}
	}
	if st, ok := a["style"]; ok {
		s.css(st)
	}
}

// pixel: an img whose width and height attributes, those present and at
// least one, are each a plain length of 3 or less, and whose style names
// neither width nor height. The page drops it as tiny (hostile 38)
// whatever the cache holds.
func pixel(a attrs) bool {
	n := 0
	for _, k := range []string{"width", "height"} {
		v, ok := a[k]
		if !ok {
			continue
		}
		n++
		if !tiny(v) {
			return false
		}
	}
	if n == 0 {
		return false
	}
	st := lowerASCII(a["style"])
	return !strings.Contains(st, "width") && !strings.Contains(st, "height")
}

func lowerASCII(s string) string {
	b := []byte(s)
	for i := range b {
		b[i] = lower(b[i])
	}
	return string(b)
}

// tiny: v, trimmed, is a plain length (digits, a decimal point and digits,
// either run optional but not both, then "px" in any case if anything,
// space allowed before it: the page's attrLength) of at most 3.
func tiny(v string) bool {
	v = trim(v)
	i, whole, frac := 0, 0, false
	digits := 0
	for i < len(v) && v[i] >= '0' && v[i] <= '9' {
		if whole <= 3 {
			whole = whole*10 + int(v[i]-'0')
		}
		i++
		digits++
	}
	if i < len(v) && v[i] == '.' {
		i++
		fd := 0
		for i < len(v) && v[i] >= '0' && v[i] <= '9' {
			if v[i] != '0' {
				frac = true
			}
			i++
			fd++
		}
		if fd == 0 {
			return false
		}
		digits += fd
	}
	if digits == 0 {
		return false
	}
	rest := v[i:]
	if rest != "" {
		r := trim(rest)
		if len(r) != 2 || lower(r[0]) != 'p' || lower(r[1]) != 'x' || isSpace(rest[len(rest)-1]) {
			return false
		}
	}
	return whole < 3 || whole == 3 && !frac
}

// trim strips ASCII whitespace from both ends.
func trim(v string) string {
	a, b := 0, len(v)
	for a < b && isSpace(v[a]) {
		a++
	}
	for b > a && isSpace(v[b-1]) {
		b--
	}
	return v[a:b]
}

// firstCandidate is a srcset's first image candidate's URL: leading
// whitespace and commas skipped, the run to whitespace, trailing commas
// removed.
func firstCandidate(v string) string {
	i := 0
	for i < len(v) && (isSpace(v[i]) || v[i] == ',') {
		i++
	}
	j := i
	for j < len(v) && !isSpace(v[j]) {
		j++
	}
	u := v[i:j]
	for len(u) > 0 && u[len(u)-1] == ',' {
		u = u[:len(u)-1]
	}
	return u
}

// css takes the url() arguments CSS text gives (D11), over the lexer's
// tokens: an at-rule's prelude gives nothing, an @font-face block is
// skipped to its closing brace, and a declaration whose property starts
// with "--" gives nothing (the page asks for a custom property's URL only
// where it is used). Comments and strings are the lexer's, so a url( in
// either gives nothing, and so is what a url( is: not part of a longer
// name, its argument quoted or bare, a bare one with whitespace, a quote
// or a parenthesis inside a bad URL that gives nothing. Where the lexer
// can't match the standard, the text gives nothing more: a quoted url(
// it reads as a bad URL, and an escaped name where the name decides
// something (an at-rule, a function, a declaration's property).
func (s *scanner) css(text string) {
	l := css.NewLexer(parse.NewInputString(text))
	declStart := true // at the start of a declaration or a rule
	skip := 0         // inside an @font-face block: its depth of braces
	for !s.full() {
		tt, data := l.Next()
		switch tt {
		case css.ErrorToken:
			return
		case css.WhitespaceToken, css.CommentToken:
			continue
		case css.LeftBraceToken:
			if skip > 0 {
				skip++
			}
			declStart = true
			continue
		case css.RightBraceToken:
			if skip > 0 {
				skip--
			}
			declStart = true
			continue
		case css.SemicolonToken:
			declStart = true
			continue
		case css.AtKeywordToken:
			if escaped(data) {
				return
			}
			font := strings.EqualFold(string(data), "@font-face")
			switch skipTo(l, true) {
			case css.ErrorToken:
				return
			case css.LeftBraceToken:
				if font || skip > 0 {
					skip++
				}
			case css.RightBraceToken:
				if skip > 0 {
					skip--
				}
			}
			declStart = true
			continue
		case css.FunctionToken:
			if escaped(data) {
				return
			}
		case css.CustomPropertyNameToken, css.IdentToken:
			if declStart && escaped(data) {
				return
			}
			if declStart && strings.HasPrefix(string(data), "--") {
				switch skipTo(l, false) {
				case css.ErrorToken:
					return
				case css.RightBraceToken:
					if skip > 0 {
						skip--
					}
				}
				declStart = true
				continue
			}
		case css.BadURLToken:
			if quotedURL(data) {
				return
			}
		case css.URLToken:
			if skip == 0 {
				if u, ok := urlArg(string(data)); ok {
					s.take(u)
				}
			}
		}
		declStart = false
	}
}

// escaped: a name holds an escape, which the lexer leaves as written
// (@font\2d face is @font-face to a browser).
func escaped(name []byte) bool { return bytes.IndexByte(name, '\\') >= 0 }

// quotedURL: a url( token whose argument starts with a quote. The lexer
// reads url("…" …) as one token, a bad URL unless only whitespace and ")"
// follow the string, where CSS Syntax 3 reads a function, a string and
// whatever comes after (a comment included) to its ")".
func quotedURL(tok []byte) bool {
	i := bytes.IndexByte(tok, '(')
	rest := bytes.TrimLeft(tok[i+1:], " \t\n\r\f")
	return len(rest) > 0 && (rest[0] == '"' || rest[0] == '\'')
}

// skipTo reads tokens to the ';' or '}' outside every bracket opened
// since, or, for an at-rule's prelude (prelude), a '{' there too, and
// answers which ended it. A '}' that closes nothing opened here ends it,
// and is the caller's. ErrorToken: the text ended first, or held a
// quoted bad URL, past which nothing is read.
func skipTo(l *css.Lexer, prelude bool) css.TokenType {
	depth := 0
	for {
		tt, data := l.Next()
		switch tt {
		case css.ErrorToken:
			return tt
		case css.BadURLToken:
			if quotedURL(data) {
				return css.ErrorToken
			}
		case css.SemicolonToken:
			if depth == 0 {
				return tt
			}
		case css.LeftBraceToken:
			if depth == 0 && prelude {
				return tt
			}
			depth++
		case css.RightBraceToken:
			if depth == 0 {
				return tt
			}
			depth--
		case css.LeftParenthesisToken, css.LeftBracketToken, css.FunctionToken:
			depth++
		case css.RightParenthesisToken, css.RightBracketToken:
			depth = max(0, depth-1)
		}
	}
}

// urlArg is a url token's argument: "url(" (any case), whitespace, the
// argument quoted or bare, whitespace, and ")". Where the text ended
// inside it there is no ")", and inside a quoted one no closing quote:
// the argument is then all that follows the quote, a ")" included. One
// holding a backslash, an escape the lexer leaves as written, is not
// taken.
func urlArg(tok string) (string, bool) {
	i := strings.IndexByte(tok, '(')
	if i < 0 || strings.IndexByte(tok, '\\') >= 0 {
		return "", false
	}
	arg := strings.TrimLeft(tok[i+1:], " \t\n\r\f")
	if arg != "" && (arg[0] == '"' || arg[0] == '\'') {
		q := arg[0]
		arg = arg[1:]
		if j := strings.IndexByte(arg, q); j >= 0 {
			arg = arg[:j]
		}
		return arg, true
	}
	return trim(strings.TrimSuffix(arg, ")")), true
}
