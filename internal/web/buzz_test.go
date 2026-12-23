package web

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/attention"
)

// buzzAttention is levelAttention with each message's verdict, and a
// BuzzCheck that refuses as the engine's does on the account's health and
// the verdict (the files and rules revision are the engine's own test).
type buzzAttention struct {
	*levelAttention
	v map[string]attention.Verdict
	// after runs after each BuzzCheck, with the count so far; snap runs
	// at each Snapshot (the badge's scan reads one per account).
	calls int
	after func(n int)
	snap  func()
	files [][]string
}

func (b *buzzAttention) BuzzCheck(account, id string, files []string) bool {
	v, ok := b.v[id]
	ok = ok && b.levelAttention.Snapshot(account).Sorted && v.Buzzes() && len(files) > 0
	b.calls++
	b.files = append(b.files, files)
	if b.after != nil {
		b.after(b.calls)
	}
	return ok
}

func (b *buzzAttention) Snapshot(account string) attention.Snapshot {
	if b.snap != nil {
		b.snap()
	}
	return b.levelAttention.Snapshot(account)
}

// A mail notification's words come from the database at the moment of
// asking: the sender's name, the subject, the thread's path, the unread
// threads at now; and only while the message is unread, in the inbox, its
// account sorted and its verdict one that buzzes.
func TestBuzz(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	const id = "20260923151204.m4g1c@mail.quillmate.example"
	at := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	buzzing := attention.Verdict{Kind: attention.KindPerson, Attention: attention.Now, By: attention.ByRule, Final: true, Verified: true, At: at, Arrived: at}
	ba := &buzzAttention{levelAttention: f, v: map[string]attention.Verdict{id: buzzing}}
	s.Attention = ba
	ctx := context.Background()
	acct := s.byName["personal"]
	thread, err := acct.ThreadOf(ctx, id)
	if err != nil || thread == "" {
		t.Fatal(thread, err)
	}
	b, err := s.Buzz(ctx, "personal", id)
	want := Buzz{Sender: "Quillmate", Subject: "Your Quillmate sign-in link", Path: "/t/personal/" + thread, Thread: thread, Badge: 1}
	if err != nil || b != want {
		t.Fatalf("%+v %v\nwant %+v", b, err, want)
	}
	for name, setup := range map[string]func(){
		"a correction": func() { v := buzzing; v.By = attention.ByUser; ba.v[id] = v },
		"no arrival":   func() { v := buzzing; v.Arrived = time.Time{}; ba.v[id] = v },
		"unsorted":     func() { f.setHealth("personal", attention.HealthMail) },
	} {
		setup()
		if _, err := s.Buzz(ctx, "personal", id); !errors.Is(err, ErrNoBuzz) {
			t.Errorf("%s: %v", name, err)
		}
		ba.v[id] = buzzing
		f.setHealth("personal", "")
	}
	// A correction that lands while the database is read wins.
	ba.calls, ba.after = 0, func(n int) {
		if n == 1 {
			v := buzzing
			v.By = attention.ByUser
			ba.v[id] = v
		}
	}
	if _, err := s.Buzz(ctx, "personal", id); !errors.Is(err, ErrNoBuzz) {
		t.Errorf("corrected during the reads: %v", err)
	}
	ba.v[id], ba.after = buzzing, nil
	for _, account := range []string{"work", "nobody"} {
		if _, err := s.Buzz(ctx, account, id); !errors.Is(err, ErrNoBuzz) {
			t.Errorf("%s: %v", account, err)
		}
	}
	// The message's own lookup and BuzzCheck are the last reads: read at
	// the desk while the badge is counted, it doesn't buzz.
	ba.files = nil
	ba.snap = func() {
		ba.snap = nil
		if err := acct.Tag(ctx, []string{"-unread"}, []string{id}); err != nil {
			t.Error(err)
		}
	}
	if _, err := s.Buzz(ctx, "personal", id); !errors.Is(err, ErrNoBuzz) || len(ba.files) != 1 {
		t.Errorf("read during the badge's scan: %v, %d checks", err, len(ba.files))
	}
	if err := acct.Tag(ctx, []string{"+unread"}, []string{id}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Buzz(ctx, "personal", id); err != nil || len(ba.files) != 3 || len(ba.files[2]) == 0 || !slices.Equal(ba.files[1], ba.files[2]) {
		t.Errorf("unread again: %v, files %q", err, ba.files)
	}
	if err := acct.Tag(ctx, []string{"-unread"}, []string{id}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Buzz(ctx, "personal", id); !errors.Is(err, ErrNoBuzz) {
		t.Errorf("read: %v", err)
	}
	if err := acct.Tag(ctx, []string{"+unread", "-inbox"}, []string{id}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Buzz(ctx, "personal", id); !errors.Is(err, ErrNoBuzz) {
		t.Errorf("archived: %v", err)
	}
}

// What a notification shows of a header: plain, one line, bounded.
func TestBuzzText(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in   string
		max  int
		want string
	}{
		{"  Ada \t Lovelace\r\n", 64, "Ada Lovelace"},
		{"a‮b\u0007c​d", 64, "abcd"},
		{"bad \xff byte", 64, "bad byte"},
		{"abcdef", 6, "abcdef"},
		{"abcdefg", 6, "abcde…"},
		{strings.Repeat("é", 200), 180, strings.Repeat("é", 179) + "…"},
	} {
		if got := buzzText(c.in, c.max); got != c.want {
			t.Errorf("%q: %q, want %q", c.in, got, c.want)
		}
	}
}
