package google

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/jmckible/pneu/internal/jsonopt"
)

// Credentials are the push project's own OAuth client (D1), from the
// client JSON `pneu push init` copied in. Never lieer's.
type Credentials struct {
	ID     string
	Secret string
}

func (c Credentials) String() string   { return "google.Credentials{" + c.ID + "}" }
func (c Credentials) GoString() string { return c.String() }

// Kind is which token a consent or refresh is for: push's two (D2), or an
// account's contacts grant (docs/contacts.md C1).
type Kind int

const (
	// Owner: the push project's owner. Pub/Sub, and its identity from the
	// ID token's sub.
	Owner Kind = iota + 1
	// Mailbox: one pushed account's mailbox. Gmail metadata only.
	Mailbox
	// Contacts: one account's contacts, read-only, and its identity from
	// the ID token: at consent the expected address, verified; after, the
	// sub stored then.
	Contacts
)

func (k Kind) String() string {
	switch k {
	case Owner:
		return "owner"
	case Mailbox:
		return "mailbox"
	case Contacts:
		return "contacts"
	}
	return "unknown"
}

// The scopes each kind asks for.
const (
	ScopeOpenID   = "openid"
	ScopeEmail    = "email"
	ScopePubSub   = "https://www.googleapis.com/auth/pubsub"
	ScopeMetadata = "https://www.googleapis.com/auth/gmail.metadata"
	// ScopeContacts and ScopeOtherContacts read the People lists:
	// connections, and the other contacts Google makes from interactions.
	ScopeContacts      = "https://www.googleapis.com/auth/contacts.readonly"
	ScopeOtherContacts = "https://www.googleapis.com/auth/contacts.other.readonly"
	// scopeUserinfoEmail is how a token answer names the email scope.
	scopeUserinfoEmail = "https://www.googleapis.com/auth/userinfo.email"
)

// Scopes is what a consent for kind asks for.
func (k Kind) Scopes() []string {
	switch k {
	case Owner:
		return []string{ScopeOpenID, ScopeEmail, ScopePubSub}
	case Mailbox:
		return []string{ScopeMetadata}
	case Contacts:
		return []string{ScopeOpenID, ScopeEmail, ScopeContacts, ScopeOtherContacts}
	}
	return nil
}

// granted is the set a token answer for kind must carry, exactly. Google
// answers the "email" scope by its long name; both spellings are the same
// scope, so they're folded together before comparing.
func (k Kind) granted() []string {
	s := slices.Clone(k.Scopes())
	for i, v := range s {
		if v == ScopeEmail {
			s[i] = scopeUserinfoEmail
		}
	}
	slices.Sort(s)
	return s
}

// Redirect is where Google sends the consent's answer: lieer's fixed
// port, which pneu binds the same way (D3).
const Redirect = "http://localhost:8080/"

// Consent is one consent session: the state, PKCE verifier and nonce it
// was opened with, its client and redirect. It's what the callback is
// checked against and what the code is exchanged with; nothing else
// holds them.
type Consent struct {
	creds    Credentials
	kind     Kind
	hint     string
	state    string
	verifier string
	nonce    string // owner and contacts
}

func (c Consent) String() string   { return "google.Consent{" + c.kind.String() + "}" }
func (c Consent) GoString() string { return c.String() }

// NewConsent opens a consent for kind with creds. loginHint is the address
// expected ("" for none); it preselects the account on Google's screen.
// A contacts consent needs one: its exchange holds the ID token's email
// to it.
func NewConsent(creds Credentials, kind Kind, loginHint string) (*Consent, error) {
	switch {
	case !ValidClientID(creds.ID) || !ValidSecret(creds.Secret):
		return nil, errors.New("google: bad client credentials")
	case !kind.valid():
		return nil, errors.New("google: bad consent kind")
	case loginHint != "" && !ValidAddress(loginHint):
		return nil, errors.New("google: bad login hint")
	case kind == Contacts && loginHint == "":
		return nil, errors.New("google: a contacts consent needs the account's address")
	}
	c := &Consent{creds: creds, kind: kind, hint: loginHint, state: random(16), verifier: oauth2.GenerateVerifier()}
	if kind.identified() {
		c.nonce = random(16)
	}
	return c, nil
}

func (k Kind) valid() bool { return k == Owner || k == Mailbox || k == Contacts }

// identified: kind's grant carries an identity, from an ID token.
func (k Kind) identified() bool { return k == Owner || k == Contacts }

