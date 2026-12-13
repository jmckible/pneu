package web

import (
	_ "embed"
	"errors"
	"net/http"
	"strings"
)

// The phone's notifications (docs/phone.md, "The service worker", "Web
// Push" and "As built: step 5a"): the one worker script, and the page's
// state, subscribe and unsubscribe. The subscriptions, the confirmation
// and the sending are the phone listener's (phone.Server, PhoneNotify);
// this side parses and answers.

// PhoneWorkerPath is the one script that can become a service worker on
// the phone's origin, and PhoneWorkerScope its registration's scope: as
// wide as the script's path allows without Service-Worker-Allowed, which
// is never sent, and holding no page and no route.
const (
	PhoneWorkerPath  = "/phone/push/worker.js"
	PhoneWorkerScope = "/phone/push/"
)

//go:embed templates/phone-worker.js
var phoneWorkerJS []byte

// PhoneNotify is the phone listener's notifications, which PhoneHandler's
// guard provides: each call is for the phone id, as Identify judged it,
// holding its session.
type PhoneNotify interface {
	// NotifyState is the phone's notifications, as its page shows them.
	NotifyState(id PhoneID) NotifyView
	// Subscribe takes the subscription the phone's browser holds: the
	// same as the active or pending one is nothing new; another becomes
	// the pending one and is sent its number. Errors are the ErrNotify*.
	Subscribe(id PhoneID, sub NotifySub) (NotifyView, error)
	// Unsubscribe deletes the phone's subscriptions, active and pending.
	Unsubscribe(id PhoneID) (NotifyView, error)
}

// NotifySub is a subscription as the page posts it, unparsed: the
// listener parses it (webpush.ParseSubscription, the only way in). Key
// is the applicationServerKey it was made under, as the browser reports
// it ("" when it doesn't). Tap: the user's tap on Turn on sent it, not a
// page opening (which only re-sends what its browser holds).
type NotifySub struct {
	Endpoint, P256DH, Auth, Key string
	Tap                         bool
}

// The states a phone's notifications are in, the only words NotifyView's
// State carries.
const (
	NotifyOff         = "off"         // no subscription
	NotifyWaiting     = "waiting"     // a pending one, its number sent or being sent
	NotifyOn          = "on"          // an active one, none pending
	NotifyBroken      = "broken"      // the active one was refused, or the pending one's number couldn't be sent
	NotifyUnavailable = "unavailable" // the server can't take one (no key, no state file)
)

// NotifyView is the page's view of its phone's notifications. It never
// carries an endpoint, a key of the subscription's or the number.
type NotifyView struct {
	State string `json:"state"`
	// Name is the phone's record, for the command the page shows.
	Name string `json:"name"`
	// Key is the server's applicationServerKey (base64url), when it has
	// one.
	Key string `json:"key,omitempty"`
	// Sent, while waiting: sending | sent.
	Sent string `json:"sent,omitempty"`
	// Active: an active subscription is still in place (waiting on a
	// changed one, or broken).
	Active bool `json:"active,omitempty"`
	// Wait: seconds until another new subscription is taken (ErrNotifyWait).
	Wait int `json:"wait,omitempty"`
	// Error is a refusal's code, in the answers that carry one.
	Error string `json:"error,omitempty"`
}

// Subscribe's refusals.
var (
	ErrNotifyBad         = errors.New("not a subscription pneu takes")
	ErrNotifyStaleKey    = errors.New("the subscription was made under another key")
	ErrNotifyWait        = errors.New("a new subscription too soon after the last")
	ErrNotifyUnavailable = errors.New("notifications are unavailable")
)

// maxNotifyForm bounds a subscribe's body: an endpoint is at most 2,048
// bytes, the keys under 100 each.
const maxNotifyForm = 4 << 10

// notifyFields are a subscribe's fields, each exactly once, nothing else.
var notifyFields = []string{"endpoint", "p256dh", "auth", "key", "ask"}

// phoneWorker is the worker script, under its own class. routed has let
// only a browser's worker fetch (Service-Worker: script) reach it.
func (s *Server) phoneWorker(w http.ResponseWriter, r *http.Request) {
	usePolicy(w, PolicyPhoneWorker)
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Write(phoneWorkerJS)
}

// notifier is the request's phone and its listener's notifications.
func notifier(w http.ResponseWriter, r *http.Request) (PhoneNotify, PhoneID, bool) {
	p, ok := phoneOf(r)
	n, has := p.g.(PhoneNotify)
	if !ok || !has || !p.id.Paired {
		tagJSON(w, http.StatusServiceUnavailable, NotifyView{State: NotifyUnavailable, Error: "unavailable"})
		return nil, PhoneID{}, false
	}
	return n, p.id, true
}

func (s *Server) notifyState(w http.ResponseWriter, r *http.Request) {
	n, id, ok := notifier(w, r)
	if !ok {
		return
	}
	tagJSON(w, http.StatusOK, n.NotifyState(id))
}

func (s *Server) notifySubscribe(w http.ResponseWriter, r *http.Request) {
	n, id, ok := notifier(w, r)
	if !ok {
		return
	}
	sub, ok := notifyForm(w, r)
	if !ok {
		tagJSON(w, http.StatusBadRequest, NotifyView{Error: "bad-subscription"})
		return
	}
	v, err := n.Subscribe(id, sub)
	switch {
	case err == nil:
		tagJSON(w, http.StatusOK, v)
	case errors.Is(err, ErrNotifyBad):
		v.Error = "bad-subscription"
		tagJSON(w, http.StatusBadRequest, v)
	case errors.Is(err, ErrNotifyStaleKey):
		v.Error = "stale-key"
		tagJSON(w, http.StatusConflict, v)
	case errors.Is(err, ErrNotifyWait):
		v.Error = "wait"
		tagJSON(w, http.StatusTooManyRequests, v)
	default:
		v.State, v.Error = NotifyUnavailable, "unavailable"
		tagJSON(w, http.StatusServiceUnavailable, v)
	}
}

func (s *Server) notifyUnsubscribe(w http.ResponseWriter, r *http.Request) {
	n, id, ok := notifier(w, r)
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		tagJSON(w, http.StatusBadRequest, NotifyView{Error: "bad-request"})
		return
	}
	v, err := n.Unsubscribe(id)
	if err != nil {
		v.State, v.Error = NotifyUnavailable, "unavailable"
		tagJSON(w, http.StatusServiceUnavailable, v)
		return
	}
	tagJSON(w, http.StatusOK, v)
}

// notifyForm reads a subscribe's form: urlencoded, its five fields each
// exactly once and nothing else, no query, within maxNotifyForm. The
// values are the listener's to judge.
func notifyForm(w http.ResponseWriter, r *http.Request) (NotifySub, bool) {
	ct := r.Header.Get("Content-Type")
	if r.URL.RawQuery != "" || !strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
		return NotifySub{}, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxNotifyForm)
	if err := r.ParseForm(); err != nil || len(r.PostForm) != len(notifyFields) {
		return NotifySub{}, false
	}
	v := map[string]string{}
	for _, f := range notifyFields {
		vs := r.PostForm[f]
		if len(vs) != 1 {
			return NotifySub{}, false
		}
		v[f] = vs[0]
	}
	if v["ask"] != "tap" && v["ask"] != "open" {
		return NotifySub{}, false
	}
	return NotifySub{Endpoint: v["endpoint"], P256DH: v["p256dh"], Auth: v["auth"], Key: v["key"], Tap: v["ask"] == "tap"}, true
}
