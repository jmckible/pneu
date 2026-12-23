// Package google is pneu's one boundary with Google, for push sync
// (docs/push.md D6) and contacts (docs/contacts.md): OAuth for the push
// project's own client, the three Gmail calls a mailbox token makes
// (getProfile, watch, stop), the Pub/Sub calls the owner's token makes
// (topic, IAM policy, subscription, pull, acknowledge), the two People
// lists a contacts token makes, and the token-less photo fetch.
//
// Everything goes through one http.Client that reaches fixed hosts and
// nothing else: no redirects, no proxy from the environment, normal
// certificate checks. Answers are capped (MaxBody; MaxPage for a People
// list page, MaxPhoto for a photo), read into fixed shapes, and every
// failure becomes an *Error naming only the operation and a local Code.
// Nothing Google wrote is ever returned as an error's text, so nothing it
// wrote can reach a log, a command or status.json by that path; the one
// thing that leaves as data is a contact's name, address and photo URL,
// and a photo only as pixels this package re-encoded. The package never
// logs. Every call takes a context.
package google

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/jmckible/pneu/internal/google/internal/testhook"
)

// The API hosts pneu calls, and the consent screen's URL, which is only
// ever handed to a browser. The photo hosts are PhotoHosts.
const (
	TokenHost  = "oauth2.googleapis.com"
	GmailHost  = "gmail.googleapis.com"
	PubSubHost = "pubsub.googleapis.com"
	PeopleHost = "people.googleapis.com"
	AuthURL    = "https://accounts.google.com/o/oauth2/v2/auth"
)

// apiHosts are the hosts a token goes to.
var apiHosts = [...]string{TokenHost, GmailHost, PubSubHost, PeopleHost}

// MaxBody caps every answer Google sends, error bodies included, but a
// People list page's (MaxPage) and a photo's (MaxPhoto).
const MaxBody = 64 << 10

// Default per-call bounds: Timeout for every call but a pull, PullTimeout
// for a pull, which Google holds open until a message or its own limit.
const (
	DefaultTimeout     = 30 * time.Second
	DefaultPullTimeout = 90 * time.Second
)

// Options tune an API. Zero values take the defaults.
type Options struct {
	// Now is the clock for token expiry and ID-token checks; default
	// time.Now. Tests pass a fake clock's.
	Now         func() time.Time
	Timeout     time.Duration // default DefaultTimeout
	PullTimeout time.Duration // default DefaultPullTimeout
}

// API calls Google. Safe for concurrent use.
type API struct {
	hc *http.Client
	tr *http.Transport
	// tokenHC is what x/oauth2 is handed for the token endpoint: the same
	// transport, behind tokenTransport, and no redirects either.
	tokenHC *http.Client
	bases   map[string]string // host -> scheme://host; only testhook changes it
	now     func() time.Time
	opts    Options
}

// New makes an API with its own transport.
func New(opts Options) *API {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	if opts.PullTimeout <= 0 {
		opts.PullTimeout = DefaultPullTimeout
	}
	tr := &http.Transport{
		Proxy:               nil, // never from the environment (C10)
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		IdleConnTimeout:     90 * time.Second,
		MaxIdleConnsPerHost: 4,
	}
	noRedirect := func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse // a 3xx is an answer we don't accept, never followed
	}
	a := &API{
		tr:    tr,
		hc:    &http.Client{Transport: tr, CheckRedirect: noRedirect},
		bases: map[string]string{},
		now:   opts.Now,
		opts:  opts,
	}
	a.tokenHC = &http.Client{Transport: tokenTransport{a}, CheckRedirect: noRedirect}
	for _, h := range apiHosts {
		a.bases[h] = "https://" + h
	}
	for _, h := range photoHosts {
		a.bases[h] = "https://" + h
	}
	return a
}

func init() {
	testhook.WithBase = func(api any, base string) {
		a := api.(*API)
		for h := range a.bases {
			a.bases[h] = base + "/" + h
		}
	}
	testhook.WithTransport = func(api any, wrap func(http.RoundTripper) http.RoundTripper) {
		a := api.(*API)
		a.hc.Transport = wrap(a.hc.Transport)
	}
}

// CloseIdle drops pooled connections (after a wake: they died in suspend).
func (a *API) CloseIdle() { a.tr.CloseIdleConnections() }

// Now is the API's clock.
func (a *API) Now() time.Time { return a.now() }

// request is one call.
type request struct {
	op      Op
	host    string
	method  string
	path    string     // starts with /; built only from validated parts
	query   url.Values // nil: none
	bearer  string     // "": no Authorization
	json    []byte     // a JSON body
	timeout time.Duration
	max     int    // the answer's cap; 0: MaxBody
	accept  string // "": application/json
	okBody  bool   // read only a 2xx answer's body; another's status is all there is
}

// call runs r and returns a 2xx answer's body. A context that ended is
// returned as its own error; everything else as an *Error.
func (a *API) call(ctx context.Context, r request) ([]byte, error) {
	status, _, b, err := a.do(ctx, r)
	if err != nil {
		return nil, err
	}
	if status < 200 || status > 299 {
		return nil, fail(r.op, classify(status, b, false))
	}
	return b, nil
}

// do runs r and returns the answer's status, header and body, whatever
// the status (with r.okBody, a non-2xx answer's body is nil, never read).
// A context that ended is returned as its own error; no answer, or a body
// read over r's cap, as an *Error.
func (a *API) do(ctx context.Context, r request) (int, http.Header, []byte, error) {
	base, ok := a.bases[r.host]
	if !ok {
		panic("google: host " + r.host + " isn't one pneu calls")
	}
	max := r.max
	if max <= 0 {
		max = MaxBody
	}
	accept := r.accept
	if accept == "" {
		accept = "application/json"
	}
	if r.timeout <= 0 {
		r.timeout = a.opts.Timeout
	}
	cctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	u := base + r.path
	if r.query != nil {
		u += "?" + r.query.Encode()
	}
	var body io.Reader
	ctype := ""
	if r.json != nil {
		body, ctype = bytes.NewReader(r.json), "application/json"
	}
	req, err := http.NewRequestWithContext(cctx, r.method, u, body)
	if err != nil {
		return 0, nil, nil, fail(r.op, CodeUnknown)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if r.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+r.bearer)
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "pneu")
	resp, err := a.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, nil, ctx.Err()
		}
		return 0, nil, nil, fail(r.op, CodeNetwork)
	}
	defer resp.Body.Close()
	if r.okBody && (resp.StatusCode < 200 || resp.StatusCode > 299) {
		return resp.StatusCode, resp.Header, nil, nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, int64(max)+1))
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, nil, ctx.Err()
		}
		return 0, nil, nil, fail(r.op, CodeNetwork)
	}
	if len(b) > max {
		return 0, nil, nil, fail(r.op, CodeUnknown)
	}
	return resp.StatusCode, resp.Header, b, nil
}

// errShape marks an answer pneu wouldn't accept; callers turn it into
// fail(op, CodeUnknown).
var errShape = errors.New("google: answer out of shape")
