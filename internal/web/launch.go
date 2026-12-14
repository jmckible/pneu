package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// PhoneLaunchPath is the launch images' route (docs/phone.md, "As built:
// launch"): what iOS paints from the tap on the Home Screen app until the
// page's first paint. Like the icon, the system most likely reads them
// itself when the page is added, so the route shares the icon's
// exemption (Route.HomeScreen), and the pages name them by a hash of
// what draws them (launchVersion).
const PhoneLaunchPath = "/phone/launch.png"

// launchSize is a portrait iPhone screen: its size in CSS px and its
// scale. iOS takes a launch image only at exactly the screen's pixel
// size; iPads and landscape get none.
type launchSize struct{ W, H, Scale int }

func (z launchSize) pixels() string {
	return strconv.Itoa(z.W*z.Scale) + "x" + strconv.Itoa(z.H*z.Scale)
}

var launchSizes = []launchSize{
	{375, 667, 2}, // SE 2nd and 3rd generation, 8
	{375, 812, 3}, // X, XS, 11 Pro, 12 mini, 13 mini
	{414, 896, 2}, // XR, 11
	{414, 896, 3}, // XS Max, 11 Pro Max
	{390, 844, 3}, // 12, 12 Pro, 13, 13 Pro, 14, 16e
	{428, 926, 3}, // 12 Pro Max, 13 Pro Max, 14 Plus
	{393, 852, 3}, // 14 Pro, 15, 15 Pro, 16
	{430, 932, 3}, // 14 Pro Max, 15 Plus, 15 Pro Max, 16 Plus
	{402, 874, 3}, // 16 Pro, 17, 17 Pro
	{440, 956, 3}, // 16 Pro Max, 17 Pro Max
	{420, 912, 3}, // Air
}

// launchScheme is the phone's --bg and --fg for a colour scheme
// (phone-tokens.css), the ground and label its pages paint.
// TestLaunchColours holds them to that file.
type launchScheme struct{ Name, BG, FG string }

var launchSchemes = []launchScheme{
	{"light", "#ffffff", "#000000"},
	{"dark", "#000000", "#ffffff"},
}

// The empty list's watermark (app.css .empty-mark, which the phone
// doesn't override): 160px square, in color-mix(in srgb, var(--fg) 9%,
// var(--bg)).
const (
	launchMarkSide = 160
	launchMarkMix  = 9
)

// launchFormat names how the image is drawn: a change to the drawing that
// none of its inputs shows is a new format, so a new URL.
const launchFormat = "launch 1"

// launchImage is one table entry's PNG, drawn on its first request.
type launchImage struct {
	size   launchSize
	scheme launchScheme
	png    func() ([]byte, error)
}

// launchTable is every (size, scheme), by "<pixels>/<scheme>": 22
// generations a process at most, whatever is asked, since the route
// answers before a session exists.
var launchTable = func() map[string]*launchImage {
	m := map[string]*launchImage{}
	for _, z := range launchSizes {
		for _, sc := range launchSchemes {
			m[z.pixels()+"/"+sc.Name] = &launchImage{size: z, scheme: sc, png: sync.OnceValues(func() ([]byte, error) { return drawLaunch(z, sc) })}
		}
	}
	return m
}()

// launchVersion is the links' v: 8 hex of a SHA-256 over everything the
// images are drawn from, so a changed image is a changed URL without
// drawing any of them to render a page.
var launchVersion = sync.OnceValue(func() string {
	h := sha256.New()
	mark, err := markSource()
	if err != nil {
		mark = err.Error() // the images fail too, loudly
	}
	fmt.Fprintf(h, "%s\n%s\n%d %d\n", launchFormat, mark, launchMarkSide, launchMarkMix)
	for _, sc := range launchSchemes {
		fmt.Fprintf(h, "%s %s %s\n", sc.Name, sc.BG, sc.FG)
	}
	for _, z := range launchSizes {
		fmt.Fprintf(h, "%d %d %d\n", z.W, z.H, z.Scale)
	}
	return hex.EncodeToString(h.Sum(nil))[:8]
})

// launchLink is one apple-touch-startup-image link.
type launchLink struct{ Media, Href string }

// launchLinks is base.html's launchLinks func: a link a (size, scheme),
// in the table's order.
var launchLinks = sync.OnceValue(func() []launchLink {
	var out []launchLink
	for _, z := range launchSizes {
		for _, sc := range launchSchemes {
			out = append(out, launchLink{
				Media: fmt.Sprintf("screen and (device-width: %dpx) and (device-height: %dpx) and (-webkit-device-pixel-ratio: %d) and (orientation: portrait) and (prefers-color-scheme: %s)", z.W, z.H, z.Scale, sc.Name),
				Href:  PhoneLaunchPath + "?size=" + z.pixels() + "&scheme=" + sc.Name + "&v=" + launchVersion(),
			})
		}
	}
	return out
})