// random is n bytes from crypto/rand, base64url without padding.
func random(n int) string {
	b := make([]byte, n)
	rand.Read(b) // never fails (crypto/rand)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Kind is the consent's kind.
func (c *Consent) Kind() Kind { return c.kind }

// State is the value the callback must echo (for the client relay's own
// check; the server's is Callback).
func (c *Consent) State() string { return c.state }

// URL is the consent screen to open (D3). It always passes
// gmi.ValidConsentURL.
func (c *Consent) URL() string {
	opts := []oauth2.AuthCodeOption{
		oauth2.AccessTypeOffline,
		oauth2.ApprovalForce,
		oauth2.SetAuthURLParam("include_granted_scopes", "false"),
		oauth2.S256ChallengeOption(c.verifier),
	}
	if c.nonce != "" {
		opts = append(opts, oauth2.SetAuthURLParam("nonce", c.nonce))
	}
	if c.hint != "" {
		opts = append(opts, oauth2.SetAuthURLParam("login_hint", c.hint))
	}
	return config(c.creds, c.kind, "").AuthCodeURL(c.state, opts...)
}

// config is the x/oauth2 client for creds and kind. tokenURL is the
// API's token endpoint ("" for building a consent URL, which never
// reaches it). The secret goes in the form, as Google wants it; leaving
// AuthStyle to x/oauth2 would first send it in a header and retry.
func config(creds Credentials, kind Kind, tokenURL string) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     creds.ID,
		ClientSecret: creds.Secret,
		Endpoint:     oauth2.Endpoint{AuthURL: AuthURL, TokenURL: tokenURL, AuthStyle: oauth2.AuthStyleInParams},
		RedirectURL:  Redirect,
		Scopes:       kind.Scopes(),
	}
}

// Callback errors.
var (
	// ErrState: the callback isn't this consent's (its state differs).
	ErrState = errors.New("google: the callback isn't this consent's")
	// ErrDenied: Google answered with an error (the user declined, or the
	// client or an admin refused); its words are never read.
	ErrDenied = errors.New("google: consent was not granted")
	// ErrCallback: the callback carries no usable code.
	ErrCallback = errors.New("google: the callback carries no usable code")
)

// MaxCode bounds an authorization code.
const MaxCode = 512

// Callback checks a callback query (remote.ParseCallback's output, or the
// listener's own parse) against this consent: its state in constant time,
// then error (ErrDenied) or code. The scope it carries is never read.
func (c *Consent) Callback(q url.Values) (code string, err error) {
	st := q["state"]
	if len(st) != 1 || subtle.ConstantTimeCompare([]byte(st[0]), []byte(c.state)) != 1 {
		return "", ErrState
	}
	if _, ok := q["error"]; ok {
		return "", ErrDenied
	}
	codes := q["code"]
	if len(codes) != 1 || !printable(codes[0], MaxCode) {
		return "", ErrCallback
	}
	return codes[0], nil
}

// Identity is who an ID token names. For the owner, sub is the identity
// pinned at init (K6) and email is for showing; for a contacts grant, sub
// is what its refreshes are held to and email was the expected address.
type Identity struct {
	Sub   string
	Email string
}

// Token is one token answer, held to D2's rules.
type Token struct {
	Access  string
	Expiry  time.Time // by the API's clock: now + expires_in
	Refresh string    // an exchange's; "" from a refresh
	// Identity is the owner's or the contacts grant's, from an exchange's
	// ID token (or a refresh's, when Google sends one); nil for a mailbox.
	Identity *Identity
}

func (t Token) String() string   { return "google.Token{…}" }
func (t Token) GoString() string { return t.String() }

// MaxExpiresIn bounds a token's expires_in (D2: in (0, 24h]).
const MaxExpiresIn = 24 * 60 * 60

// Exchange trades a callback's code for tokens, with this consent's
// verifier and redirect. The answer must carry exactly the consent's
// scopes, a Bearer token_type, expires_in in (0, 24h], a refresh token,
// and for the owner and contacts an ID token whose iss, aud, exp and
// nonce check out. A contacts ID token must also name the consent's
// address, verified, or the exchange fails with CodeIdentity.
func (a *API) Exchange(ctx context.Context, c *Consent, code string) (Token, error) {
	if !printable(code, MaxCode) {
		return Token{}, fail(OpExchange, CodeUnknown)
	}
	cctx, cancel := a.tokenContext(ctx)
	defer cancel()
	tk, err := config(c.creds, c.kind, a.tokenURL()).Exchange(cctx, code, oauth2.VerifierOption(c.verifier))
	if err != nil {
		return Token{}, tokenFail(ctx, OpExchange, err)
	}
	return a.token(OpExchange, tk, c.creds, c.kind, c.nonce, "", c.hint)
}

