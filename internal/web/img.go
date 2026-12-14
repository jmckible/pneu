package web

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/jmckible/pneu/internal/imgstore"
	"github.com/jmckible/pneu/internal/notmuch"
	"github.com/jmckible/pneu/internal/strictjson"
)

// The image proxy's routes (docs/trackers.md, 4b): GET /img serves what
// the store holds and never fetches; POST /img loads a message's own
// images into it. Both are on the phone as on the desk (4d). Nothing here
// logs a URL, a request's body or a fetch's error: a category at most.

const (
	// maxImgBody bounds POST /img's body; maxImgURLs its URLs, each at most
	// maxImgURLBytes (the fetcher's contract).
	maxImgBody     = 64 << 10
	maxImgURLs     = 100
	maxImgURLBytes = 2048
	// maxImgPart bounds a part number as the request writes it.
	maxImgPart = 1 << 20
)

// imgBase is a generation's prefix on this origin, which /body's and the
// POST's images map into: /img/<account>/<gen>/.
func imgBase(account, gen string) string {
	return "/img/" + url.PathEscape(account) + "/" + gen + "/"
}

// imgPaths is the store's map as the page uses it: URL → path.
func imgPaths(account, gen string, images map[string]int) map[string]string {
	out := make(map[string]string, len(images))
	base := imgBase(account, gen)
	for u, n := range images {
		out[u] = base + strconv.Itoa(n)
	}
	return out
}

// img handles GET /img/{account}/{gen}/{n}: a file the generation's
// committed index names, whole (no Range is honoured, no validator is
// sent), under part-sandbox with the index's type and length. It refuses
// any request whose one Sec-Fetch-Dest isn't image before reading a file.
// account, gen and n are each parsed before any path is built.
func (s *Server) img(w http.ResponseWriter, r *http.Request) {
	if s.Images == nil {
		http.NotFound(w, r)
		return
	}
	if !ImageDest(r) {
		http.Error(w, "an image route answers only an image", http.StatusForbidden)
		return
	}
	acct, ok := s.account(r)
	gen := r.PathValue("gen")
	n, nok := imgstore.ParseN(r.PathValue("n"))
	// The path as sent is the one this image has: no escaped spelling of a
	// segment is another URL for it.
	if !ok || !imgstore.ValidGen(gen) || !nok || r.URL.EscapedPath() != imgBase(acct.Name, gen)+strconv.Itoa(n) {
		http.NotFound(w, r)
		return
	}
	f, typ, size, ok := s.Images.Open(acct.Name, gen, n)
	if !ok {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", typ)
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	usePolicy(w, PolicyPart)
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		io.CopyN(w, f, size)
	}
}

// imgAsk is POST /img's body.
type imgAsk struct {
	gen         string
	part        int
	hasPart     bool
	urls        []string
	auto, retry bool
}

var errImgAsk = errors.New("img: malformed request")

// parseImgAsk reads the body strictly: one JSON object, each key once, no
// unknown key; gen 64 lowercase hex; part a plain integer; urls at most
// maxImgURLs strings of at most maxImgURLBytes; auto and retry booleans.
// urls is required, and so is gen without a part.
func parseImgAsk(b []byte) (imgAsk, error) {
	var a imgAsk
	haveURLs := false
	err := strictjson.Whole(b, func(dec *json.Decoder, key string) error {
		var err error
		switch key {
		case "gen":
			if a.gen, err = strictjson.String(dec, 64); err == nil && !imgstore.ValidGen(a.gen) {
				err = errImgAsk
			}
		case "part":
			var n uint64
			n, err = strictjson.Uint(dec, maxImgPart)
			a.part, a.hasPart = int(n), true
		case "urls":
			haveURLs = true
			a.urls = []string{}
			err = strictjson.Array(dec, maxImgURLs, func(int) error {
				u, err := strictjson.String(dec, maxImgURLBytes)
				a.urls = append(a.urls, u)
				return err
			})
		case "auto":
			a.auto, err = strictjson.Bool(dec)
		case "retry":
			a.retry, err = strictjson.Bool(dec)
		default:
			return strictjson.ErrUnknown
		}
		return err
	})
	if err != nil || !haveURLs || !a.hasPart && a.gen == "" {
		return imgAsk{}, errImgAsk
	}
	return a, nil
}

