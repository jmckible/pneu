package web

import (
	"bytes"
	"fmt"
	"html"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	assets "github.com/jmckible/pneu/web"
)

// The launch images: admitted as the icon is (TestPhoneIcon), to a live
// phone with or without a session and whatever the request says of its
// site but another site's, at the path as written, and only for the
// closed query.
func TestPhoneLaunch(t *testing.T) {
	t.Parallel()
	f := pairingPhone()
	s := phoneServer(t)
	h := s.PhoneHandler(f)
	site := func(v string) func(*http.Request) {
		return func(r *http.Request) {
			if v == "" {
				r.Header.Del("Sec-Fetch-Site")
			} else {
				r.Header.Set("Sec-Fetch-Site", v)
			}
		}
	}
	target := PhoneLaunchPath + "?size=1125x2436&scheme=dark&v=" + launchVersion()
	want, err := launchTable["1125x2436/dark"].png()
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"", "none", "same-origin"} {
		for _, method := range []string{"GET", "HEAD"} {
			w := doPhone(h, method, target, "", site(v))
			if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || w.Header().Get(PolicyHeader) != string(PolicyData) ||
				w.Header().Get("Content-Length") != strconv.Itoa(len(want)) || w.Header().Get("Cache-Control") != string(CacheRevalidate) {
				t.Errorf("%s launch, Sec-Fetch-Site %q: %d %v", method, v, w.Code, w.Header())
			}
			if method == "GET" && !bytes.Equal(w.Body.Bytes(), want) {
				t.Errorf("launch, Sec-Fetch-Site %q: %d bytes", v, w.Body.Len())
			}
			if method == "HEAD" && w.Body.Len() != 0 {
				t.Errorf("HEAD launch carried a body")
			}
		}
	}
	// Two Sec-Fetch-Site fields are refused whatever the first says, on
	// every route: the checks read one.
	for _, path := range []string{target, PhoneIconPath, "/", "/static/app.js"} {
		for _, first := range []string{"none", "same-origin"} {
			two := func(r *http.Request) { r.Header["Sec-Fetch-Site"] = []string{first, "cross-site"} }
			if w := doPhone(h, "GET", path, "", navigate, two); w.Code != http.StatusForbidden {
				t.Errorf("%s with Sec-Fetch-Site %s then cross-site: %d", path, first, w.Code)
			}
		}
	}
	// As a navigation and as an image; none isn't a launch refusal here.
	for _, mods := range [][]func(*http.Request){
		{site("none"), navigate},
		{site(""), func(r *http.Request) { r.Header.Set("Sec-Fetch-Dest", "image") }},
	} {
		if w := doPhone(h, "GET", target, "", mods...); w.Code != 200 {
			t.Errorf("launch: %d %q", w.Code, w.Body.String())
		}
	}
	for _, v := range []string{"cross-site", "same-site", "bogus"} {
		if w := doPhone(h, "GET", target, "", site(v)); w.Code != 403 {
			t.Errorf("launch, Sec-Fetch-Site %q: %d", v, w.Code)
		}
	}
	before := f.identifies.Load()
	if w := doPhone(h, "POST", target, "", site("")); w.Code != 403 || !strings.Contains(w.Body.String(), "cross-site") {
		t.Errorf("POST launch: %d %q", w.Code, w.Body.String())
	}
	for _, path := range []string{"//phone/launch.png", "/phone/./launch.png", "/phone/%6Caunch.png", "/phone/launch.png/", "/phone/../phone/launch.png", "/phone/launch%2Epng"} {
		for _, v := range []string{"", "none"} {
			r := httptest.NewRequest("GET", "https://"+phoneHost+path+"?size=1125x2436&scheme=dark", nil)
			r.Host = phoneHost
			if v != "" {
				r.Header.Set("Sec-Fetch-Site", v)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 403 || !strings.Contains(w.Body.String(), "cross-site") {
				t.Errorf("GET %s, Sec-Fetch-Site %q: %d %q", path, v, w.Code, w.Body.String())
			}
		}
	}
	if n := f.identifies.Load(); n != before {
		t.Errorf("a refused spelling reached Identify %d times", n-before)
	}
	f.mu.Lock()
	f.ok = false
	f.mu.Unlock()
	if w := doPhone(h, "GET", target, "", site("")); w.Code != 403 {
		t.Errorf("launch to a stranger: %d", w.Code)
	}
	f.mu.Lock()
	f.ok = true
	f.mu.Unlock()
	if w := doPhone(h, "GET", target, "", site(""), func(r *http.Request) { r.Host = "elsewhere.example:7321" }); w.Code != 421 {
		t.Errorf("launch on another host: %d", w.Code)
	}
	paired := s.PhoneHandler(pairedPhone())
	if w := doPhone(paired, "GET", target, "", site("")); w.Code != 200 {
		t.Errorf("launch to a paired phone with no cookie: %d", w.Code)
	}
	if w := doPhone(paired, "GET", target, "", withPhoneCookie(phoneToken)); w.Code != 200 {
		t.Errorf("launch to a paired phone's page: %d", w.Code)
	}

	// The closed query: anything but one table size and one scheme, and
	// at most one v of any value, is a 404.
	for _, q := range []string{"", "size=1125x2436", "scheme=dark", "size=1125x2436&scheme=sepia", "size=1125x2436&scheme=Dark",
		"size=1125x2437&scheme=dark", "size=375x812&scheme=dark", "size=2048x2732&scheme=dark", "size=2436x1125&scheme=dark",
		"size=1125x2436&scheme=dark&scheme=dark", "size=1125x2436&size=1125x2436&scheme=dark", "size=1125x2436&scheme=dark&v=1&v=2",
		"size=1125x2436&scheme=dark&x=1", "size=1125x2436;scheme=dark", "size=1125x2436&scheme=dark&size=", "size=%zz&scheme=dark"} {
		if w := doPhone(h, "GET", PhoneLaunchPath+"?"+q, "", site("")); w.Code != 404 || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
			t.Errorf("?%s: %d %v", q, w.Code, w.Header())
		}
	}
	for _, q := range []string{"size=1125x2436&scheme=dark", "scheme=dark&v=0&size=1125x2436"} {
		if w := doPhone(h, "GET", PhoneLaunchPath+"?"+q, "", site("")); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), want) {
			t.Errorf("?%s: %d", q, w.Code)
		}
	}

	// Every link a page renders, the pairing page's and the app's, names a
	// table size with its own media, and answers 200.
	linkRE := regexp.MustCompile(`<link rel="apple-touch-startup-image" media="([^"]*)" href="([^"]*)">`)
	mediaRE := regexp.MustCompile(`^screen and \(device-width: (\d+)px\) and \(device-height: (\d+)px\) and \(-webkit-device-pixel-ratio: (\d)\) and \(orientation: portrait\) and \(prefers-color-scheme: (light|dark)\)$`)
	for name, page := range map[string]string{
		"pairing": doPhone(h, "GET", "/", "", navigate).Body.String(),
		"app":     doPhone(paired, "GET", "/", "", withPhoneCookie(phoneToken), navigate).Body.String(),
	} {
		links := linkRE.FindAllStringSubmatch(page, -1)
		if len(links) != len(launchSizes)*len(launchSchemes) || strings.Count(page, "apple-touch-startup-image") != len(links) {
			t.Errorf("%s page: %d launch links", name, len(links))
		}
		seen := map[string]bool{}
		for _, l := range links {
			m := mediaRE.FindStringSubmatch(l[1])
			if m == nil {
				t.Errorf("%s page: media %q", name, l[1])
				continue
			}
			cw, _ := strconv.Atoi(m[1])
			ch, _ := strconv.Atoi(m[2])
			sc, _ := strconv.Atoi(m[3])
			href := html.UnescapeString(l[2])
			if exp := PhoneLaunchPath + "?size=" + strconv.Itoa(cw*sc) + "x" + strconv.Itoa(ch*sc) + "&scheme=" + m[4] + "&v=" + launchVersion(); href != exp {
				t.Errorf("%s page: %q for %q", name, href, l[1])
			}
			if seen[href] {
				t.Errorf("%s page: %q twice", name, href)
			}
			seen[href] = true
			if w := doPhone(h, "GET", href, "", site("")); w.Code != 200 {
				t.Errorf("%s page: %s answers %d", name, href, w.Code)
			}
		}
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}$`).MatchString(launchVersion()) {
		t.Errorf("v %q", launchVersion())
	}
}

// Each image is the screen's pixel size, the scheme's --bg at the edges,
// and the mark's colour in the middle, where the ring crosses the
// centre line.
func TestLaunchImages(t *testing.T) {
	t.Parallel()
	inks := map[string]color.RGBA{}
	for _, z := range launchSizes {
		for _, sc := range launchSchemes {
			b, err := launchTable[z.pixels()+"/"+sc.Name].png()
			if err != nil {
				t.Fatal(err)
			}
			img, err := png.Decode(bytes.NewReader(b))
			if err != nil {
				t.Fatal(err)
			}
			w, h := z.W*z.Scale, z.H*z.Scale
			if img.Bounds() != image.Rect(0, 0, w, h) {
				t.Errorf("%s %s: %v", z.pixels(), sc.Name, img.Bounds())
			}
			bg, _ := hexColour(sc.BG)
			fg, _ := hexColour(sc.FG)
			ink := mix(fg, bg, launchMarkMix/100.0)
			inks[sc.Name] = ink
			for _, p := range []image.Point{{0, 0}, {w - 1, 0}, {0, h - 1}, {w - 1, h - 1}, {w / 2, h / 2}} {
				if c := color.RGBAModel.Convert(img.At(p.X, p.Y)); c != bg {
					t.Errorf("%s %s: %v is %v, want %v", z.pixels(), sc.Name, p, c, bg)
				}
			}
			// Along the centre row, the box's middle: both rings, twice
			// each, all in the mark's colour at their cores.
			side := launchMarkSide * z.Scale
			runs, in := 0, false
			for x := (w - side) / 2; x < (w+side)/2; x++ {
				on := color.RGBAModel.Convert(img.At(x, h/2)) == ink
				if on && !in {
					runs++
				}
				in = on
			}
			if runs != 4 {
				t.Errorf("%s %s: %d runs of the mark's colour across the middle", z.pixels(), sc.Name, runs)
			}
		}
	}
	if inks["light"] == inks["dark"] {
		t.Error("light and dark marks are one colour")
	}
}

// The colours are the phone's: phone-tokens.css's --bg and --fg for each
// scheme, as the cascade takes them (the last of each in its block, and
// no other block of the file setting either). The mark's size and colour
// are the empty list's watermark in app.css, which no rule on the phone
// overrides: no rule whose selector names both, however it is wrapped,
// sets a size or a colour (one may place it, as the launch image does).
// The shell's empty mark, in shell.css, is drawn at the same size and
// colour.
func TestLaunchColours(t *testing.T) {
	t.Parallel()
	read := func(name string) []cssRule {
		b, err := assets.Static.ReadFile("static/" + name)
		if err != nil {
			t.Fatal(err)
		}
		rules, err := cssRules(string(b))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return rules
	}
	// rule is the one rule with exactly this selector under exactly these
	// at-rules.
	rule := func(rules []cssRule, at, sel string) cssRule {
		var found []cssRule
		for _, r := range rules {
			if r.at == at && r.sel == sel {
				found = append(found, r)
			}
		}
		if len(found) != 1 {
			t.Fatalf("%d rules %q under %q", len(found), sel, at)
		}
		return found[0]
	}
	tokens := read("phone-tokens.css")
	at := map[string]string{"light": "", "dark": "@media (prefers-color-scheme: dark)"}
	for _, sc := range launchSchemes {
		r := rule(tokens, at[sc.Name], ":root[data-phone]")
		if bg, fg := r.last("--bg"), r.last("--fg"); bg != sc.BG || fg != sc.FG {
			t.Errorf("%s: phone-tokens.css's colours are %s on %s, want %s on %s", sc.Name, fg, bg, sc.FG, sc.BG)
		}
	}
	for _, r := range tokens {
		if r.sel == ":root[data-phone]" && (r.at == at["light"] || r.at == at["dark"]) {
			continue
		}
		if r.last("--bg") != "" || r.last("--fg") != "" {
			t.Errorf("phone-tokens.css sets --bg or --fg in %q under %q", r.sel, r.at)
		}
		if strings.Contains(r.sel, "empty-mark") {
			t.Errorf("phone-tokens.css styles the mark: %q", r.sel)
		}
	}
	css := read("app.css")
	sized := []string{"width", "height", "max-width", "max-height", "min-width", "min-height", "color", "inline-size", "block-size", "scale", "zoom", "transform", "opacity"}
	for _, r := range css {
		if strings.Contains(r.sel, "empty-mark") && strings.Contains(r.sel, "data-phone") {
			for _, prop := range sized {
				if r.last(prop) != "" {
					t.Errorf("app.css sets the mark's %s on the phone: %q", prop, r.sel)
				}
			}
		}
	}
	want := map[string]string{
		"width":  strconv.Itoa(launchMarkSide) + "px",
		"height": strconv.Itoa(launchMarkSide) + "px",
		"color":  "color-mix(in srgb, var(--fg) " + strconv.Itoa(launchMarkMix) + "%, var(--bg))",
	}
	marks := map[string]cssRule{
		"app.css":   rule(css, "", ".empty-mark"),
		"shell.css": rule(read("shell.css"), "", "body[data-phone] .empty-mark"),
	}
	for file, mark := range marks {
		for prop, w := range want {
			if got := mark.last(prop); got != w {
				t.Errorf("%s: .empty-mark's %s is %q, want %q", file, prop, got, w)
			}
		}
	}
}

// cssRule is a style rule: its selector and the at-rules around it, each
// with its whitespace runs made one space, and its declarations in order.
type cssRule struct {
	at, sel string
	decls   [][2]string
}

// last is the value of the rule's last declaration of prop, "" if none.
func (r cssRule) last(prop string) string {
	v := ""
	for _, d := range r.decls {
		if d[0] == prop {
			v = d[1]
		}
	}
	return v
}

// cssRules reads a stylesheet's style rules, nested in at-rules or not:
// enough CSS for the two files it reads (comments, strings, url(),
// blocks and declarations), failing rather than misplacing a rule.
func cssRules(css string) ([]cssRule, error) {
	var out []cssRule
	var stack []string // the preludes of the open blocks
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	buf := ""
	for i := 0; i < len(css); i++ {
		c := css[i]
		switch {
		case strings.HasPrefix(css[i:], "/*"):
			j := strings.Index(css[i+2:], "*/")
			if j < 0 {
				return nil, fmt.Errorf("an unclosed comment")
			}
			i += j + 3
		case c == '"' || c == '\'':
			j := i + 1
			for ; j < len(css) && css[j] != c; j++ {
				if css[j] == '\\' || css[j] == '\n' {
					return nil, fmt.Errorf("an escape or newline in the string at byte %d", i)
				}
			}
			if j == len(css) {
				return nil, fmt.Errorf("an unclosed string at byte %d", i)
			}
			buf += css[i : j+1]
			i = j
		case strings.HasPrefix(css[i:], "url(") && !strings.HasPrefix(css[i+4:], "\"") && !strings.HasPrefix(css[i+4:], "'"):
			j := strings.IndexByte(css[i:], ')')
			if j < 0 {
				return nil, fmt.Errorf("an unclosed url( at byte %d", i)
			}
			buf += css[i : i+j+1]
			i += j
		case c == '{':
			stack = append(stack, norm(buf))
			buf = ""
		case c == '}':
			if len(stack) == 0 {
				return nil, fmt.Errorf("an unopened } at byte %d", i)
			}
			sel := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if !strings.HasPrefix(sel, "@") {
				r := cssRule{at: strings.Join(stack, " "), sel: sel}
				for _, d := range strings.Split(buf, ";") {
					if d = strings.TrimSpace(d); d == "" {
						continue
					}
					k, v, ok := strings.Cut(d, ":")
					if !ok {
						return nil, fmt.Errorf("%q in %q", d, sel)
					}
					r.decls = append(r.decls, [2]string{strings.TrimSpace(k), norm(v)})
				}
				out = append(out, r)
			}
			buf = ""
		case c == ';' && len(stack) == 0:
			buf = "" // a statement at-rule, @import or the like
		default:
			buf += string(c)
		}
	}
	if len(stack) != 0 || strings.TrimSpace(buf) != "" {
		return nil, fmt.Errorf("an unclosed block")
	}
	return out, nil
}

// The mark is read as M, L, V and Z in absolute coordinates inside its
// box; anything else fails the image rather than drawing a guess.
func TestMarkPaths(t *testing.T) {
	t.Parallel()
	segs, err := markSegments()
	if err != nil || len(segs) < 100 {
		t.Fatalf("%d segments, %v", len(segs), err)
	}
	if got, err := pathSegments("M1 2L3 4 5 6V7Z"); err != nil || len(got) != 4 || got[2] != [4]float64{5, 6, 5, 7} || got[3] != [4]float64{5, 7, 1, 2} {
		t.Errorf("%v %v", got, err)
	}
	for _, d := range []string{"M0 0C1 1 2 2 3 3", "m0 0l1 1", "L1 1", "M0 0H3", "M0 0l1 1", "M0 0L1e1 1", "M0 0L1", "M0 0L16 1", "M0 0L-1 1"} {
		if _, err := pathSegments(d); err == nil {
			t.Errorf("%q parsed", d)
		}
	}
}

// The screen heights the empty mark stands by are the launch images':
// phone-tokens.css sets --screen-h for each size launchSizes draws (by
// width and height, at any scale), and nowhere else.
func TestLaunchScreens(t *testing.T) {
	t.Parallel()
	b, err := assets.Static.ReadFile("static/phone-tokens.css")
	if err != nil {
		t.Fatal(err)
	}
	rules, err := cssRules(string(b))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, z := range launchSizes {
		want[fmt.Sprintf("@media (device-width: %dpx) and (device-height: %dpx) and (orientation: portrait)", z.W, z.H)] = strconv.Itoa(z.H) + "px"
	}
	got := map[string]string{}
	for _, r := range rules {
		h := r.last("--screen-h")
		if h == "" {
			continue
		}
		if r.sel != ":root[data-phone]" || want[r.at] == "" {
			t.Errorf("--screen-h set in %q under %q", r.sel, r.at)
			continue
		}
		if _, dup := got[r.at]; dup {
			t.Errorf("--screen-h set twice under %q", r.at)
		}
		got[r.at] = h
	}
	for at, h := range want {
		if got[at] != h {
			t.Errorf("under %q --screen-h is %q, want %q", at, got[at], h)
		}
	}
}