// Refresh trades a stored refresh token for a fresh access token. The
// answer is held to the same rules as an exchange's (K7), except that it
// carries no refresh token to keep: Google doesn't rotate them, and one it
// sends anyway is dropped. For the owner, an ID token Google includes must
// name sub, the identity pinned at init; for contacts, the sub stored at
// its consent, or the refresh fails with CodeIdentity (as does an empty
// id_token). Its iss, aud and exp are checked as at consent; its email
// isn't, and Identity.Email is set only when it's a verified address. An
// answer with no id_token is accepted for both: Google needn't send one.
func (a *API) Refresh(ctx context.Context, creds Credentials, kind Kind, refresh, sub string) (Token, error) {
	if !ValidRefresh(refresh) || !kind.valid() || (kind.identified() && !ValidSub(sub)) {
		return Token{}, fail(OpRefresh, CodeUnknown)
	}
	cctx, cancel := a.tokenContext(ctx)
	defer cancel()
	tk, err := config(creds, kind, a.tokenURL()).TokenSource(cctx, &oauth2.Token{RefreshToken: refresh}).Token()
	if err != nil {
		return Token{}, tokenFail(ctx, OpRefresh, err)
	}
	t, err := a.token(OpRefresh, tk, creds, kind, "", sub, "")
	t.Refresh = ""
	return t, err
}

// tokenURL is the token endpoint, on the base the test hook may move.
func (a *API) tokenURL() string { return a.bases[TokenHost] + "/token" }

// tokenContext bounds one token call by the per-call timeout and hands
// x/oauth2 the API's token client, so it never reaches for
// http.DefaultClient.
func (a *API) tokenContext(ctx context.Context) (context.Context, context.CancelFunc) {
	cctx, cancel := context.WithTimeout(ctx, a.opts.Timeout)
	return context.WithValue(cctx, oauth2.HTTPClient, a.tokenHC), cancel
}

// tokenFail maps an x/oauth2 failure to an *Error, never wrapping it: a
// RetrieveError prints Google's error, description and body. The answer
// is read only by classify, against fixed strings. ctx is the caller's:
// its end comes back as its own error, as from call.
func tokenFail(ctx context.Context, op Op, err error) error {
	var re *oauth2.RetrieveError
	var ue *url.Error
	switch {
	case errors.As(err, &re):
		if re.Response == nil {
			return fail(op, CodeUnknown)
		}
		return fail(op, classify(re.Response.StatusCode, re.Body, true))
	case errors.Is(err, errShape):
		return fail(op, CodeUnknown) // tokenTransport refused the answer
	case errors.As(err, &ue):
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fail(op, CodeNetwork)
	}
	return fail(op, CodeUnknown) // x/oauth2 couldn't read the answer, or it had no access_token
}

// tokenTransport is the token client's transport: x/oauth2's requests go
// out only to the token endpoint, through the API's own transport, and
// it reads each answer here, capped at MaxBody like every other. x/oauth2
// reads up to 1 MiB, matches keys without regard to case, keeps a
// repeated key's last value, and reads a text/plain or form-typed answer
// as a form, so a 2xx answer never reaches it as Google sent it: it's
// read here by exact key and type (each key once, no null, nothing after;
// readTokenAnswer), and x/oauth2 gets a JSON object rebuilt from only the
// fields pneu reads. A failure's answer passes through as it came, for
// classify alone.
type tokenTransport struct{ a *API }

func (t tokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close() // a RoundTripper closes the body, even on error
	}
	if req.Method != http.MethodPost || req.URL.String() != t.a.tokenURL() {
		return nil, errShape
	}
	r := req.Clone(req.Context())
	r.Header.Set("Accept", "application/json")
	r.Header.Set("User-Agent", "pneu")
	resp, err := t.a.tr.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	resp.Body.Close()
	switch {
	case err != nil:
		return nil, err
	case len(b) > MaxBody:
		return nil, errShape
	}
	if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
		fields, err := readTokenAnswer(b)
		if err != nil {
			return nil, errShape
		}
		if b, err = json.Marshal(fields, json.Deterministic(true)); err != nil {
			return nil, errShape
		}
		resp.Header = http.Header{"Content-Type": {"application/json"}}
	}
	resp.Body = io.NopCloser(bytes.NewReader(b))
	resp.ContentLength = int64(len(b))
	return resp, nil
}

