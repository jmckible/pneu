package prefetch

import "unicode/utf8"

// MaxURLs is the most URLs URLs answers: the scan ends at the hundredth.
const MaxURLs = 100

// maxURLBytes is the longest URL taken (imgproxy's contract).
const maxURLBytes = 2048

// URLs is the https image URLs a message's HTML body names where the
// page's frame would load them (docs/trackers.md, "Settled for 4d", the
// tokenizer): distinct, in document order, at most MaxURLs. One forward
// pass over the bytes, no regular expression: every cursor only advances,
// a candidate that fails consumes the run it examined or ends the scan,
// and a tag's attributes are parsed once before anything is taken from
// them. It never reads an href. It will disagree with the browser; where
// it can't tell, it says nothing.
func URLs(body string) []string {
	s := &scanner{text: body, seen: map[string]bool{}}
	s.run()
	return s.out
}

// scanner is one URLs call. work counts the bytes examined, every loop's
// step, for the test that holds the scan linear.
type scanner struct {
	text string
	pos  int
	out  []string
	seen map[string]bool
	work int
}

// full: the scan has its MaxURLs.
func (s *scanner) full() bool { return len(s.out) >= MaxURLs }

// take keeps u if it is a URL the scan takes: https://, at most
// maxURLBytes of valid UTF-8, no ASCII whitespace or control.
func (s *scanner) take(u string) {
	s.work += len(u)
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
func isLetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
func isAlnum(c byte) bool { return isLetter(c) || c >= '0' && c <= '9' }

// find is the index of sub in the markup at or after from, or -1.
func (s *scanner) find(from int, sub string) int { return s.index(s.text, from, sub) }

// index is the index of sub in t at or after from, or -1, examining each
// position once (sub is at most a few bytes: one comparison of it a
// position).
func (s *scanner) index(t string, from int, sub string) int {
	for i := from; i+len(sub) <= len(t); i++ {
		s.work++
		if t[i] == sub[0] && t[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// rawText are the elements whose text, to their end tag, is skipped.
var rawText = map[string]bool{
	"script": true, "textarea": true, "title": true, "template": true, "noscript": true,
	"xmp": true, "iframe": true, "noembed": true, "noframes": true,
}

// backgrounds are the elements whose background attribute is taken.
var backgrounds = map[string]bool{
	"body": true, "table": true, "thead": true, "tbody": true, "tfoot": true, "tr": true, "td": true, "th": true,
}

// run is the markup scan.
func (s *scanner) run() {
	t := s.text
	for s.pos < len(t) && !s.full() {
		s.work++
		if t[s.pos] != '<' || s.pos+1 >= len(t) {
			s.pos++
			continue
		}
		c := t[s.pos+1]
		switch {
		case c == '!' && s.pos+3 < len(t) && t[s.pos+2] == '-' && t[s.pos+3] == '-':
			// A comment, to -->: searched from just past "<!", so "<!-->"
			// and "<!--->" end where a browser ends them.
			end := s.find(s.pos+2, "-->")
			if end < 0 {
				return
			}
			s.pos = end + 3
		case c == '!' || c == '?':
			if !s.toClose(s.pos + 2) {
				return
			}
		case c == '/':
			if s.pos+2 < len(t) && isLetter(t[s.pos+2]) {
				// An end tag, read as a start tag is, quotes and all; it
				// gives nothing.
				s.pos += 2
				if _, _, ok := s.tag(); !ok {
					return
				}
			} else if !s.toClose(s.pos + 2) {
				// </ and anything else is a bogus comment, to >.
				return
			}
		case isLetter(c):
			s.pos++
			name, attrs, ok := s.tag()
			if !ok {
				return
			}
			s.element(name, attrs)
			switch {
			case name == "plaintext":
				return
			case name == "style":
				end := s.endTag(name)
				if end < 0 {
					return
				}
				s.css(t[s.pos:end])
				s.pos = end
			case rawText[name]:
				end := s.endTag(name)
				if end < 0 {
					return
				}
				s.pos = end
			}
		default:
			s.pos++
		}
	}
}

// toClose moves past the next '>' at or after from; false: there is none.
func (s *scanner) toClose(from int) bool {
	end := s.find(from, ">")
	if end < 0 {
		return false
	}
	s.pos = end + 1
	return true
}

// endTag is where name's end tag begins, at or after the scan's
// position: "</" and the name, any case, followed by whitespace, '/' or
// '>'. -1: there is none. Each "</" is looked at once.
func (s *scanner) endTag(name string) int {
	t := s.text
	for i := s.pos; ; {
		j := s.find(i, "</")
		if j < 0 {
			return -1
		}
		k := j + 2
		if k+len(name) < len(t) && hasPrefixFold(t[k:], name) {
			s.work += len(name)
			if c := t[k+len(name)]; isSpace(c) || c == '/' || c == '>' {
				return j
			}
		}
		i = k
	}
}

// attrs are the attributes a decision reads, as written: the first of a
// repeated name wins.
type attrs map[string]string

// wanted are the attribute names a decision reads; the rest are parsed and
// let go.
var wanted = map[string]bool{
	"src": true, "srcset": true, "poster": true, "background": true, "style": true, "width": true, "height": true,
}

// tag reads a tag's name, ASCII-lowercased, and its attributes, from the
// scan's position (just past '<' or '</') to just past its '>'. ok false:
// the input ended inside it (an unterminated quote included).
func (s *scanner) tag() (name string, a attrs, ok bool) {
	t := s.text
	start := s.pos
	for s.pos < len(t) && !isSpace(t[s.pos]) && t[s.pos] != '/' && t[s.pos] != '>' {
		s.work++
		s.pos++
	}
	b := []byte(t[start:s.pos])
	for i := range b {
		b[i] = lower(b[i])
	}
	name = string(b)
	a = attrs{}
	for {
		for s.pos < len(t) && (isSpace(t[s.pos]) || t[s.pos] == '/') {
			s.work++
			s.pos++
		}
		if s.pos >= len(t) {
			return name, nil, false
		}
		if t[s.pos] == '>' {
			s.pos++
			return name, a, true
		}
		// A name: its first character may be '='.
		ns := s.pos
		s.pos++
		for s.pos < len(t) && !isSpace(t[s.pos]) && t[s.pos] != '/' && t[s.pos] != '>' && t[s.pos] != '=' {
			s.work++
			s.pos++
		}
		an := t[ns:s.pos]
		for s.pos < len(t) && isSpace(t[s.pos]) {
			s.work++
			s.pos++
		}
		value := ""
		if s.pos < len(t) && t[s.pos] == '=' {
			s.pos++
			for s.pos < len(t) && isSpace(t[s.pos]) {
				s.work++
				s.pos++
			}
			if s.pos >= len(t) {
				return name, nil, false
			}
			switch q := t[s.pos]; q {
			case '"', '\'':
				end := s.find(s.pos+1, string(q))
				if end < 0 {
					return name, nil, false
				}
				value = t[s.pos+1 : end]
				s.pos = end + 1
			default:
				vs := s.pos
				for s.pos < len(t) && !isSpace(t[s.pos]) && t[s.pos] != '>' {
					s.work++
					s.pos++
				}
				value = t[vs:s.pos]
			}
		}
		if len(an) <= len("background") {
			key := string(lowerBytes(an))
			if _, dup := a[key]; wanted[key] && !dup {
				a[key] = value
			}
		}
	}
}

func lowerBytes(s string) []byte {
	b := []byte(s)
	for i := range b {
		b[i] = lower(b[i])
	}
	return b
}

// element takes what a start tag's attributes give.
func (s *scanner) element(name string, a attrs) {
	switch {
	case name == "img" || name == "image":
		// The parser makes an <image> an img.
		if !s.pixel(a) {
			src, hasSrc := a["src"]
			remote := false
			if hasSrc {
				v, ok := s.decode(src)
				if ok {
					s.take(v)
					remote = hasPrefixFold(v, "https://") || hasPrefixFold(v, "http://") || hasPrefixFold(v, "//")
				} else {
					// What it would be can't be told: say nothing of the
					// srcset beside it either.
					remote = true
				}
			}
			if set, ok := a["srcset"]; ok && !remote {
				if v, ok := s.decode(set); ok {
					s.take(s.firstCandidate(v))
				}
			}
		}
	case name == "video":
		if v, ok := a["poster"]; ok {
			s.attrURL(v)
		}
	case backgrounds[name]:
		if v, ok := a["background"]; ok {
			s.attrURL(v)
		}
	}
	if st, ok := a["style"]; ok {
		if v, ok := s.decode(st); ok {
			s.css(v)
		}
	}
}

func (s *scanner) attrURL(v string) {
	if d, ok := s.decode(v); ok {
		s.take(d)
	}
}

// pixel: an img whose width and height attributes, those present and at
// least one, are each a plain length of 3 or less, and whose style names
// neither width nor height. The page drops it as tiny (hostile 38)
// whatever the cache holds.
func (s *scanner) pixel(a attrs) bool {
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
	st := lowerBytes(a["style"])
	s.work += 2 * len(st)
	return !contains(st, "width") && !contains(st, "height")
}

func contains(b []byte, sub string) bool {
	for i := 0; i+len(sub) <= len(b); i++ {
		if string(b[i:i+len(sub)]) == sub {
			return true
		}
	}
	return false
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

// decode is an attribute value as the parser decodes it, trimmed, or
// false where that can't be told (D10). At each '&': "&amp;", "&quot;",
// "&apos;", "&lt;" and "&gt;", exactly so, are their characters (a
// browser decodes each in an attribute whatever follows it); "&#" and at
// most maxRefDigits decimal digits, or "&#x" and as many hex digits, then
// ';', is that character when it is printable ASCII (0x20 to 0x7E); '&'
// and letters and digits, none or more, then '=' stays as written, as
// does an '&' no letter or digit follows (and "&#" or "&#x" with no
// digit); anything else declines: a browser decodes some of those and not
// others, by a table the standard library doesn't export, and a numeric
// reference outside that range is a character no URL taken may hold, or
// one a parser replaces. Go's html.UnescapeString decodes as text does,
// which would turn "&timestamp=" into "×tamp=" where no browser does in
// an attribute.
func (s *scanner) decode(v string) (string, bool) {
	s.work += len(v)
	var out []byte
	last := 0
	for i := 0; i < len(v); {
		if v[i] != '&' {
			i++
			continue
		}
		j := i + 1
		switch {
		case j < len(v) && v[j] == '#':
			k := j + 1
			base := 10
			if k < len(v) && (v[k] == 'x' || v[k] == 'X') {
				base = 16
				k++
			}
			d, n := k, 0
			for d < len(v) && d-k <= maxRefDigits && (base == 10 && v[d] >= '0' && v[d] <= '9' || base == 16 && isHex(v[d])) {
				n = n*base + hexValue(v[d])
				d++
			}
			switch {
			case d == k:
				i = k // no digit: stays as written
				continue
			case d-k > maxRefDigits, d >= len(v), v[d] != ';', n < 0x20 || n > 0x7e:
				return "", false
			}
			out = append(out, v[last:i]...)
			out = append(out, byte(n))
			i = d + 1
			last = i
		default:
			k := j
			for k < len(v) && isAlnum(v[k]) {
				k++
			}
			switch {
			case k == j:
				i = j // no letter or digit follows: stays
			case k < len(v) && v[k] == '=':
				i = k // a query's name: stays
			case k < len(v) && v[k] == ';' && named[v[j:k]] != 0:
				out = append(out, v[last:i]...)
				out = append(out, named[v[j:k]])
				i = k + 1
				last = i
			default:
				return "", false
			}
		}
	}
	if out == nil {
		return trim(v), true
	}
	out = append(out, v[last:]...)
	return trim(string(out)), true
}

// maxRefDigits is the most digits a numeric reference decode takes: seven
// hold any code point, with room for leading zeros.
const maxRefDigits = 7

// named are the references decode takes by name, with their semicolon.
var named = map[string]byte{"amp": '&', "quot": '"', "apos": '\'', "lt": '<', "gt": '>'}

func hexValue(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	default:
		return int(c-'A') + 10
	}
}

func isHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

// firstCandidate is a srcset's first image candidate's URL: leading
// whitespace and commas skipped, the run to whitespace, trailing commas
// removed.
func (s *scanner) firstCandidate(v string) string {
	i := 0
	for i < len(v) && (isSpace(v[i]) || v[i] == ',') {
		i++
	}
	j := i
	for j < len(v) && !isSpace(v[j]) {
		j++
	}
	s.work += j
	u := v[i:j]
	for len(u) > 0 && u[len(u)-1] == ',' {
		u = u[:len(u)-1]
	}
	return u
}

// identChar: a character a CSS name may hold, so "url(" after one is part
// of a longer name.
func identChar(c byte) bool { return isAlnum(c) || c == '-' || c == '_' || c == '\\' || c >= 0x80 }

// css takes the url() arguments CSS text gives (D11): comments set aside
// (an unterminated one ends the text), strings outside url( skipped with
// their escapes, an at-rule's prelude giving nothing, an @font-face block
// skipped to its closing brace, a declaration whose property starts with
// "--" giving nothing. url(, any case, not part of a longer name: its
// argument quoted or bare; one holding a backslash, or bare with
// whitespace, a quote or a parenthesis inside, is not taken.
func (s *scanner) css(t string) {
	declStart := true // at the start of a declaration or a rule
	skip := 0         // inside an @font-face block: its depth of braces
	for i := 0; i < len(t) && !s.full(); {
		s.work++
		c := t[i]
		switch {
		case c == '/' && i+1 < len(t) && t[i+1] == '*':
			end := s.index(t, i+2, "*/")
			if end < 0 {
				return
			}
			i = end + 2
			continue
		case isSpace(c):
			i++
			continue
		case c == '"' || c == '\'':
			i = s.skipString(t, i)
		case c == '{':
			if skip > 0 {
				skip++
			}
			i++
			declStart = true
			continue
		case c == '}':
			if skip > 0 {
				skip--
			}
			i++
			declStart = true
			continue
		case c == ';':
			i++
			declStart = true
			continue
		case c == '@':
			var font bool
			i, font = s.atRule(t, i+1)
			if i < len(t) && t[i] == '{' {
				if font || skip > 0 {
					skip++
				}
				i++
			} else if i < len(t) && t[i] == ';' {
				i++
			}
			declStart = true
			continue
		case declStart && c == '-' && i+1 < len(t) && t[i+1] == '-':
			i = s.skipCustom(t, i)
			continue
		case (c == 'u' || c == 'U') && hasPrefixFold(t[i:], "url(") && (i == 0 || !identChar(t[i-1])):
			i = s.url(t, i+len("url("), skip == 0)
		default:
			i++
		}
		declStart = false
	}
}

// atRule reads an at-rule's name and prelude from i (just past '@') to
// the '{', ';' or '}' that ends it outside any bracket the prelude opens,
// or the text's end, taking nothing, with comments and strings stepped
// over as skipCustom does; font says the rule is @font-face.
func (s *scanner) atRule(t string, i int) (end int, font bool) {
	j := i
	for j < len(t) && identChar(t[j]) {
		s.work++
		j++
	}
	font = string(lowerBytes(t[i:j])) == "font-face"
	depth := 0
	for j < len(t) {
		s.work++
		switch c := t[j]; {
		case c == '/' && j+1 < len(t) && t[j+1] == '*':
			e := s.index(t, j+2, "*/")
			if e < 0 {
				return len(t), font
			}
			j = e + 2
		case c == '"' || c == '\'':
			j = s.skipString(t, j)
		case depth == 0 && (c == '{' || c == ';' || c == '}'):
			return j, font
		case c == '(' || c == '[' || c == '{':
			depth++
			j++
		case c == ')' || c == ']' || c == '}':
			depth = max(0, depth-1)
			j++
		default:
			j++
		}
	}
	return j, font
}

// skipString moves past a CSS string from its opening quote at i: to its
// closing quote, a newline (a bad string ends there) or the text's end,
// an escape stepping over the character after it.
func (s *scanner) skipString(t string, i int) int {
	q := t[i]
	for j := i + 1; j < len(t); {
		s.work++
		switch t[j] {
		case q:
			return j + 1
		case '\\':
			j += 2
		case '\n', '\r', '\f':
			return j
		default:
			j++
		}
	}
	return len(t)
}

// skipCustom moves over a custom property's declaration from i (its
// "--"): to the ';' or the '}' that ends it outside any bracket it opens,
// leaving that for the caller, with comments and strings skipped.
func (s *scanner) skipCustom(t string, i int) int {
	depth := 0
	for i < len(t) {
		s.work++
		switch c := t[i]; {
		case c == '/' && i+1 < len(t) && t[i+1] == '*':
			e := s.index(t, i+2, "*/")
			if e < 0 {
				return len(t)
			}
			i = e + 2
		case c == '"' || c == '\'':
			i = s.skipString(t, i)
		case c == '(' || c == '[' || c == '{':
			depth++
			i++
		case c == ')' || c == ']':
			depth = max(0, depth-1)
			i++
		case c == '}':
			if depth == 0 {
				return i
			}
			depth--
			i++
		case c == ';' && depth == 0:
			return i
		default:
			i++
		}
	}
	return i
}

// url reads a url( argument from i (just past "url(") and takes it if
// take, answering where the scan goes on: past the ')' that closes it, or
// where it stopped looking.
func (s *scanner) url(t string, i int, take bool) int {
	for i < len(t) && isSpace(t[i]) {
		s.work++
		i++
	}
	if i >= len(t) {
		return i
	}
	var arg string
	if q := t[i]; q == '"' || q == '\'' {
		j, escaped := i+1, false
	quoted:
		for j < len(t) {
			s.work++
			switch t[j] {
			case q:
				break quoted
			case '\\':
				escaped = true
				j += 2
			case '\n', '\r', '\f':
				return j
			default:
				j++
			}
		}
		if j >= len(t) {
			return len(t)
		}
		arg, i = t[i+1:j], j+1
		if escaped {
			take = false
		}
	} else {
		j := i
		for j < len(t) && t[j] != ')' && !isSpace(t[j]) && t[j] != '"' && t[j] != '\'' && t[j] != '(' && t[j] != '\\' {
			s.work++
			j++
		}
		arg, i = t[i:j], j
	}
	for i < len(t) && isSpace(t[i]) {
		s.work++
		i++
	}
	if i >= len(t) || t[i] != ')' {
		return i
	}
	if take {
		s.take(arg)
	}
	return i + 1
}
