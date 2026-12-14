// Package attention is pneu's verdict on each inbox message (docs/attention.md):
// what it is (Kind) and whether it interrupts (Level), decided by the
// user's verdicts and rules and by header rules over a DKIM-verified
// sender, kept in $XDG_STATE_HOME/pneu/attention/<account>.json. Nothing
// here writes to notmuch or runs gmi: a verdict places a thread in a list
// and decides whether it buzzes, nothing else.
package attention

import (
	"errors"
	"time"
)

// Kind is what a message is; KindNone when nothing has said.
type Kind string

const (
	KindNone          Kind = ""
	KindPerson        Kind = "person"
	KindTransactional Kind = "transactional"
	KindNotification  Kind = "notification"
	KindBulk          Kind = "bulk"
	KindNoise         Kind = "noise"
)

// ParseKind accepts exactly the five kinds and the empty one.
func ParseKind(s string) (Kind, error) {
	switch k := Kind(s); k {
	case KindNone, KindPerson, KindTransactional, KindNotification, KindBulk, KindNoise:
		return k, nil
	}
	return "", errors.New("attention: bad kind")
}

// Level is a message's attention.
type Level string

const (
	Now   Level = "now"
	Today Level = "today"
	Later Level = "later"
	Never Level = "never"
)

// ParseLevel accepts exactly the four levels.
func ParseLevel(s string) (Level, error) {
	switch l := Level(s); l {
	case Now, Today, Later, Never:
		return l, nil
	}
	return "", errors.New("attention: bad level")
}

// rank orders the levels, Now highest; 0 for anything else.
func (l Level) rank() int {
	switch l {
	case Now:
		return 4
	case Today:
		return 3
	case Later:
		return 2
	case Never:
		return 1
	}
	return 0
}

// By is what made a verdict.
type By string

const (
	ByRule  By = "rule"
	ByModel By = "model"
	ByUser  By = "user"
)

// ParseBy accepts exactly the three.
func ParseBy(s string) (By, error) {
	switch b := By(s); b {
	case ByRule, ByModel, ByUser:
		return b, nil
	}
	return "", errors.New("attention: bad by")
}

// Verdict is one message's. Final false means a model may still replace
// it; a user verdict is always final and no pass overwrites it. Verified
// is the sender check's answer when the decision ran it, else false.
type Verdict struct {
	Kind      Kind
	Attention Level
	By        By
	Final     bool
	Verified  bool
	At        time.Time
	// Out is when a pass first found the message out of the inbox (zero
	// while it is in); KeepOut on, the verdict is dropped.
	Out time.Time
	// Arrived is when the message arrived, if its first verdict found it
	// new: unread, not quiet, its oldest file's time (Gmail's internalDate,
	// as lieer sets it) after the engine's start and within
	// ArrivalWindow before the pass (arrival.go). Set only by that first
	// verdict and carried by every verdict after it on the message, the
	// user's included; a re-decision may remove it, nothing adds it.
	Arrived time.Time

	// The rest are an automatic verdict's (by rule or model), zero on the
	// user's. Files is the hash of the file names it was judged from
	// (fileKey): another set of files is judged again. Rev is the rules'
	// revision it was decided under, and Ruled says one of the user's
	// rules decided it: a pass re-decides it when the rules move on.
	Files string
	Rev   uint64
	Ruled bool
	// Kept: the message was already read when pneu first judged it, so it
	// was read elsewhere and left in the inbox on purpose. With no rule
	// matching it is today, final, and never goes to a model; a re-decision
	// carries it, so a rule that matches later decides, and one undone
	// gives it back. A rule's verdicts alone carry it.
	Kept bool
	// Prompt is a model verdict's effective prompt (Classifier.Prompt):
	// one made under another is judged again. "" on a verdict made before
	// it was recorded, which is another.
	Prompt string
	// Tries counts verifications that failed for now (a DNS timeout);
	// Retry, while set, is when the next pass may try again. At MaxTries
	// the verdict stands as unverified.
	Tries int
	Retry time.Time
}

// Buzzes is docs/phone.md "What buzzes": the message arrived (its first
// verdict found it new), it is in the inbox as this verdict knows it, and
// it is now by rule on a verified sender. By rule at now is one of three
// decisions, each on a verified From: the user's own rule, a known
// correspondent, or a GitHub notice for an owner the user named. A user
// verdict is a correction and never buzzes, whatever it says or carries;
// a model's is never now. Kept mail never arrived.
func (v Verdict) Buzzes() bool {
	return !v.Arrived.IsZero() && v.Out.IsZero() && !v.Kept &&
		v.By == ByRule && v.Attention == Now && v.Verified
}

// same reports whether two verdicts say the same thing to a list: kind,
// attention, who, whether the user's rule decided it (a Later or Noise
// row's why-line names it: docs/inbox.md, 5), final, verified.
func (v Verdict) same(w Verdict) bool {
	return v.Kind == w.Kind && v.Attention == w.Attention && v.By == w.By && v.Ruled == w.Ruled && v.Final == w.Final && v.Verified == w.Verified
}

// equal is every field.
func (v Verdict) equal(w Verdict) bool {
	return v.same(w) && v.At.Equal(w.At) && v.Out.Equal(w.Out) && v.Arrived.Equal(w.Arrived) && v.Files == w.Files && v.Rev == w.Rev &&
		v.Kept == w.Kept && v.Prompt == w.Prompt && v.Tries == w.Tries && v.Retry.Equal(w.Retry)
}

// Rule is one of the user's: either From (an address, for mail with no
// List-Id) or List with the signing Domain seen when it was made: the
// From address's domain, when a signature by it covered From and List-Id,
// else "". A rule lowers attention on any matching message; it raises to
// Now only on a verified one (a list rule: From's domain is Domain, and
// its signature covers List-Id too), and is otherwise capped at Today (A4).
type Rule struct {
	From      string
	List      string
	Domain    string
	Attention Level
	At        time.Time
}

// key is the rule's identity: one rule per address, one per list.
func (r Rule) key() string {
	if r.From != "" {
		return "from:" + r.From
	}
	return "list:" + r.List
}

// Health is an account's attention state, a closed set.
type Health string

const (
	// HealthOff: attention is off for the account (or it isn't one).
	HealthOff Health = "off"
	HealthOK  Health = "ok"
	// HealthStore: the verdict file is unreadable, over size or
	// malformed. Nothing runs and nothing is written until it reads; lists
	// show everything in Inbox.
	HealthStore Health = "store-unreadable"
	// HealthWrite: the last write of the verdict file failed.
	HealthWrite Health = "store-unwritable"
	// HealthMail: the last pass couldn't read the account's mail.
	HealthMail Health = "mail-unreadable"
	// HealthLocked: another pneu holds the attention directory's lock, so
	// attention is off here and nothing is written.
	HealthLocked Health = "store-locked"
	// HealthFull: the user's own verdicts fill the file; new mail goes
	// unjudged.
	HealthFull Health = "store-full"
)