// readTokenAnswer reads a token endpoint's 2xx answer into the fields
// pneu reads, by their exact names, each a string within its bound or
// expires_in a plain integer, never null. A field is in the map only
// when the answer has it; anything else Google sends
// (refresh_token_expires_in, whatever it adds) is dropped.
func readTokenAnswer(b []byte) (map[string]any, error) {
	var w struct {
		Access  *string `json:"access_token"`
		Refresh *string `json:"refresh_token"`
		Scope   *string `json:"scope"`
		Type    *string `json:"token_type"`
		ID      *string `json:"id_token"`
		Expires *uint64 `json:"expires_in"`
		// An error key, whatever its value, makes the answer a failure
		// whatever its status: rebuilt without it, it would pass.
		Error jsontext.Value `json:"error"`
	}
	if err := json.Unmarshal(b, &w, jsonopt.NoNull); err != nil {
		return nil, err
	}
	if w.Error != nil {
		return nil, errShape
	}
	fields := map[string]any{}
	for _, f := range []struct {
		key string
		v   *string
		max int
	}{
		{"access_token", w.Access, MaxAccess}, {"refresh_token", w.Refresh, MaxRefresh},
		{"scope", w.Scope, 2048}, {"token_type", w.Type, 32}, {"id_token", w.ID, 16 << 10},
	} {
		if f.v == nil {
			continue
		}
		if len(*f.v) > f.max {
			return nil, errShape
		}
		fields[f.key] = *f.v
	}
	if w.Expires != nil {
		if *w.Expires > 1<<32 {
			return nil, errShape
		}
		fields["expires_in"] = *w.Expires
	}
	return fields, nil
}

// token holds a token answer x/oauth2 read to D2's rules. nonce is the
// consent's (an exchange's ID token must carry it); sub is the pinned
// identity (a refresh's ID token must name it); email is the address a
// contacts exchange's ID token must name. x/oauth2 computes an expiry by
// the system clock and takes expires_in as a string too; the expiry here
// is the API's clock plus expires_in as the JSON number it must be.
func (a *API) token(op Op, tk *oauth2.Token, creds Credentials, kind Kind, nonce, sub, email string) (Token, error) {
	scope, scopeOK := extraString(tk, "scope", 2048)
	idToken, idOK := extraString(tk, "id_token", 16<<10)
	_, hasIDToken := tk.Extra("id_token").(string)
	if !scopeOK || !idOK {
		return Token{}, fail(op, CodeUnknown)
	}
	if !sameScopes(scope, kind) {
		return Token{}, fail(op, CodeScope)
	}
	expiresIn, _ := tk.Extra("expires_in").(float64)
	switch {
	case len(tk.TokenType) > 32 || !strings.EqualFold(tk.TokenType, "Bearer"),
		expiresIn <= 0 || expiresIn > MaxExpiresIn || expiresIn != math.Trunc(expiresIn),
		!printable(tk.AccessToken, MaxAccess),
		len(tk.RefreshToken) > MaxRefresh,
		op == OpExchange && !ValidRefresh(tk.RefreshToken):
		return Token{}, fail(op, CodeUnknown)
	}
	now := a.now()
	t := Token{Access: tk.AccessToken, Refresh: tk.RefreshToken, Expiry: now.Add(time.Duration(expiresIn) * time.Second)}
	if kind.identified() {
		switch {
		case op == OpExchange && idToken == "":
			return Token{}, fail(op, CodeUnknown)
		case hasIDToken && idToken == "" && kind == Contacts:
			return Token{}, fail(op, CodeIdentity) // there, and naming no one
		case hasIDToken && idToken == "":
			return Token{}, fail(op, CodeUnknown)
		case idToken != "":
			id, err := checkIDToken(idToken, creds.ID, nonce, sub, now)
			switch {
			case kind == Contacts && (errors.Is(err, errIDSub) || errors.Is(err, errIDEmail)):
				return Token{}, fail(op, CodeIdentity)
			case err != nil:
				return Token{}, fail(op, CodeUnknown)
			case kind == Contacts && op == OpExchange && !SameAddress(id.Email, email):
				return Token{}, fail(op, CodeIdentity)
			}
			t.Identity = &id
		}
	}
	return t, nil
}

// extraString is a token answer's field key: "" when absent, and not ok
// when it's there but not a string of at most max bytes.
func extraString(tk *oauth2.Token, key string, max int) (string, bool) {
	switch v := tk.Extra(key).(type) {
	case nil:
		return "", true
	case string:
		return v, len(v) <= max
	}
	return "", false
}