// launchQuery is the closed query: size one of the table's pixel sizes
// and scheme light or dark, each once, and at most one v, whose value
// isn't read. Anything else names no image.
func launchQuery(raw string) (*launchImage, bool) {
	q, err := url.ParseQuery(raw)
	if err != nil {
		return nil, false
	}
	for k, vs := range q {
		if (k != "size" && k != "scheme" && k != "v") || len(vs) != 1 {
			return nil, false
		}
	}
	img, ok := launchTable[q.Get("size")+"/"+q.Get("scheme")]
	return img, ok
}

// phoneLaunch is GET /phone/launch.png: one launch image.
func (s *Server) phoneLaunch(w http.ResponseWriter, r *http.Request) {
	img, ok := launchQuery(r.URL.RawQuery)
	if !ok {
		http.NotFound(w, r)
		return
	}
	b, err := img.png()
	if err != nil {
		log.Printf("launch image: %v", err)
		http.Error(w, "no launch image", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	if r.Method != http.MethodHead {
		w.Write(b)
	}
}

// hexColour parses #rrggbb.
func hexColour(s string) (color.RGBA, error) {
	b, err := hex.DecodeString(strings.TrimPrefix(s, "#"))
	if err != nil || len(b) != 3 || !strings.HasPrefix(s, "#") {
		return color.RGBA{}, fmt.Errorf("colour %q", s)
	}
	return color.RGBA{b[0], b[1], b[2], 0xff}, nil
}

// mix is CSS color-mix(in srgb, a p%, b), each channel rounded.
func mix(a, b color.RGBA, p float64) color.RGBA {
	ch := func(x, y uint8) uint8 { return uint8(math.Round(float64(x)*p + float64(y)*(1-p))) }
	return color.RGBA{ch(a.R, b.R), ch(a.G, b.G), ch(a.B, b.B), 0xff}
}

var (
	markPathRE   = regexp.MustCompile(`<path d="([^"]*)"`)
	markStrokeRE = regexp.MustCompile(`stroke-width="([^"]*)"`)
)

// markSource is base.html's "mark" as written. Read from the file, not
// through Mark: the templates' funcs include launchLinks, which hashes
// this, and Mark parses with them.
func markSource() (string, error) {
	b, err := templateFS.ReadFile("templates/base.html")
	if err != nil {
		return "", err
	}
	_, m, ok := strings.Cut(string(b), `{{define "mark"}}`)
	if m, _, ok2 := strings.Cut(m, "{{end}}"); ok && ok2 && !strings.Contains(m, "{{") {
		return m, nil
	}
	return "", fmt.Errorf("mark: no plain mark template in base.html")
}

// markSegments is base.html's "mark", read as the drawing needs it: its
// paths' segments in the 15x15 box, stroked 1 wide with round joins. Its
// paths are absolute M, L, V and Z; anything else is an error, never a
// guess.
func markSegments() ([][4]float64, error) {
	m, err := markSource()
	if err != nil {
		return nil, err
	}
	if sw := markStrokeRE.FindAllStringSubmatch(m, -1); len(sw) != 1 || sw[0][1] != "1" || !strings.Contains(m, `stroke-linejoin="round"`) {
		return nil, fmt.Errorf("mark: not one stroke 1 wide with round joins")
	}
	ds := markPathRE.FindAllStringSubmatch(m, -1)
	if len(ds) == 0 {
		return nil, fmt.Errorf("mark: no paths")
	}
	var segs [][4]float64
	for _, d := range ds {
		s, err := pathSegments(d[1])
		if err != nil {
			return nil, err
		}
		segs = append(segs, s...)
	}
	return segs, nil
}

// pathSegments is one path's d as line segments (x0, y0, x1, y1).
func pathSegments(d string) ([][4]float64, error) {
	var segs [][4]float64
	var cmd byte
	var x, y, sx, sy float64
	started := false
	i := 0
	num := func() (float64, error) {
		for i < len(d) && (d[i] == ' ' || d[i] == ',') {
			i++
		}
		j := i
		if j < len(d) && (d[j] == '-' || d[j] == '+') {
			j++
		}
		dot := false
		for j < len(d) && (d[j] >= '0' && d[j] <= '9' || d[j] == '.' && !dot) {
			dot = dot || d[j] == '.'
			j++
		}
		v, err := strconv.ParseFloat(d[i:j], 64)
		if err != nil {
			return 0, fmt.Errorf("mark: path %q at %d", d, i)
		}
		i = j
		return v, nil
	}
	lineTo := func(nx, ny float64) {
		segs = append(segs, [4]float64{x, y, nx, ny})
		x, y = nx, ny
	}
	for {
		for i < len(d) && (d[i] == ' ' || d[i] == ',') {
			i++
		}
		if i == len(d) {
			break
		}
		if c := d[i]; c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' {
			if !strings.ContainsRune("MLVZ", rune(c)) || c != 'M' && !started {
				return nil, fmt.Errorf("mark: path command %q", c)
			}
			cmd = c
			i++
			if c == 'Z' {
				lineTo(sx, sy)
				continue
			}
		}
		switch cmd {
		case 'M', 'L':
			nx, err := num()
			if err != nil {
				return nil, err
			}
			ny, err := num()
			if err != nil {
				return nil, err
			}
			if cmd == 'M' {
				x, y, sx, sy, started = nx, ny, nx, ny, true
				cmd = 'L' // further pairs are lines, as in SVG
			} else {
				lineTo(nx, ny)
			}
		case 'V':
			ny, err := num()
			if err != nil {
				return nil, err
			}
			lineTo(x, ny)
		default:
			return nil, fmt.Errorf("mark: path %q: a number after %q", d, cmd)
		}
	}
	for _, s := range segs {
		for _, v := range s {
			if v < 0 || v > 15 {
				return nil, fmt.Errorf("mark: a point outside the 15x15 box")
			}
		}
	}
	return segs, nil
}

// drawLaunch draws one launch image: the screen in the scheme's --bg, and
// the mark centred at 160 points square in the watermark's colour, as
// the empty list shows it.
func drawLaunch(z launchSize, sc launchScheme) ([]byte, error) {
	bg, err := hexColour(sc.BG)
	if err != nil {
		return nil, err
	}
	fg, err := hexColour(sc.FG)
	if err != nil {
		return nil, err
	}
	img, err := drawMark(z.W*z.Scale, z.H*z.Scale, launchMarkSide*z.Scale, bg, mix(fg, bg, launchMarkMix/100.0))
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&b, img); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// drawMark is a w x h image in bg with the mark centred in ink, side
// pixels square. Each pixel's cover is by its centre's distance to the
// nearest segment (a stroke with round joins), antialiased over one
// pixel and clipped to the mark's box, where both stems end. The image is
// paletted: a ramp from the background to the ink.
func drawMark(w, h, side int, bg, ink color.RGBA) (*image.Paletted, error) {
	segs, err := markSegments()
	if err != nil {
		return nil, err
	}
	steps := 1
	for _, d := range []int{int(ink.R) - int(bg.R), int(ink.G) - int(bg.G), int(ink.B) - int(bg.B)} {
		steps = max(steps, d, -d)
	}
	pal := make(color.Palette, steps+1)
	for k := range pal {
		pal[k] = mix(ink, bg, float64(k)/float64(steps))
	}

	ox, oy := (w-side)/2, (h-side)/2
	unit := float64(side) / 15
	half := unit / 2
	cover := make([]float64, side*side)
	for _, s := range segs {
		ax, ay, bx, by := s[0]*unit, s[1]*unit, s[2]*unit, s[3]*unit
		x0 := max(0, int(math.Floor(min(ax, bx)-half-1)))
		x1 := min(side-1, int(math.Ceil(max(ax, bx)+half+1)))
		y0 := max(0, int(math.Floor(min(ay, by)-half-1)))
		y1 := min(side-1, int(math.Ceil(max(ay, by)+half+1)))
		dx, dy := bx-ax, by-ay
		l2 := dx*dx + dy*dy
		for py := y0; py <= y1; py++ {
			for px := x0; px <= x1; px++ {
				cx, cy := float64(px)+0.5, float64(py)+0.5
				t := 0.0
				if l2 > 0 {
					t = min(1, max(0, ((cx-ax)*dx+(cy-ay)*dy)/l2))
				}
				ex, ey := cx-(ax+t*dx), cy-(ay+t*dy)
				c := min(1, max(0, half+0.5-math.Sqrt(ex*ex+ey*ey)))
				if i := py*side + px; c > cover[i] {
					cover[i] = c
				}
			}
		}
	}
	img := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	for py := range side {
		row := img.Pix[(oy+py)*img.Stride+ox:]
		for px := range side {
			row[px] = uint8(math.Round(cover[py*side+px] * float64(steps)))
		}
	}
	return img, nil
}
