package attention

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jmckible/pneu/internal/unsub"
)

// judge is what deciding needs besides the message: the verifier, the
// user's rules and their revision as the pass read them, the account's
// known correspondents (an address the user has written to, never one of
// the configured accounts' own), and the GitHub repository owners whose
// notifications may be now (lowercased).
type judge struct {
	verifier *unsub.Verifier
	rules    []Rule
	rev      uint64
	known    func(ctx context.Context, addr string) (bool, error)
	own      func(addr string) bool
	github   map[string]bool
	now      time.Time
	// text is a message's inline text as the model's input reads it
	// (notmuch.PlainPart), only while it has the files deciding read
	// (files, a fileKey); "" when it has none.
	text func(ctx context.Context, id, files string) (string, error)
}

// HeaderRules is the version of decide's rules for GitHub's mail. A store
// whose verdicts were decided under another has its automatic verdicts on
// GitHub's mail decided again, once, as a change of owners does (plan).
// 1: events and bots (docs/inbox.md, 1).
const HeaderRules = 1

// errDefer: a GitHub notice's text, needed for the event test, didn't
// read. That message keeps the verdict it has until a later pass, which
// Run schedules; the pass goes on.
var errDefer = errors.New("attention: a notice's text didn't read")

// githubEventID is the Message-ID GitHub gives an event on an issue or a
// pull request (notmuch's, without angle brackets): issue/N or pull/N,
// singular, where an issue's comments are under issues/N. A review
// request has it too; only the text tells them apart.
var githubEventID = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100}/(?:issue|pull)/[1-9][0-9]{0,9}/issue_event/[1-9][0-9]{0,19}@github\.com$`)

// githubEventLine is the first line of GitHub's own text for an event
// with nothing else to say: merged, closed, reopened, assigned, unassigned.
var githubEventLine = regexp.MustCompile(`^(?:Merged #[1-9][0-9]{0,9} into \S.*|Closed #[1-9][0-9]{0,9}(?:[ .].*)?|Reopened #[1-9][0-9]{0,9}(?:[ .].*)?|Assigned #[1-9][0-9]{0,9} to \S.*|Unassigned \S.*)$`)

// firstLine is text's first line with anything but space in it, trimmed.
func firstLine(text string) string {
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

// event is docs/inbox.md 1's test, for mail already verified under
// github.com: GitHub's event shape in the id, and GitHub's own words in
// the first line of the text, by fixed patterns. A message with more than
// one file isn't one: notmuch shows one file's text, and every file must
// pass. It can only lower: neither half proves who wrote the line.
func (j judge) event(ctx context.Context, id string, m *message) (bool, error) {
	if !githubEventID.MatchString(id) || len(m.copies) != 1 || !m.agree {
		return false, nil
	}
	text, err := j.text(ctx, id, m.key)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, fmt.Errorf("%w: %w", errDefer, err)
	}
	return githubEventLine.MatchString(firstLine(text)), nil
}

// githubNow are the reasons GitHub puts in the Cc that make a notice now
// for a repository whose owner the user named: the user asked for by name.
// team_mention isn't: a team is many people.
var githubNow = map[string]bool{"mention": true, "review_requested": true, "assign": true}

// matchRule is the user's rule for this message: a list rule by its one
// List-Id, else a From rule by its one From address. A From rule binds
// only mail with no List-Id.
func matchRule(rules []Rule, h headers) (Rule, bool) {
	key := h.key()
	if key == "" {
		return Rule{}, false
	}
	for _, r := range rules {
		if r.key() == key {
			return r, true
		}
	}
	return Rule{}, false
}

// decide is docs/attention.md "Deciding", steps 2 to 8 (a user verdict,
// step 1, is never handed to it): the user's rule, mail kept read, GitHub,
// a known correspondent, bulk headers, Auto-Submitted, otherwise. id is the message's,
// kept says it was read when pneu first judged it (Verdict.Kept). The
// sender is verified only where the answer can raise attention. temporary
// says a verification it needed failed for now: the verdict is what an
// unverified sender gets, and the pass asks again later. Errors are ctx's,
// the known set unreadable, or errDefer: no verdict.
func (j judge) decide(ctx context.Context, id string, m *message, kept bool) (v Verdict, temporary bool, err error) {
	h := m.h
	var found sigs
	check := func() error {
		s, err := m.verify(ctx, j.verifier)
		if errors.Is(err, unsub.ErrTemporary) {
			temporary = true
			return nil
		}
		found = s
		return err
	}
	verdict := func(kind Kind, level Level, final bool) Verdict {
		return Verdict{Kind: kind, Attention: level, By: ByRule, Final: final, Verified: found.From, At: j.now, Rev: j.rev}
	}
	kind := KindNone
	switch {
	case h.bulk():
		kind = KindBulk
	case h.Auto:
		kind = KindNotification
	}
	if r, ok := matchRule(j.rules, h); ok {
		level := r.Attention
		if level == Now {
			if err := check(); err != nil {
				return Verdict{}, false, err
			}
			raise := found.From
			if r.From == "" {
				raise = found.List && r.Domain != "" && r.Domain == h.domain()
			}
			// A GitHub bot never interrupts, under a rule made for its
			// repository's people too.
			if !raise || h.Bot {
				level = Today
			}
		}
		v := verdict(kind, level, true)
		v.Ruled, v.Kept = true, kept
		return v, temporary, nil
	}
	if kept {
		v := verdict(kind, Today, true)
		v.Kept = true
		return v, false, nil
	}
	if (h.GitHub != "" || h.GitHubCc != "") && h.From != "" && h.domain() == "github.com" {
		if err := check(); err != nil {
			return Verdict{}, false, err
		}
		if found.From {
			// The reason header, else the Cc's: GitHub sends either.
			reason := cmp.Or(h.GitHub, h.GitHubCc)
			level := Later
			switch reason {
			case "review_requested", "mention", "assign", "author", "approval_requested", "security_alert", "invitation":
				level = Today
			}
			event, err := j.event(ctx, id, m)
			switch {
			case err != nil:
				return Verdict{}, false, err
			case event:
				return verdict(KindNotification, Never, true), false, nil
			case h.Bot:
				// Not final: a model places it among today, later and never.
				return verdict(KindNotification, level, false), false, nil
			case found.GitHub && githubNow[h.GitHubCc] && j.github[githubOwner(h.List, h.ListName)]:
				return verdict(KindNotification, Now, true), false, nil
			}
			return verdict(KindNotification, level, true), false, nil
		}
	}
	// A GitHub bot is no correspondent, whatever the user has written to
	// its address.
	if h.From != "" && !j.own(h.From) && !h.Bot && !h.HasList && !h.Unsub && !h.Precedence && !h.Auto {
		known, err := j.known(ctx, h.From)
		if err != nil {
			return Verdict{}, false, err
		}
		if known {
			if err := check(); err != nil {
				return Verdict{}, false, err
			}
			if found.From {
				return verdict(KindPerson, Now, true), false, nil
			}
		}
	}
	// Machine mail: a model, when there is one, places it.
	if kind != KindNone {
		return verdict(kind, Later, false), temporary, nil
	}
	return verdict(KindNone, Today, false), temporary, nil
}