// imgLoad handles POST /img/{account}/{msgid}: the message's own images,
// the ones its frame names, loaded into the generation's cache (R5). The
// frame is the HTML body, or with part one of the attachments the thread
// page lists that the viewer renders as a mail frame (HTML or Markdown).
// Without part, gen must be the body's current generation (409 and the
// page fetches /body again); with part it is checked if given, and the
// answer names it. auto: nobody clicked, so unless the frame is legacy or
// evicted nothing starts. The answer is {gen, images, failed, more}.
func (s *Server) imgLoad(w http.ResponseWriter, r *http.Request) {
	if s.Images == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxImgBody)
	b, err := io.ReadAll(r.Body)
	if err != nil {
		if errors.As(err, new(*http.MaxBytesError)) {
			http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "unreadable", http.StatusBadRequest)
		}
		return
	}
	ask, err := parseImgAsk(b)
	if err != nil {
		http.Error(w, "malformed", http.StatusBadRequest)
		return
	}
	acct, m, ok := s.message(w, r)
	if !ok {
		return
	}
	content, where, ok := s.imgFrame(w, r, acct, &m, ask)
	if !ok {
		return
	}
	gen := imgstore.Gen(m.ID, where, []byte(content))
	if ask.gen != "" && ask.gen != gen {
		http.Error(w, "not the message's current generation", http.StatusConflict)
		return
	}
	start := true
	if ask.auto {
		switch s.imgState(acct, &m, gen) {
		case imgstore.Legacy, imgstore.Evicted:
		default:
			start = false
		}
	}
	ans, err := s.Images.Load(r.Context(), imgstore.Ask{
		Account: acct.Name, Gen: gen, Content: content, URLs: ask.urls, Retry: ask.retry, Start: start,
	})
	if err != nil {
		log.Printf("img %s: the cache refused a load", acct.Name)
		http.Error(w, "the image cache failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(struct {
		Gen    string            `json:"gen"`
		Images map[string]string `json:"images"`
		Failed map[string]string `json:"failed"`
		More   bool              `json:"more"`
	}{gen, imgPaths(acct.Name, gen, ans.Images), ans.Failed, ans.More})
}

// imgFrame is the content a POST's URLs must occur in, and its
// generation's where: the HTML body, or the attachment ask names, by the
// effective type the thread page used (analyze's attachments, never the
// body's own part). It answers 404 itself.
func (s *Server) imgFrame(w http.ResponseWriter, r *http.Request, acct notmuch.Account, m *notmuch.Message, ask imgAsk) (content, where string, ok bool) {
	an := analyze(m)
	if !ask.hasPart {
		if an.Kind != "html" {
			http.NotFound(w, r)
			return "", "", false
		}
		return an.Body.Content, "body", true
	}
	found := false
	for _, a := range an.Attachments {
		if a.Part != ask.part {
			continue
		}
		switch partView(effectiveType(a.Type, a.Name), false) {
		case "html", "markdown":
			found = true
		}
	}
	if !found || an.Body != nil && an.Body.ID == ask.part {
		http.NotFound(w, r)
		return "", "", false
	}
	body, _, err := acct.Part(r.Context(), m.ID, ask.part)
	if err != nil {
		log.Printf("img %s: part: notmuch failed", acct.Name)
		http.Error(w, "notmuch failed", http.StatusInternalServerError)
		return "", "", false
	}
	return string(body), strconv.Itoa(ask.part), true
}

// imgState is a frame's state: held for spam and trash, else the
// ledger's and Gmail's time's (imgstore.State), the message's files read
// for their time only when it is asked.
func (s *Server) imgState(acct notmuch.Account, m *notmuch.Message, gen string) imgstore.State {
	return s.imgStateAt(acct, m, gen, func() (time.Time, bool) {
		return imgstore.Newest(acct.Maildir, m.Filename)
	})
}

// imgStateAt is imgState with the files' newest time given: the prefetch
// pass hands over the time its own read of m found, so one observation
// decides (MailFrame).
func (s *Server) imgStateAt(acct notmuch.Account, m *notmuch.Message, gen string, newest func() (time.Time, bool)) imgstore.State {
	return s.Images.State(acct.Name, gen, holdImages(m.Tags), newest)
}

// bodyImages are /body's image fields, desk and phone (docs/trackers.md,
// "Settled"): the body's generation, its state, and its maps, both empty
// when held, whatever the cache holds.
type bodyImages struct {
	Gen    string            `json:"gen"`
	State  string            `json:"state"`
	Images map[string]string `json:"images"`
	Failed map[string]string `json:"failed"`
}

func (s *Server) bodyImages(acct notmuch.Account, m *notmuch.Message, html string) *bodyImages {
	gen := imgstore.Gen(m.ID, "body", []byte(html))
	st := s.imgState(acct, m, gen)
	out := &bodyImages{Gen: gen, State: string(st), Images: map[string]string{}, Failed: map[string]string{}}
	if st != imgstore.Held {
		images, failed := s.Images.Maps(acct.Name, gen)
		out.Images, out.Failed = imgPaths(acct.Name, gen, images), failed
	}
	return out
}
