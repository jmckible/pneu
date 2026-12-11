package attention

import (
	"cmp"
	"context"
	"errors"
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

// decide is docs/attention.md "Deciding", steps 2 to 6 (a user verdict,
// step 1, is never handed to it): the user's rule, mail kept read, GitHub,
// a known correspondent, bulk headers, otherwise. kept says the message
// was read when pneu first judged it (Verdict.Kept). The sender is
// verified only where the answer can raise attention. temporary says a
// verification it needed failed for now: the verdict is what an
// unverified sender gets, and the pass asks again later. Errors are ctx's
// or the known set unreadable: no verdict.
func (j judge) decide(ctx context.Context, m *message, kept bool) (v Verdict, temporary bool, err error) {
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
	if h.bulk() {
		kind = KindBulk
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
			if !raise {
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
		if found.From && found.GitHub && githubNow[h.GitHubCc] && j.github[githubOwner(h.List, h.ListName)] {
			return verdict(KindNotification, Now, true), false, nil
		}
		if found.From {
			// The reason header, else the Cc's: GitHub sends either.
			reason := cmp.Or(h.GitHub, h.GitHubCc)
			level := Later
			switch reason {
			case "review_requested", "mention", "assign", "author", "approval_requested", "security_alert", "invitation":
				level = Today
			}
			return verdict(KindNotification, level, true), false, nil
		}
	}
	if h.From != "" && !j.own(h.From) && !h.HasList && !h.Unsub && !h.Precedence && !h.Auto {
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
	if h.bulk() {
		return verdict(KindBulk, Later, false), temporary, nil
	}
	return verdict(KindNone, Today, false), temporary, nil
}
