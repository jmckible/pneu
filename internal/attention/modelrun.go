package attention

import (
	"context"
	"errors"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jmckible/pneu/internal/attention/model"
	"github.com/jmckible/pneu/internal/notmuch"
)

// Classifier is a model backend (internal/attention/model: Claude, Exec).
// Prompt names what a call is keyed by in the ledger; Classify judges one
// message, failing with a *model.Error.
type Classifier interface {
	Prompt() string
	Classify(ctx context.Context, in model.Input) (model.Answer, error)
}

// ModelState is an account's model, a closed set.
type ModelState string

const (
	ModelOff ModelState = "off" // no model configured, or attention off
	ModelOK  ModelState = "ok"
	// ModelWaiting: a call failed (Reason says how), and nothing is sent
	// until the backoff ends.
	ModelWaiting ModelState = "waiting"
	// ModelCapped: today's calls (UTC) reached the daily cap.
	ModelCapped ModelState = "capped"
	// ModelDisabled: off until the daemon restarts: no binary at startup,
	// or a run failed an isolation check (Reason).
	ModelDisabled ModelState = "disabled"
)

// ModelStatus is an account's model state and, while waiting or
// disabled, the reason: a model.Code.
type ModelStatus struct {
	State  ModelState
	Reason model.Code
}

// Backoff after a failed call.
const (
	backoffFirst = time.Minute
	backoffMax   = time.Hour
)

// ModelStatus is the account's model status.
func (e *Engine) ModelStatus(account string) ModelStatus {
	a, ok := e.accts[account]
	if !ok || e.lock == nil {
		return ModelStatus{State: ModelOff}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return e.modelStatusLocked(a, e.now())
}

func (e *Engine) modelStatusLocked(a *acct, now time.Time) ModelStatus {
	switch {
	case a.model == "":
		return ModelStatus{State: ModelOff}
	case a.off != "":
		return ModelStatus{ModelDisabled, a.off}
	case now.Before(a.until):
		return ModelStatus{ModelWaiting, a.failed}
	case !a.callsErr && a.calls.count(dayOf(now), dayOf(now).Add(24*time.Hour)) >= e.dailyCap:
		return ModelStatus{State: ModelCapped}
	case len(a.mailWait) > 0:
		return ModelStatus{ModelWaiting, model.CodeMail}
	}
	return ModelStatus{State: ModelOK}
}

// callable: the model may be called now. Waiting on a message's mail
// holds only that message.
func callable(s ModelStatus) bool {
	return s.State == ModelOK || s.State == ModelWaiting && s.Reason == model.CodeMail
}

// mailWait is a message whose mail didn't read from the database: it isn't
// taken before until, and each further failure doubles backoff.
type mailWait struct {
	until   time.Time
	backoff time.Duration
}

func dayOf(t time.Time) time.Time { return t.UTC().Truncate(24 * time.Hour) }

// noteModelLocked reports a change of the account's model status to
// OnModel.
func (e *Engine) noteModelLocked(a *acct, now time.Time) {
	if s := e.modelStatusLocked(a, now); s != a.reported {
		a.reported = s
		if e.onModel != nil {
			go e.onModel(a.name)
		}
	}
}

func (e *Engine) loadCallsLocked(a *acct) bool {
	c, err := loadCalls(e.dir, a.name)
	if err != nil {
		if !a.callsErr {
			log.Printf("attention %s: %v", a.name, err)
		}
		a.callsErr = true
		return false
	}
	a.calls, a.callsErr = c, false
	return true
}

// modelable reports a verdict a model may replace: a rule's that isn't
// final, or the model's own made under another effective prompt (the
// notes or PromptVersion changed); in the inbox, settled (no verification
// retry due), decided under the rules as they are, and not sent under
// this prompt, or sent and answered (the answer is taken again, with no
// call). A user's verdict, a final rule's and a kept one never are.
func (e *Engine) modelable(a *acct, id string, v Verdict) bool {
	if v.Kept || !v.Out.IsZero() || !v.Retry.IsZero() || v.Rev != a.file.Revision || !validID(id) {
		return false
	}
	if r, ok := a.calls.get(id, a.cls.Prompt()); ok && !r.answered() {
		return false
	}
	return v.By == ByRule && !v.Final || v.By == ByModel && v.Prompt != a.cls.Prompt()
}

// queueLocked, at the end of a pass, lines up the inbox's modelable
// messages newest first: mail no model has judged, so new mail goes ahead
// of backfill, then the model's own verdicts made under another prompt.
func (e *Engine) queueLocked(a *acct, inbox []inboxMessage) {
	if a.cls == nil {
		return
	}
	a.queue = a.queue[:0]
	var again []string
	for _, m := range inbox {
		if v, ok := a.file.Verdicts[m.id]; ok && e.modelable(a, m.id, v) {
			if v.By == ByModel {
				again = append(again, m.id)
			} else {
				a.queue = append(a.queue, m.id)
			}
		}
	}
	a.queue = append(a.queue, again...)
	for id := range a.mailWait {
		if !slices.Contains(a.queue, id) {
			delete(a.mailWait, id)
		}
	}
}

// runModel sends the account's queue to its model, one call at a time,
// after each pass and when a backoff or the day's cap ends, until ctx
// ends.
func (e *Engine) runModel(ctx context.Context, a *acct) {
	for {
		var due <-chan time.Time
		var t *time.Timer
		if at := e.modelWake(a); !at.IsZero() {
			t = time.NewTimer(max(at.Sub(e.now()), time.Second))
			due = t.C
		}
		select {
		case <-ctx.Done():
		case <-a.modelKick:
		case <-due:
		}
		if t != nil {
			t.Stop()
		}
		if ctx.Err() != nil {
			return
		}
		a.mu.Lock()
		e.noteModelLocked(a, e.now())
		a.mu.Unlock()
		e.modelBatch(ctx, a)
	}
}

// modelWake is when a waiting or capped account's state next changes by
// the clock alone; zero when it won't.
func (e *Engine) modelWake(a *acct) time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := e.now()
	switch s := e.modelStatusLocked(a, now); s.State {
	case ModelWaiting:
		if s.Reason == model.CodeMail {
			var first time.Time
			for _, w := range a.mailWait {
				if first.IsZero() || w.until.Before(first) {
					first = w.until
				}
			}
			return first
		}
		return a.until
	case ModelCapped:
		return dayOf(now).Add(24 * time.Hour)
	}
	return time.Time{}
}

