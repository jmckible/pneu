package web

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/jmckible/pneu/internal/attention"
)

type fakeAttention struct {
	noCorrections
	mu     sync.Mutex
	kicked []string
	// quieted are Quiet's ids; onQuiet, if set, runs first.
	quieted []string
	onQuiet func(ids []string)
}

func (f *fakeAttention) Quiet(_ string, ids []string) {
	if f.onQuiet != nil {
		f.onQuiet(ids)
	}
	f.mu.Lock()
	f.quieted = append(f.quieted, ids...)
	f.mu.Unlock()
}

func (*fakeAttention) On(string) bool                 { return true }
func (*fakeAttention) Health(string) attention.Health { return attention.HealthOK }
func (*fakeAttention) Model(string) string            { return "" }
func (*fakeAttention) Snapshot(string) attention.Snapshot {
	return attention.MakeSnapshot(true, 0, nil)
}
func (f *fakeAttention) Kick(account string) {
	f.mu.Lock()
	f.kicked = append(f.kicked, account)
	f.mu.Unlock()
}

// Undoing an archive returns mail to the inbox, perhaps with no verdict,
// and the push that follows may report nothing changed: the write itself
// kicks a pass. Taking mail out of the inbox doesn't.
func TestTagKicksAttention(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	att := &fakeAttention{}
	f.s.Attention = att
	k := find(t, rows(t, f.s, "/"), "Kitchen quote")
	tagOK(t, f.s, form("account", "personal", "ids", esc(k.MsgIDs...), "action", "archive"))
	if len(att.kicked) != 0 {
		t.Fatalf("archive kicked %v", att.kicked)
	}
	tagOK(t, f.s, form("action", "undo"))
	if !slices.Equal(att.kicked, []string{"personal"}) {
		t.Fatalf("undo kicked %v", att.kicked)
	}
}

// Mail a write returns to the inbox goes quiet first, while it is still
// out of the inbox (no arrival can be recorded for it); taking mail out
// doesn't.
func TestTagQuietsAttention(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	att := &fakeAttention{}
	f.s.Attention = att
	acct := f.s.byName["personal"]
	k := find(t, rows(t, f.s, "/"), "Kitchen quote")
	att.onQuiet = func(ids []string) {
		in, err := f.s.lookup(context.Background(), acct, ids, "tag:inbox")
		if err != nil || len(in) != 0 {
			t.Errorf("quiet after the write: %v %v", in, err)
		}
	}
	for _, action := range []string{"archive", "trash", "spam"} {
		att.quieted = nil
		tagOK(t, f.s, form("account", "personal", "ids", esc(k.MsgIDs...), "action", action))
		if len(att.quieted) != 0 {
			t.Fatalf("%s quieted %v", action, att.quieted)
		}
		tagOK(t, f.s, form("action", "undo"))
		if !slices.Equal(att.quieted, k.MsgIDs) {
			t.Fatalf("undoing %s quieted %v, want %v", action, att.quieted, k.MsgIDs)
		}
	}
}
