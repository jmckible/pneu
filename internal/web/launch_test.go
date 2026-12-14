package web

import (
	"bytes"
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
// scheme. The mark's size and colour are the empty list's watermark in
// app.css, which nothing on the phone overrides.
func TestLaunchColours(t *testing.T) {
	read := func(name string) string {
		b, err := assets.Static.ReadFile("static/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	block := func(css, open string) string {
		i := strings.Index(css, open)
		if i < 0 {
			t.Fatalf("no %q", open)
		}
		rest := css[i+len(open):]
		return rest[:strings.Index(rest, "}")]
	}
	tokens := read("phone-tokens.css")
	for _, sc := range launchSchemes {
		blk := block(tokens, ":root[data-phone] {")
		if sc.Name == "dark" {
			blk = block(tokens, "@media (prefers-color-scheme: dark) {\n  :root[data-phone] {")
		}
		if !strings.Contains(blk, " --bg: "+sc.BG+";") || !strings.Contains(blk, " --fg: "+sc.FG+";") {
			t.Errorf("%s: phone-tokens.css's colours aren't %s on %s", sc.Name, sc.FG, sc.BG)
		}
	}
	if strings.Contains(tokens, "empty-mark") {
		t.Error("phone-tokens.css styles the mark")
	}
	css := read("app.css")
	for _, line := range strings.Split(css, "\n") {
		if strings.Contains(line, "empty-mark") && strings.Contains(line, "data-phone") {
			t.Errorf("app.css styles the mark on the phone: %q", line)
		}
	}
	mark := block(css, ".empty-mark {")
	for _, want := range []string{
		"width: " + strconv.Itoa(launchMarkSide) + "px;", "height: " + strconv.Itoa(launchMarkSide) + "px;",
		"color: color-mix(in srgb, var(--fg) " + strconv.Itoa(launchMarkMix) + "%, var(--bg));",
	} {
		if !strings.Contains(mark, want) {
			t.Errorf(".empty-mark lacks %q", want)
		}
	}
}

// The mark is read as M, L, V and Z in absolute coordinates inside its
// box; anything else fails the image rather than drawing a guess.
func TestMarkPaths(t *testing.T) {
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