// failedLocked takes a failed call: an isolation failure, or a program
// that changed into one pneu won't run, turns the backend off until
// restart; anything else waits, doubling.
func (e *Engine) failedLocked(a *acct, code model.Code, now time.Time) {
	if code.Disables() {
		a.off = code
	} else {
		a.backoff = min(max(2*a.backoff, backoffFirst), backoffMax)
		a.until, a.failed = now.Add(a.backoff), code
	}
	log.Printf("attention %s: model: %s", a.name, code)
	e.noteModelLocked(a, now)
}

// modelChangeEvery coalesces the OnChange calls of a run of answers: each
// answer changes who decided its message (data-attn-by, and which message
// a row's sender preview names), and each OnChange refreshes every open
// list.
const modelChangeEvery = 5 * time.Second

// modelBatch runs modelOne until it stops, calling OnChange for what the
// answers wrote at once for the first, then at most every
// modelChangeEvery, and once more at the end.
func (e *Engine) modelBatch(ctx context.Context, a *acct) {
	var last time.Time
	for e.modelOne(ctx, a) {
		if a.dirty.Load() && time.Since(last) >= modelChangeEvery {
			a.dirty.Store(false)
			e.changed(a, true)
			last = time.Now()
		}
	}
	if a.dirty.Swap(false) {
		e.changed(a, true)
	}
}

// errLeft: the message left the inbox, or its files changed, since its
// verdict was made; its turn is dropped (the pass judges it again).
var errLeft = errors.New("attention: the message left the inbox or changed")