// The ID-token failures a contacts grant reports as CodeIdentity: the
// token is Google's, but not the account expected.
var (
	errIDSub   = errors.New("sub isn't the pinned one")
	errIDEmail = errors.New("email isn't a verified address")
)

// sameScopes reports whether a token answer's space-separated scope is
// exactly kind's set: every one there, nothing else, none twice.
func sameScopes(scope string, kind Kind) bool {
	got := strings.Fields(scope)
	for i, s := range got {
		if s == ScopeEmail {
			got[i] = scopeUserinfoEmail
		}
	}
	slices.Sort(got)
	return slices.Equal(got, kind.granted())
}

// checkIDToken reads the owner's identity from an ID token received
// directly from the token endpoint over TLS. Its signature isn't checked:
// OpenID Connect Core 3.1.3.7 lets a client skip it for a token it got
// straight from the token endpoint over TLS, as here, since TLS already
// authenticates the issuer. The claims are: iss Google's, aud exactly our
// client (azp too, if present), exp in the future, and then for an
// exchange the consent's nonce, a valid sub and a verified email; for a
// refresh, the pinned sub (errIDSub when it's missing or another), with
// no email needed: one that isn't a verified address is left out.
func checkIDToken(raw, clientID, nonce, sub string, now time.Time) (Identity, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return Identity{}, errShape
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return Identity{}, errShape
	}
	var c struct {
		Iss      string         `json:"iss"`
		Azp      string         `json:"azp"`
		Aud      jsontext.Value `json:"aud"`
		Sub      string         `json:"sub"`
		Email    string         `json:"email"`
		Verified jsontext.Value `json:"email_verified"`
		Nonce    string         `json:"nonce"`
		Exp      *uint64        `json:"exp"`
	}
	err = json.Unmarshal(payload, &c, jsonopt.NoNull)
	if err != nil || len(c.Iss) > 64 || len(c.Azp) > 256 || len(c.Sub) > 255 || len(c.Email) > 254 ||
		len(c.Nonce) > 256 || (c.Exp != nil && *c.Exp > 1<<40) {
		return Identity{}, errShape
	}
	aud, err := readAud(c.Aud)
	if err != nil {
		return Identity{}, errShape
	}
	verified, err := readVerified(c.Verified)
	if err != nil {
		return Identity{}, errShape
	}
	iss, azp, gotNonce := c.Iss, c.Azp, c.Nonce
	id := Identity{Sub: c.Sub, Email: c.Email}
	hasExp := c.Exp != nil
	var exp uint64
	if hasExp {
		exp = *c.Exp
	}
	switch {
	case iss != "https://accounts.google.com" && iss != "accounts.google.com":
		return Identity{}, errors.New("iss")
	case len(aud) != 1 || aud[0] != clientID:
		return Identity{}, errors.New("aud")
	case azp != "" && azp != clientID:
		return Identity{}, errors.New("azp")
	case !hasExp || int64(exp) <= now.Unix():
		return Identity{}, errors.New("exp")
	case nonce != "" && subtle.ConstantTimeCompare([]byte(gotNonce), []byte(nonce)) != 1:
		return Identity{}, errors.New("nonce")
	case nonce == "" && sub == "":
		return Identity{}, errors.New("nothing to bind the token to")
	case sub != "" && id.Sub != sub:
		return Identity{}, errIDSub
	case !ValidSub(id.Sub):
		return Identity{}, errors.New("sub")
	case !ValidAddress(id.Email) || !verified:
		if nonce == "" {
			id.Email = "" // a refresh: the sub decides, and the email is only shown
			return id, nil
		}
		return Identity{}, errIDEmail
	}
	return id, nil
}

// readAud reads aud: a string, or an array of strings (OIDC allows both).
func readAud(raw jsontext.Value) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	var one string
	if json.Unmarshal(raw, &one, jsonopt.NoNull) == nil {
		return []string{one}, nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many, jsonopt.NoNull); err != nil || len(many) > 8 {
		return nil, errShape
	}
	return many, nil
}

// readVerified reads email_verified: a boolean, or Google's older "true".
func readVerified(raw jsontext.Value) (bool, error) {
	var v bool
	var s string
	switch {
	case raw == nil:
		return false, nil
	case json.Unmarshal(raw, &v, jsonopt.NoNull) == nil:
		return v, nil
	case json.Unmarshal(raw, &s, jsonopt.NoNull) == nil:
		return s == "true", nil
	}
	return false, errShape
}
