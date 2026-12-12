package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jmckible/pneu/internal/link/linktest"
	"github.com/jmckible/pneu/internal/testmail"
	"github.com/jmckible/pneu/internal/web"
)

// admitView is what the daemon makes of one `view` off the wire: read
// under MaxEvent, decoded, held to shape.
func admitView(t *testing.T, ev web.ViewEvent, set map[string]bool) (web.ViewEvent, bool) {
	t.Helper()
	wire := web.EncodeEvent("view", ev)
	got, err := newSSEReader(bytes.NewReader(wire), MaxEvent).next()
	if err != nil {
		t.Fatal(err)
	}
	if got.over {
		return web.ViewEvent{}, false
	}
	var e web.ViewEvent
	if !decode(got.data, &e) {
		return web.ViewEvent{}, false
	}
	return cleanView(e, set)
}

// Every view the server can send passes the daemon's checks: a write
// naming more threads than a view may carry, by count or by bytes, names
// none, which pages read as "anything may have changed".
func TestServerViewsAdmitted(t *testing.T) {
	long := strings.Repeat("a", 32) // the longest account name config allows
	set := map[string]bool{"personal": true, long: true}
	refs := func(n int, account string, width int) []web.ThreadRef {
		out := make([]web.ThreadRef, n)
		for i := range out {
			out[i] = web.ThreadRef{Account: account, Thread: fmt.Sprintf("%0*x", width, i)}
		}
		return out
	}
	// raw: whether the daemon would take the view with every thread named.
	for _, c := range []struct {
		name       string
		refs       []web.ThreadRef
		named, raw bool
	}{
		{"1000 threads", refs(web.MaxViewThreads, "personal", 16), true, true},
		{"1001 threads", refs(web.MaxViewThreads+1, "personal", 16), false, false},
		{"1000 long refs", refs(web.MaxViewThreads, long, 64), false, false},
		{"520 long refs", refs(520, long, 64), false, true}, // past MaxViewData, under MaxEvent
		{"400 long refs", refs(400, long, 64), true, true},
	} {
		ev := web.ViewEvent{Epoch: "abcd", Gen: 7, From: strings.Repeat("0", 32), Threads: web.ViewThreads(c.refs)}
		got, ok := admitView(t, ev, set)
		if !ok || got.Gen != 7 || (len(got.Threads) == len(c.refs)) != c.named || (!c.named && got.Threads != nil) {
			t.Errorf("%s: admitted %v, %d threads", c.name, ok, len(got.Threads))
		}
		if _, ok := admitView(t, web.ViewEvent{Epoch: "abcd", Gen: 7, Threads: c.refs}, set); ok != c.raw {
			t.Errorf("%s: unbounded admitted %v", c.name, ok)
		}
	}
}

// One desk write over 1,001 threads, through the real server, the link
// and the daemon: the page beside it still hears of it.
func TestLargeWriteReachesClientPages(t *testing.T) {
	env := testmail.Setup(t)
	p := env.Account(t, "personal")
	dir := filepath.Join(p.Root, "gmail", "mail", "cur")
	var ids []string
	for i := range web.MaxViewThreads + 1 {
		id := fmt.Sprintf("bulk-%04d@lists.example", i)
		msg := fmt.Sprintf("From: list@lists.example\nTo: robin@hale.example\nSubject: Bulletin %d\nDate: Mon, 1 Jun 2026 09:00:00 +0000\nMessage-ID: <%s>\n\nbulletin\n", i, id)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("bulk-%04d:2,", i)), []byte(msg), 0o644); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, url.QueryEscape(id))
	}
	p.Notmuch(t, "new", "--quiet")
	p.Notmuch(t, "tag", "+inbox", "--", "from:list@lists.example")

	keys := linktest.NewKeys(t)
	port, _, _ := realPeerServerOn(t, env, keys, serverTS{}, nil)
	r := newRig(t, keys, port, nil)
	r.waitUp()
	pg := r.page()
	h := pg.handshaken()

	body := url.Values{"action": {"archive"}, "account": {"personal"}, "ids": {strings.Join(ids, " ")}}.Encode()
	resp, out := r.do(r.req("POST", "/tag", body, nil))
	if resp.StatusCode != 200 {
		t.Fatalf("archive: %d %s", resp.StatusCode, out)
	}
	var wrote struct {
		IDs []string `json:"ids"`
		Gen uint64   `json:"gen"`
	}
	if err := json.Unmarshal([]byte(out), &wrote); err != nil || len(wrote.IDs) != len(ids) || wrote.Gen != h.Gen+1 {
		t.Fatalf("archive answer %s", out)
	}
	ev := pg.until("view", ownLinkUp)
	var v web.ViewEvent
	if err := json.Unmarshal(ev.data, &v); err != nil || v.Gen != wrote.Gen || v.Threads != nil {
		t.Fatalf("view %s", ev.data)
	}
}