// modelOne makes at most one call: the queue's next modelable message,
// still in the inbox with the files its verdict was judged from, reserved
// durably in the ledger before the model starts, under the cap at that
// moment; its answer committed by the commit rule (over exactly the
// verdict that was read, under the rules that were read, never over a
// user's) only if the message is still in the inbox with those files. It
// reports whether to go straight on to the next.
func (e *Engine) modelOne(ctx context.Context, a *acct) bool {
	if ctx.Err() != nil || a.cls == nil || e.lock == nil || (e.readOnly != nil && e.readOnly(a.name)) {
		return false
	}
	a.mu.Lock()
	if e.healthLocked(a) != HealthOK || !callable(e.modelStatusLocked(a, e.now())) {
		a.mu.Unlock()
		return false
	}
	id, expect := e.nextLocked(a, e.now())
	rev, prompt := a.file.Revision, a.cls.Prompt()
	recorded, ok := a.calls.get(id, prompt)
	replay := ok && recorded.answered()
	a.mu.Unlock()
	if id == "" {
		return false
	}

	if replay {
		// Answered under this prompt before: the answer again, no call.
		if err := e.stillThere(ctx, a, id, expect.Files); err != nil {
			return e.mailMissed(ctx, a, id, err)
		}
		e.mailRead(a, id)
		return e.commitAnswer(a, id, expect, rev, prompt, recorded.Kind, recorded.Attention)
	}

	in, err := e.input(ctx, a, id, expect.Files)
	if err != nil {
		return e.mailMissed(ctx, a, id, err)
	}
	e.mailRead(a, id)
	a.mu.Lock()
	now := e.now()
	if a.callsErr && !e.loadCallsLocked(a) {
		e.failedLocked(a, model.CodeLedger, now)
		a.mu.Unlock()
		return false
	}
	if e.healthLocked(a) != HealthOK || !callable(e.modelStatusLocked(a, now)) {
		a.queue = append([]string{id}, a.queue...) // capped meanwhile: its turn comes again
		a.mu.Unlock()
		return false
	}
	if cur, ok := a.file.Verdicts[id]; !ok || !cur.equal(expect) || a.file.Revision != rev || !e.modelable(a, id, cur) {
		a.mu.Unlock()
		return true
	}
	if err := e.reserveLocked(a, id, now); err != nil {
		e.failedLocked(a, model.CodeLedger, now)
		a.mu.Unlock()
		return false
	}
	e.noteModelLocked(a, now)
	a.mu.Unlock()

	ans, err := a.cls.Classify(ctx, in)
	if err == nil {
		err = checkAnswer(ans)
	}
	if err != nil {
		code := model.CodeOf(err)
		if ctx.Err() != nil || code == model.CodeCanceled {
			return false
		}
		a.mu.Lock()
		e.failedLocked(a, code, e.now())
		a.mu.Unlock()
		return false
	}
	kind, level := Kind(ans.Kind), Level(ans.Attention)
	a.mu.Lock()
	a.backoff, a.until, a.failed = 0, time.Time{}, ""
	e.recordLocked(a, id, prompt, kind, level)
	e.noteModelLocked(a, e.now())
	a.mu.Unlock()
	if err := e.stillThere(ctx, a, id, expect.Files); err != nil {
		return e.mailMissed(ctx, a, id, err)
	}
	return e.commitAnswer(a, id, expect, rev, prompt, kind, level)
}

// nextLocked takes the queue's next modelable message, passing over (and
// keeping) any whose mail is waiting to be read again; "" when none.
func (e *Engine) nextLocked(a *acct, now time.Time) (string, Verdict) {
	var held []string
	defer func() { a.queue = append(held, a.queue...) }()
	for len(a.queue) > 0 {
		next := a.queue[0]
		a.queue = a.queue[1:]
		if w, ok := a.mailWait[next]; ok && now.Before(w.until) {
			held = append(held, next)
			continue
		}
		if v, ok := a.file.Verdicts[next]; ok && e.modelable(a, next, v) {
			return next, v
		}
	}
	return "", Verdict{}
}

// commitAnswer writes a model's answer for id over exactly expect, under
// the rules at rev, by the commit rule.
func (e *Engine) commitAnswer(a *acct, id string, expect Verdict, rev uint64, prompt string, kind Kind, level Level) bool {
	v := Verdict{Kind: kind, Attention: level, By: ByModel, Final: true,
		Verified: expect.Verified, At: e.now(), Arrived: expect.Arrived, Files: expect.Files, Rev: rev, Prompt: prompt}
	wrote, _, err := e.commit(a, rev, []decided{{id: id, expect: &expect, v: v, visible: true}})
	if wrote {
		a.dirty.Store(true)
	}
	return err == nil
}

