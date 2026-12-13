package web

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/notmuch"
)

// A mail notification's words (docs/phone.md "What buzzes"): what the
// phone listener asks for at the moment of each transmission, read then
// from the database and the verdicts, never remembered from the arrival.

// The notification's bounds, in code points: the worker cuts at 64 and
// 400 itself; the server's are tighter so the payload is far inside
// webpush.MaxPayload whatever JSON escaping does to them.
const (
	BuzzSenderMax  = 64
	BuzzSubjectMax = 180
)

// buzzBadgeWait bounds the badge's scan, so a slow one leaves time for
// the message's own lookup within the phone's read bound.
const buzzBadgeWait = 3 * time.Second

// Buzz is one mail notification: the sender's name, the subject, the
// thread's path on the phone and its id (the push Topic's), and the count
// of unread threads at now for the badge (-1 when it can't be counted
// whole).
type Buzz struct {
	Sender, Subject, Path, Thread string
	Badge                         int
}

// ErrNoBuzz: the message doesn't buzz now (read, out of the inbox, gone,
// or its verdict no longer now by rule on a verified sender).
var ErrNoBuzz = errors.New("web: the message doesn't buzz")

// Buzz is the notification for account's message id if, now, the message
// is unread and in the inbox (as the database says) and attention's
// BuzzCheck passes on the files it has now; else ErrNoBuzz, or the error
// that kept it from knowing (nothing is sent on either). The optional
// reads (the thread, the badge's scan) come first; the message's own
// lookup and BuzzCheck are the last reads, so a read, an archive or a
// correction during the scan stops the notification. A badge that can't
// be counted is left out; it never stands in for that lookup.
func (s *Server) Buzz(ctx context.Context, account, id string) (Buzz, error) {
	a, ok := s.byName[account]
	if !ok || s.Attention == nil {
		return Buzz{}, ErrNoBuzz
	}
	// Cheap first: no scan for a message that doesn't buzz.
	if _, err := s.buzzing(ctx, a, id); err != nil {
		return Buzz{}, err
	}
	thread, err := a.ThreadOf(ctx, id)
	if err != nil {
		return Buzz{}, err
	}
	path := "/"
	if config.ValidName(account) && threadIDRE.MatchString(thread) {
		path = "/t/" + account + "/" + thread
	} else {
		thread = ""
	}
	badge := s.nowThreads(ctx)
	m, err := s.buzzing(ctx, a, id)
	if err != nil {
		return Buzz{}, err
	}
	name, addr := splitAddress(m.Headers["From"])
	b := Buzz{Sender: buzzText(cmpOr(name, addr), BuzzSenderMax), Subject: buzzText(m.Headers["Subject"], BuzzSubjectMax), Path: path, Thread: thread, Badge: badge}
	if b.Sender == "" {
		b.Sender = "pneu"
	}
	if b.Subject == "" {
		b.Subject = "(no subject)"
	}
	return b, nil
}

// buzzing is the message if the database has it unread in the inbox now
// and attention's BuzzCheck passes on its files as read here.
func (s *Server) buzzing(ctx context.Context, a notmuch.Account, id string) (*notmuch.Message, error) {
	msgs, err := a.Headers(ctx, notmuch.IDsQuery([]string{id})+" and tag:inbox and tag:unread")
	if err != nil {
		return nil, err
	}
	for i := range msgs {
		if m := &msgs[i]; m.ID == id && m.Match {
			if !s.Attention.BuzzCheck(a.Name, id, m.Filename) {
				return nil, ErrNoBuzz
			}
			return m, nil
		}
	}
	return nil, ErrNoBuzz
}

func cmpOr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// nowThreads is the unread threads at now across the sorted accounts, from
// the bar's tally; -1 if any sorted account's can't be read whole.
func (s *Server) nowThreads(ctx context.Context) int {
	ctx, cancel := context.WithTimeout(ctx, buzzBadgeWait)
	defer cancel()
	n := 0
	for _, a := range s.Accounts {
		if !s.attnActive(a.Name) {
			continue
		}
		v, stable, err := s.scan(ctx, a, scanUnread)
		if err != nil || !stable {
			return -1
		}
		n += v.(*unreadTally).counts.Now
	}
	return n
}

// buzzText is s as a notification shows it: valid UTF-8 without control
// or format characters (a bidi override among them), each run of space
// one space, at most max code points (the last an ellipsis when cut).
func buzzText(s string, max int) string {
	var out []rune
	space := false
	for _, r := range strings.ToValidUTF8(s, "\uFFFD") {
		if unicode.IsSpace(r) {
			space = len(out) > 0
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError {
			continue
		}
		if space {
			out = append(out, ' ')
			space = false
		}
		out = append(out, r)
		if len(out) > max {
			break
		}
	}
	if len(out) > max {
		out = append(out[:max-1], '…')
	}
	return string(out)
}
