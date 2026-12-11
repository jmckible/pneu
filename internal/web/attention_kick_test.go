package web

import (
	"slices"
	"sync"
	"testing"

	"github.com/jmckible/pneu/internal/attention"
)

type fakeAttention struct {
	noCorrections
	mu     sync.Mutex
	kicked []string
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
