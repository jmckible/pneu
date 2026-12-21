package main

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jmckible/pneu/internal/config"
	"rsc.io/qr/coding"
)

// The code's colours and quiet zone, as the test reads them, written out
// here rather than taken from the code under test: dark modules the
// foreground, black as the 256-colour cube's 16 (#000000), on a white
// background, its 231 (#ffffff), the same in a dark terminal and a light
// one, no theme's palette; and four light modules round the code, as
// ISO 18004 asks (zbarimg reads one; a camera wants the four).
const (
	wantInk   = "\x1b[38;5;16;48;5;231m"
	wantReset = "\x1b[0m"
	wantQuiet = 4
)

// readQRText is qrText read back: the module grid its half blocks draw,
// the quiet zone included, refusing anything it wouldn't write.
func readQRText(t *testing.T, s, indent string) [][]bool {
	t.Helper()
	var grid [][]bool
	for _, l := range strings.Split(strings.TrimSuffix(s, "\n"), "\n") {
		body, ok := strings.CutPrefix(l, indent+wantInk)
		if !ok {
			t.Fatalf("a line without its indent and colours: %q", l)
		}
		body, ok = strings.CutSuffix(body, wantReset)
		if !ok {
			t.Fatalf("a line without its reset: %q", l)
		}
		var top, bottom []bool
		for _, r := range body {
			switch r {
			case '█':
				top, bottom = append(top, true), append(bottom, true)
			case '▀':
				top, bottom = append(top, true), append(bottom, false)
			case '▄':
				top, bottom = append(top, false), append(bottom, true)
			case ' ':
				top, bottom = append(top, false), append(bottom, false)
			default:
				t.Fatalf("a character qrText doesn't write: %q", r)
			}
		}
		grid = append(grid, top, bottom)
	}
	side := len(grid[0])
	if len(grid) == side+1 {
		// An odd side: the last line's lower half is below the code.
		for _, d := range grid[side] {
			if d {
				t.Fatal("a dark module below the code")
			}
		}
		grid = grid[:side]
	}
	if len(grid) != side {
		t.Fatalf("%d rows, %d columns", len(grid), side)
	}
	return grid
}

// decodeQR reads a version 1–9 byte-mode code with its quiet zone: the
// format bits (checked against their BCH code and the level and mask
// qrText asks for), then the data modules where the plan for that
// version, level and mask puts them, unmasked, and the byte segment.
func decodeQR(grid [][]bool) (string, error) {
	side := len(grid)
	for i := range side {
		for q := range wantQuiet {
			if grid[q][i] || grid[side-1-q][i] || grid[i][q] || grid[i][side-1-q] {
				return "", errors.New("a dark module in the quiet zone")
			}
		}
	}
	size := side - 2*wantQuiet
	m := func(x, y int) bool { return grid[y+wantQuiet][x+wantQuiet] }
	if size < 21 || (size-17)%4 != 0 {
		return "", errors.New("not a QR size")
	}
	v := coding.Version((size - 17) / 4)
	if v > 9 {
		return "", errors.New("not version 1 to 9")
	}
	// The format bits beside the top-left finder, most significant first
	// (as x, y: along row 8, then up column 8).
	var f uint32
	for _, p := range [][2]int{{0, 8}, {1, 8}, {2, 8}, {3, 8}, {4, 8}, {5, 8}, {7, 8}, {8, 8}, {8, 7}, {8, 5}, {8, 4}, {8, 3}, {8, 2}, {8, 1}, {8, 0}} {
		f <<= 1
		if m(p[0], p[1]) {
			f |= 1
		}
	}
	f ^= 0x5412
	rem := f
	for i := 14; i >= 10; i-- {
		if rem&(1<<i) != 0 {
			rem ^= 0x537 << (i - 10)
		}
	}
	if rem != 0 {
		return "", errors.New("the format bits fail their BCH check")
	}
	// Level L is 01 on the wire; the mask is the next three bits.
	if f>>13 != 1 || (f>>10)&7 != 0 {
		return "", errors.New("not level L, mask 0")
	}
	p, err := coding.NewPlan(v, coding.L, 0)
	if err != nil {
		return "", err
	}
	data := make([]byte, p.DataBytes)
	for y, row := range p.Pixel {
		for x, pix := range row {
			if r := pix.Role(); r != coding.Data {
				if r != coding.Check && (pix&coding.Black != 0) != m(x, y) {
					return "", errors.New("a fixed module is wrong")
				}
				continue
			}
			o := pix.Offset()
			if m(x, y) != (pix&coding.Black != 0) {
				data[o/8] |= 1 << (7 - o%8)
			}
		}
	}
	if data[0]>>4 != 4 {
		return "", errors.New("not a byte segment")
	}
	n := int(data[0]&15)<<4 | int(data[1]>>4)
	if 2+n >= len(data) {
		return "", errors.New("a segment longer than the code")
	}
	out := make([]byte, n)
	for i := range n {
		out[i] = data[1+i]<<4 | data[2+i]>>4
	}
	if data[1+n]&15 != 0 {
		return "", errors.New("no terminator")
	}
	return string(out), nil
}

