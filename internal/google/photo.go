package google

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// photoHosts are the only hosts a photo is fetched from (docs/contacts.md
// C4). Provisional: the People API documents lh3 as its example, and the
// rest are its siblings; the owner's trial records which hosts real
// photo URLs name (PhotoHost's counts), and this list is fixed from that.
var photoHosts = [...]string{
	"lh3.googleusercontent.com",
	"lh4.googleusercontent.com",
	"lh5.googleusercontent.com",
	"lh6.googleusercontent.com",
}

// PhotoHosts is a copy of the photo host list.
func PhotoHosts() []string { return append([]string(nil), photoHosts[:]...) }

// The photo fetch's bounds (C4).
const (
	// PhotoSize is the sz asked for: the phone's 40pt monogram at 3x.
	PhotoSize = 128
	// MaxPhoto caps a photo's body.
	MaxPhoto = 256 << 10
	// MaxPhotoSide bounds both sides of a photo, in pixels.
	MaxPhotoSide = 512
	// PhotoQuality is the re-encoded JPEG's quality.
	PhotoQuality = 85
)

// PhotoHost is the list's entry for raw's host when raw is an https URL
// on it: the string is pneu's own constant, never raw's text, so it's
// safe to count by. ok is false for any other URL (count those as one).
func PhotoHost(raw string) (host string, ok bool) {
	_, host, ok = photoURL(raw)
	return host, ok
}

// photoURL parses raw as a photo URL: https, a host on the list (its
// entry is host), no user, port or opaque part.
func photoURL(raw string) (u *url.URL, host string, ok bool) {
	if !printable(raw, maxPhotoURL) {
		return nil, "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Port() != "" {
		return nil, "", false
	}
	for _, h := range photoHosts {
		if strings.EqualFold(u.Host, h) {
			return u, h, true
		}
	}
	return nil, "", false
}

// Photo fetches the photo at raw, a People photo URL, at PhotoSize, with
// no token, and returns it re-encoded as JPEG: pixels pneu drew, nothing
// else the file carried. raw must be https on a PhotoHosts host, or the
// fetch fails with CodeHost and nothing is sent. A 404 or 410 is CodeGone;
// any other answer but a 200 with an image/jpeg or image/png body of at
// most MaxPhoto bytes that decodes as its type, both sides at most
// MaxPhotoSide, is a failure.
func (a *API) Photo(ctx context.Context, raw string) ([]byte, error) {
	u, host, ok := photoURL(raw)
	if !ok {
		return nil, fail(OpPhoto, CodeHost)
	}
	q := u.Query()
	q.Set("sz", strconv.Itoa(PhotoSize))
	path := u.EscapedPath()
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	status, header, b, err := a.do(ctx, request{op: OpPhoto, host: host, method: http.MethodGet,
		path: path, query: q, max: MaxPhoto, accept: "image/jpeg, image/png"})
	if err != nil {
		return nil, err
	}
	switch {
	case status == http.StatusNotFound || status == http.StatusGone:
		return nil, fail(OpPhoto, CodeGone)
	case status != http.StatusOK:
		return nil, fail(OpPhoto, classify(status, nil, false)) // a photo host's body is never read
	}
	mt, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil {
		return nil, fail(OpPhoto, CodeUnknown)
	}
	img, err := decodePhoto(mt, b)
	if err != nil {
		return nil, fail(OpPhoto, CodeUnknown)
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: PhotoQuality}); err != nil {
		return nil, fail(OpPhoto, CodeUnknown)
	}
	return out.Bytes(), nil
}

// decodePhoto decodes b as mt, the decoder chosen by the answer's type
// and never by sniffing, after reading its size from the header alone.
// It's drawn over white, so a PNG's transparency isn't JPEG's black.
func decodePhoto(mt string, b []byte) (image.Image, error) {
	var (
		config func([]byte) (image.Config, error)
		decode func([]byte) (image.Image, error)
	)
	switch mt {
	case "image/jpeg":
		config = func(b []byte) (image.Config, error) { return jpeg.DecodeConfig(bytes.NewReader(b)) }
		decode = func(b []byte) (image.Image, error) { return jpeg.Decode(bytes.NewReader(b)) }
	case "image/png":
		config = func(b []byte) (image.Config, error) { return png.DecodeConfig(bytes.NewReader(b)) }
		decode = func(b []byte) (image.Image, error) { return png.Decode(bytes.NewReader(b)) }
	default:
		return nil, errShape
	}
	c, err := config(b)
	if err != nil || c.Width < 1 || c.Height < 1 || c.Width > MaxPhotoSide || c.Height > MaxPhotoSide {
		return nil, errShape
	}
	src, err := decode(b)
	if err != nil {
		return nil, errShape
	}
	r := src.Bounds()
	if r.Dx() != c.Width || r.Dy() != c.Height {
		return nil, errShape
	}
	dst := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), src, r.Min, draw.Over)
	return dst, nil
}
