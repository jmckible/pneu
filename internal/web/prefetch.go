package web

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jmckible/pneu/internal/imgstore"
	"github.com/jmckible/pneu/internal/notmuch"
	"github.com/jmckible/pneu/internal/prefetch"
)

// The prefetch pass's mail (prefetch.Mail; docs/trackers.md, "Settled for
// 4d"). It reads through notmuch.Account, never Server.message, which logs
// a Message-ID and an error's words, and logs nothing: an error goes back
// to the pass, which logs counts. The body is analyze's, the bytes /body
// sends, so the generation is the page's; the state is imgState's, handed
// the time this read found.

var errNoAccount = errors.New("web: no such account")

// AccountReady: the account's first pull has completed (readOnly's test).
func (s *Server) AccountReady(account string) bool {
	_, ok := s.byName[account]
	return ok && !s.readOnly(account)
}

// MailRevision is the account database's "uuid lastmod".
func (s *Server) MailRevision(ctx context.Context, account string) (string, error) {
	acct, ok := s.byName[account]
	if !ok {
		return "", errNoAccount
	}
	return acct.Revision(ctx)
}

// MailSince is every message whose lastmod is from or later, spam and
// trash included; every message when from < 0.
func (s *Server) MailSince(ctx context.Context, account string, from int64) ([]string, error) {
	acct, ok := s.byName[account]
	if !ok {
		return nil, errNoAccount
	}
	q := "*"
	if from >= 0 {
		q = "lastmod:" + strconv.FormatInt(from, 10) + ".."
	}
	return acct.AllMessageIDs(ctx, q)
}

// pageID: an id a page or a generation could name (Server.message's
// test).
func pageID(id string) bool { return id != "" && !strings.ContainsAny(id, "\r\n\x00") }

// MailHeads reads ids's headers, chunked as the tag path chunks its
// lookups. An id it doesn't answer for is gone.
func (s *Server) MailHeads(ctx context.Context, account string, ids []string) ([]prefetch.Head, error) {
	acct, ok := s.byName[account]
	if !ok {
		return nil, errNoAccount
	}
	want := map[string]bool{}
	var ask []string
	for _, id := range ids {
		if pageID(id) && !want[id] {
			want[id] = true
			ask = append(ask, id)
		}
	}
	var out []prefetch.Head
	for _, c := range chunkIDs(ask) {
		msgs, err := acct.Headers(ctx, notmuch.IDsQuery(c))
		if err != nil {
			return nil, err
		}
		for _, m := range msgs {
			if !want[m.ID] {
				continue
			}
			want[m.ID] = false
			t, ok := imgstore.Newest(acct.Maildir, m.Filename)
			out = append(out, prefetch.Head{ID: m.ID, Newest: t, TimeOK: ok, Held: holdImages(m.Tags)})
		}
	}
	return out, nil
}

// MailFrame reads one message whole. One observation decides (D9): the
// newest time of this read's own file list and this read's tags are what
// the state is worked out from.
func (s *Server) MailFrame(ctx context.Context, account, id string) (prefetch.Frame, error) {
	acct, ok := s.byName[account]
	if !ok {
		return prefetch.Frame{}, errNoAccount
	}
	if !pageID(id) {
		return prefetch.Frame{}, prefetch.ErrGone
	}
	m, err := acct.Message(ctx, id)
	if errors.Is(err, notmuch.ErrNotFound) {
		return prefetch.Frame{}, prefetch.ErrGone
	}
	if err != nil {
		return prefetch.Frame{}, err
	}
	t, tok := imgstore.Newest(acct.Maildir, m.Filename)
	f := prefetch.Frame{TimeOK: tok}
	an := analyze(&m)
	if an.Kind != "html" || s.Images == nil {
		return f, nil
	}
	f.HTML, f.Content = true, an.Body.Content
	f.Gen = imgstore.Gen(m.ID, "body", []byte(f.Content))
	f.State = s.imgStateAt(acct, &m, f.Gen, func() (time.Time, bool) { return t, tok })
	return f, nil
}