// recordLocked keeps an answer with its reservation. A ledger that won't
// take it only costs a call the next time this prompt is due again: the
// reservation still blocks.
func (e *Engine) recordLocked(a *acct, id, prompt string, kind Kind, level Level) {
	next := a.calls.answered(id, prompt, kind, level)
	err := saveCalls(e.dir, a.name, next)
	var renamed *renamedError
	if err == nil || errors.As(err, &renamed) {
		a.calls = next
	}
	if err != nil {
		log.Printf("attention %s: %v", a.name, err)
	}
}

// mailMissed takes a message whose mail couldn't be had for its turn. One
// that left the inbox or changed is dropped (the pass judges it again); a
// database that didn't answer holds that message alone, doubling from
// backoffFirst to backoffMax, and the rest go on. It reports whether to
// go straight on to the next.
func (e *Engine) mailMissed(ctx context.Context, a *acct, id string, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if errors.Is(err, errLeft) || errors.Is(err, errGone) || errors.Is(err, notmuch.ErrNotFound) {
		delete(a.mailWait, id)
		e.noteModelLocked(a, e.now())
		return true
	}
	now := e.now()
	w := a.mailWait[id]
	w.backoff = min(max(2*w.backoff, backoffFirst), backoffMax)
	w.until = now.Add(w.backoff)
	if a.mailWait == nil {
		a.mailWait = map[string]mailWait{}
	}
	a.mailWait[id] = w
	a.queue = append(a.queue, id)
	log.Printf("attention %s: model: %s", a.name, model.CodeMail)
	e.noteModelLocked(a, now)
	return true
}

// mailRead clears a message's wait once its mail has read.
func (e *Engine) mailRead(a *acct, id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.mailWait[id]; ok {
		delete(a.mailWait, id)
		e.noteModelLocked(a, e.now())
	}
}

// stillThere checks the message is in the inbox with the files its
// verdict was judged from (files, a fileKey).
func (e *Engine) stillThere(ctx context.Context, a *acct, id, files string) error {
	msgs, err := a.mail.Headers(ctx, notmuch.IDsQuery([]string{id}))
	if err != nil {
		return err
	}
	for _, m := range msgs {
		if m.ID == id {
			return present(m, files)
		}
	}
	return errLeft
}

func present(m notmuch.Message, files string) error {
	if !slices.Contains(m.Tags, "inbox") || fileKey(m.Filename) != files {
		return errLeft
	}
	return nil
}

// checkAnswer holds an answer to the verdict file's own sets once more: a
// kind, and an attention below Now.
func checkAnswer(ans model.Answer) error {
	k, err := ParseKind(ans.Kind)
	if err != nil || k == KindNone {
		return &model.Error{Code: model.CodeAnswer}
	}
	l, err := ParseLevel(ans.Attention)
	if err != nil || l == Now {
		return &model.Error{Code: model.CodeAnswer}
	}
	return nil
}

// reserveLocked records the call durably before it is made. A write
// whose directory sync failed may be on disk or may not be after a power
// loss: memory keeps the reservation (the message isn't sent in this
// process's life), and the call isn't made. A later reservation's write,
// durable, carries it.
func (e *Engine) reserveLocked(a *acct, id string, now time.Time) error {
	next := a.calls.reserved(id, a.cls.Prompt(), now, a.file.Verdicts)
	err := saveCalls(e.dir, a.name, next)
	if err == nil {
		a.calls = next
		return nil
	}
	log.Printf("attention %s: %v", a.name, err)
	var renamed *renamedError
	if errors.As(err, &renamed) {
		a.calls = next
	}
	return err
}