func TestQRText(t *testing.T) {
	for _, link := range []string{
		"https://dell.tail0123a.ts.net:7321/#ABCD-EFGH",
		"https://a-much-longer-machine-name.tailnet-example-0123.ts.net/#2345-6789",
	} {
		s, err := qrText(link, "    ")
		if err != nil {
			t.Fatal(err)
		}
		grid := readQRText(t, s, "    ")
		got, err := decodeQR(grid)
		if err != nil || got != link {
			t.Fatalf("decoded %q, %v; want %q", got, err, link)
		}
		zbar(t, grid, link)
	}
}

// zbar has zbarimg, when it is installed, read the grid as a picture: a
// reader that shares nothing with the encoder.
func zbar(t *testing.T, grid [][]bool, want string) {
	t.Helper()
	bin, err := exec.LookPath("zbarimg")
	if err != nil {
		t.Log("no zbarimg: the independent read is skipped")
		return
	}
	const scale = 8
	img := image.NewGray(image.Rect(0, 0, len(grid)*scale, len(grid)*scale))
	for y, row := range grid {
		for x, d := range row {
			c := color.Gray{255}
			if d {
				c = color.Gray{0}
			}
			for i := range scale * scale {
				img.SetGray(x*scale+i%scale, y*scale+i/scale, c)
			}
		}
	}
	path := filepath.Join(t.TempDir(), "qr.png")
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(bin, "--quiet", "--raw", path).Output()
	if err != nil || strings.TrimSpace(string(out)) != want {
		t.Fatalf("zbarimg read %q, %v; want %q", out, err, want)
	}
}

func TestPairingWords(t *testing.T) {
	var out bytes.Buffer
	e := &phoneEnv{cfg: config.Config{Phone: &config.Phone{Port: 7321}}, stdout: &out}
	e.pairingWords("dell.tail0123a.ts.net", "ABCD-EFGH")
	s := out.String()
	link := "https://dell.tail0123a.ts.net:7321/#ABCD-EFGH"
	for _, w := range []string{
		"Scan this with the phone's camera and open the link:",
		"\n    " + link + "\n",
		"Then type the number the phone shows here.",
		"No camera? Open this in the phone's browser and type the code ABCD-EFGH there:\n\n    https://dell.tail0123a.ts.net:7321/\n",
		"pneu phone remove, then pneu phone add",
	} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in\n%s", w, s)
		}
	}
	if strings.Contains(s, "Safari") {
		t.Error("add names a browser")
	}
	narrow(t, s)
	// The QR code printed is the link's.
	var q []string
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, "    "+qrInk) {
			q = append(q, l)
		}
	}
	if len(q) == 0 {
		t.Fatal("no QR code")
	}
	if got, err := decodeQR(readQRText(t, strings.Join(q, "\n")+"\n", "    ")); err != nil || got != link {
		t.Fatalf("the printed code reads %q, %v", got, err)
	}
}

// narrow fails a line of out wider than 100 columns, a QR code's colours
// not counted.
func narrow(t *testing.T, out string) {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		l = strings.ReplaceAll(strings.ReplaceAll(l, wantInk, ""), wantReset, "")
		if n := utf8.RuneCountInString(l); n > 100 {
			t.Errorf("a line of %d columns: %q", n, l)
		}
	}
}

// A QR code that can't be drawn (a link past what a code holds) prints
// neither the code nor its heading: the link and the code as text stand.
func TestPairingWordsNoQR(t *testing.T) {
	var out bytes.Buffer
	e := &phoneEnv{cfg: config.Config{Phone: &config.Phone{Port: 7321}}, stdout: &out}
	domain := strings.Repeat("a", 3000) + ".ts.net"
	if _, err := qrText("https://"+domain+":7321/#ABCD-EFGH", ""); err == nil {
		t.Fatal("a QR code after all")
	}
	e.pairingWords(domain, "ABCD-EFGH")
	s := out.String()
	if strings.Contains(s, "Scan this") || strings.Contains(s, wantInk) || strings.ContainsAny(s, "█▀▄") {
		t.Fatalf("a QR code's heading or drawing:\n%.400s", s)
	}
	for _, w := range []string{"Open this link on the phone:\n\n    https://" + domain + ":7321/#ABCD-EFGH\n", "Then type the number the phone shows here.", "the code ABCD-EFGH there"} {
		if !strings.Contains(s, w) {
			t.Errorf("no %.80q", w)
		}
	}
}