// input is the message as the model reads it (A8), only while it is in
// the inbox with the files its verdict was judged from: From, To, Cc, Subject
// and Date as notmuch decodes them, the List-Id and the bulk headers off
// the file deciding read, the first inline text/plain part (none: the
// visible text of the first inline text/html part, htmlText's; neither:
// headers alone), and the date and subject of the sender's earlier mail
// (Input.Encode bounds and cleans each).
func (e *Engine) input(ctx context.Context, a *acct, id, files string) (model.Input, error) {
	msg, err := a.mail.Message(ctx, id)
	if err != nil {
		return model.Input{}, err
	}
	if err := present(msg, files); err != nil {
		return model.Input{}, err
	}
	m, err := readMessage(a.maildir, msg.Filename)
	if err != nil {
		return model.Input{}, err
	}
	defer m.close()
	h := msg.Headers
	in := model.Input{From: h["From"], To: h["To"], Cc: h["Cc"], Subject: h["Subject"], Date: h["Date"], Bulk: m.h.bulk()}
	if hdr := m.copies[0].hdr; hdr != nil {
		if ids := hdr.Values("List-Id"); len(ids) > 0 {
			in.ListID = strings.TrimSpace(ids[0])
			if d, err := addressParser.WordDecoder.DecodeHeader(in.ListID); err == nil {
				in.ListID = d
			}
		}
	}
	if p := notmuch.PlainPart(msg.Body); p != nil {
		in.Body = p.Content
	} else if p := notmuch.HTMLPart(msg.Body); p != nil {
		in.Body = htmlText(p.Content, model.MaxBody)
	}
	if in.Earlier, err = e.earlier(ctx, a, id, senderOf(h["From"]), msg.Timestamp); err != nil {
		return model.Input{}, err
	}
	return in, nil
}

// Earlier mail: what the model is shown of the sender's other mail.
const (
	earlierWindow = 14 * 24 * time.Hour
	// earlierAsk is how many a lookup asks notmuch for: its from: is a
	// phrase, so a few may be another address's, dropped after.
	earlierAsk = 20
)

// earlier is the date and subject of up to model.MaxEarlier other messages
// from the message's one From address (from, senderOf's; "" for none)
// dated in the earlierWindow before it (at, its timestamp), newest
// first, any tags: nothing else about them.
func (e *Engine) earlier(ctx context.Context, a *acct, id, from string, at int64) ([]model.Earlier, error) {
	q := earlierQuery(from, at)
	if q == "" {
		return nil, nil
	}
	msgs, err := a.mail.Recent(ctx, q, earlierAsk)
	if err != nil {
		return nil, err
	}
	var out []model.Earlier
	for _, m := range msgs {
		if len(out) == model.MaxEarlier {
			break
		}
		if m.ID == id || m.Timestamp > at || m.Timestamp < at-int64(earlierWindow/time.Second) || senderOf(m.Headers["From"]) != from {
			continue
		}
		out = append(out, model.Earlier{Date: m.Headers["Date"], Subject: m.Headers["Subject"]})
	}
	return out, nil
}

// earlierQuery is the notmuch query for mail from addr dated in the
// earlierWindow up to at (fromQuery).
func earlierQuery(addr string, at int64) string {
	return fromQuery(addr, at-int64(earlierWindow/time.Second), at)
}

// fromQuery is the notmuch query for mail from addr dated from since to
// at. The address goes in as a phrase of its words alone (letters and
// digits; everything else separates them), so nothing in it is ever query
// syntax: a quote, a parenthesis, an operator or a wildcard can't widen or
// break the query. A phrase can match a longer address too; the caller
// compares each From exactly. "" for no address, no date, or an address
// with no words.
func fromQuery(addr string, since, at int64) string {
	words := strings.FieldsFunc(addr, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if len(words) == 0 || at <= 0 {
		return ""
	}
	return `from:"` + strings.Join(words, " ") + `" and date:@` + strconv.FormatInt(since, 10) + "..@" + strconv.FormatInt(at, 10)
}

// senderOf is a From value's one mailbox address, its local part exactly
// as written and its domain lowercased (Sales@ and sales@ are two
// senders; a domain has no case); "" unless it is exactly one. For the
// sender's earlier mail only: deciding and rules read From lowercased.
func senderOf(v string) string {
	if !oneMailbox(v) {
		return ""
	}
	a, err := addressParser.Parse(v)
	if err != nil {
		return ""
	}
	i := strings.LastIndexByte(a.Address, '@')
	if i < 0 {
		return ""
	}
	return a.Address[:i] + strings.ToLower(a.Address[i:])
}
