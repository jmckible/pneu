package client

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jmckible/pneu/internal/web"
)

// Attention counts, field by field: exactly the four levels, each once, each
// a plain integer within bounds. Anything else drops the object.
func TestCleanCounts(t *testing.T) {
	for _, c := range []struct{ raw, want string }{
		{``, `null`},
		{`null`, `null`},
		{`{"now":1,"today":2,"later":3,"never":4}`, `{"now":1,"today":2,"later":3,"never":4}`},
		{`{"never":0,"later":0,"today":0,"now":0}`, `{"now":0,"today":0,"later":0,"never":0}`},
		{`{"now":1000000,"today":0,"later":0,"never":0}`, `{"now":1000000,"today":0,"later":0,"never":0}`},

		// Dropped.
		{`{"now":1000001,"today":0,"later":0,"never":0}`, `null`},
		{`{"now":99999999999999999999999,"today":0,"later":0,"never":0}`, `null`},
		{`{"now":-1,"today":0,"later":0,"never":0}`, `null`},
		{`{"now":1.5,"today":0,"later":0,"never":0}`, `null`},
		{`{"now":1e3,"today":0,"later":0,"never":0}`, `null`},
		{`{"now":01,"today":0,"later":0,"never":0}`, `null`},
		{`{"now":"1","today":0,"later":0,"never":0}`, `null`},
		{`{"now":null,"today":0,"later":0,"never":0}`, `null`},
		{`{"now":1,"today":0,"later":0}`, `null`},
		{`{"now":1,"today":0,"later":0,"never":0,"soon":1}`, `null`},
		{`{"now":1,"today":0,"later":0,"never":0,"__proto__":1}`, `null`},
		{`{"now":1,"now":2,"today":0,"later":0,"never":0}`, `null`},
		{`{"Now":1,"today":0,"later":0,"never":0}`, `null`},
		{`{"now":1,"today":0,"later":0,"never":0}x`, `null`},
		{`[1,2,3,4]`, `null`},
		{`7`, `null`},
		{`"now"`, `null`},
		{`{"now":1,"today":0,"later":0,"never":0`, `null`},
	} {
		got, _ := json.Marshal(cleanCounts(json.RawMessage(c.raw)))
		if string(got) != c.want {
			t.Errorf("%s: got %s, want %s", c.raw, got, c.want)
		}
	}
}

func TestCleanNames(t *testing.T) {
	long := strings.Repeat("é", 200)
	for _, c := range []struct{ raw, want string }{
		{``, `null`},
		{`null`, `null`},
		{`[]`, `null`},
		{"[\"Ann\",\"<b>Bo</b>\",\"Cy\\u0007\u202e\u2028\",\"\"]", `["Ann","<b>Bo</b>","Cy"]`},
		{`["` + long + `"]`, `["` + strings.Repeat("é", maxText) + `"]`},
		{`["a","b","c","d","e","f"]`, `null`},
		{`["a",1]`, `null`},
		{`["a",null]`, `["a"]`},
		{`{"0":"a"}`, `null`},
		{`"Ann"`, `null`},
	} {
		var b strings.Builder
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		enc.Encode(cleanNames(json.RawMessage(c.raw)))
		if got := strings.TrimSpace(b.String()); got != c.want {
			t.Errorf("%s: got %s, want %s", c.raw, got, c.want)
		}
	}
}

func TestCleanAttentionView(t *testing.T) {
	for _, c := range []struct{ raw, want string }{
		{``, `null`},
		{`null`, `null`},
		{`{"mode":"rules"}`, `{"mode":"rules"}`},
		{`{"mode":"claude"}`, `{"mode":"claude"}`},
		{`{"mode":"exec","health":"store-full"}`, `{"mode":"exec","health":"store-full"}`},
		{`{"health":"mail-unreadable","mode":"rules"}`, `{"mode":"rules","health":"mail-unreadable"}`},
		{`{"mode":"rules","health":"store-locked"}`, `{"mode":"rules","health":"store-locked"}`},
		{`{"mode":"claude","model":{"state":"waiting","reason":"timeout"}}`, `{"mode":"claude","model":{"state":"waiting","reason":"timeout"}}`},
		{`{"mode":"exec","model":{"state":"capped"}}`, `{"mode":"exec","model":{"state":"capped"}}`},
		{`{"mode":"exec","model":{"state":"waiting","reason":"mail"}}`, `{"mode":"exec","model":{"state":"waiting","reason":"mail"}}`},
		{`{"mode":"claude","model":{"state":"disabled","reason":"untrusted"}}`, `{"mode":"claude","model":{"state":"disabled","reason":"untrusted"}}`},
		{`{"model":{"reason":"tools","state":"disabled"},"mode":"claude","health":"store-full"}`, `{"mode":"claude","health":"store-full","model":{"state":"disabled","reason":"tools"}}`},
		{`{"mode":"claude","notes":{"used":true}}`, `{"mode":"claude","notes":{"used":true}}`},
		{`{"mode":"exec","notes":{"used":false}}`, `{"mode":"exec","notes":{"used":false}}`},
		{`{"notes":{"reason":"writable","used":false},"mode":"claude"}`, `{"mode":"claude","notes":{"used":false,"reason":"writable"}}`},

		// Dropped.
		{`{}`, `null`},
		{`{"health":"store-full"}`, `null`},
		{`{"mode":"codex"}`, `null`},
		{`{"mode":"Rules"}`, `null`},
		{`{"mode":"/usr/bin/evil"}`, `null`},
		{`{"mode":"rules","health":"ok"}`, `null`},
		{`{"mode":"rules","health":"off"}`, `null`},
		{`{"mode":"rules","health":"__proto__"}`, `null`},
		{`{"mode":"rules","health":"<b>x</b>"}`, `null`},
		{`{"mode":"rules","health":null}`, `null`},
		{`{"mode":"rules","model":{"state":"capped"}}`, `null`},
		{`{"mode":"claude","model":{"state":"ok"}}`, `null`},
		{`{"mode":"claude","model":{"state":"off"}}`, `null`},
		{`{"mode":"claude","model":{"state":"capped","reason":"timeout"}}`, `null`},
		{`{"mode":"claude","model":{"state":"waiting"}}`, `null`},
		{`{"mode":"claude","model":{"state":"disabled","reason":"/usr/bin/claude: ANTHROPIC_API_KEY"}}`, `null`},
		{`{"mode":"claude","model":{"state":"waiting","reason":"timeout","path":"/x"}}`, `null`},
		{`{"mode":"claude","model":{"state":"waiting","state":"capped","reason":"timeout"}}`, `null`},
		{`{"mode":"claude","model":null}`, `null`},
		{`{"mode":"claude","model":"waiting"}`, `null`},
		{`{"mode":"rules","exec":"/bin/sh"}`, `null`},
		{`{"mode":"rules","notes":{"used":true}}`, `null`},
		{`{"mode":"claude","notes":{"used":true,"reason":"writable"}}`, `null`},
		{`{"mode":"claude","notes":{"used":false,"reason":"Schools are today"}}`, `null`},
		{`{"mode":"claude","notes":{"reason":"writable"}}`, `null`},
		{`{"mode":"claude","notes":{}}`, `null`},
		{`{"mode":"claude","notes":{"used":"true"}}`, `null`},
		{`{"mode":"claude","notes":{"used":true,"used":false}}`, `null`},
		{`{"mode":"claude","notes":{"used":true,"text":"x"}}`, `null`},
		{`{"mode":"claude","notes":null}`, `null`},
		{`{"mode":"claude","notes":true}`, `null`},
		{`{"mode":"rules","mode":"claude"}`, `null`},
		{`{"mode":["rules"]}`, `null`},
		{`"rules"`, `null`},
	} {
		got, _ := json.Marshal(cleanAttentionView(json.RawMessage(c.raw)))
		if string(got) != c.want {
			t.Errorf("%s: got %s, want %s", c.raw, got, c.want)
		}
	}
	// In an account view: a bad attention drops it alone.
	var u upAccount
	if err := json.Unmarshal([]byte(`{"name":"personal","state":"ready","attention":{"mode":"soon"}}`), &u); err != nil {
		t.Fatal(err)
	}
	if v, ok := cleanAccount(u, map[string]bool{"personal": true}); !ok || v.Attention != nil {
		t.Errorf("%v %+v", ok, v)
	}
	if json.Unmarshal([]byte(`{"name":"personal","state":"ready","attention":{"mode":"claude","health":"store-unwritable"}}`), &u) != nil {
		t.Fatal("unmarshal")
	}
	if v, ok := cleanAccount(u, map[string]bool{"personal": true}); !ok || v.Attention == nil || v.Attention.Health != "store-unwritable" {
		t.Errorf("%v %+v", ok, v)
	}
}

// Over the wire: the counts and the names reach status.json held to shape;
// a hostile doc-level attention drops attention and nowSenders together,
// and the rest of the doc stands.
func TestStatusAttention(t *testing.T) {
	good := `{"version":1,"updated":"x","running":true,"unread":7,"senders":["Ann"],` +
		`"attention":{"now":2,"today":3,"later":1,"never":1},"nowSenders":["<i>Ann</i>","Bo\u202e"],` +
		`"accounts":[{"name":"personal","unread":7,"state":"ready","attention":{"now":2,"today":3,"later":1,"never":1}}]}`
	bad := `{"version":1,"updated":"x","running":true,"unread":9,"senders":["Ann"],` +
		`"attention":{"now":-2,"today":3,"later":1,"soon":1},"nowSenders":["Eve"],` +
		`"accounts":[{"name":"personal","unread":9,"state":"ready","attention":{"now":2,"today":3,"later":1,"never":1}}]}`
	r, _, _ := scriptRig(t, newScript(nil, helloBlock(good)))
	doc := waitV2(t, r.status, "the good status", func(d StatusV2) bool { return d.Unread == 7 })
	if doc.Attention == nil || doc.Attention.Now != 2 || len(doc.NowSenders) != 2 || doc.NowSenders[0] != "<i>Ann</i>" || doc.NowSenders[1] != "Bo" ||
		doc.Accounts[0].Attention == nil || doc.Accounts[0].Attention.Today != 3 {
		t.Fatalf("%+v", doc)
	}
	r, _, _ = scriptRig(t, newScript(nil, helloBlock(""), block("status", bad)))
	doc = waitV2(t, r.status, "the bad status", func(d StatusV2) bool { return d.Unread == 9 })
	_, raw := readV2(t, r.status)
	if doc.Attention != nil || doc.NowSenders != nil || doc.Accounts[0].Attention != nil {
		t.Fatalf("hostile attention kept: %+v", doc)
	}
	for _, k := range []string{"attention", "nowSenders"} {
		if _, ok := raw[k]; ok {
			t.Fatalf("status.json has %s", k)
		}
	}
}

// The doc's attention is kept only as the server's own arithmetic: each
// block adds up to the unread beside it, and the doc's are its accounts'.
func TestAttentionAdds(t *testing.T) {
	c := func(now, today, later, never int) *web.AttentionCounts {
		return &web.AttentionCounts{Now: now, Today: today, Later: later, Never: never}
	}
	acct := func(name string, unread int, a *web.AttentionCounts) web.StatusAccount {
		return web.StatusAccount{Name: name, Unread: unread, Attention: a}
	}
	for _, tc := range []struct {
		name string
		doc  web.StatusDoc
		ok   bool
	}{
		{"sorted and unsorted", web.StatusDoc{Unread: 9, Attention: c(2, 5, 1, 1), Accounts: []web.StatusAccount{acct("p", 6, c(2, 2, 1, 1)), acct("w", 3, nil)}}, true},
		{"nothing unread", web.StatusDoc{Unread: 0, Attention: c(0, 0, 0, 0), Accounts: []web.StatusAccount{acct("p", 0, c(0, 0, 0, 0))}}, true},
		{"zero unread, one now", web.StatusDoc{Unread: 0, Attention: c(1, 0, 0, 0), Accounts: []web.StatusAccount{acct("p", 0, c(1, 0, 0, 0))}}, false},
		{"doc over its unread", web.StatusDoc{Unread: 6, Attention: c(2, 3, 1, 1), Accounts: []web.StatusAccount{acct("p", 6, c(2, 2, 1, 1))}}, false},
		{"account over its unread", web.StatusDoc{Unread: 7, Attention: c(2, 3, 1, 1), Accounts: []web.StatusAccount{acct("p", 6, c(2, 3, 1, 1))}}, false},
		{"doc not its accounts", web.StatusDoc{Unread: 6, Attention: c(1, 3, 1, 1), Accounts: []web.StatusAccount{acct("p", 6, c(2, 2, 1, 1))}}, false},
		{"unsorted not today", web.StatusDoc{Unread: 9, Attention: c(5, 2, 1, 1), Accounts: []web.StatusAccount{acct("p", 6, c(2, 2, 1, 1)), acct("w", 3, nil)}}, false},
		{"no accounts", web.StatusDoc{Unread: 1, Attention: c(1, 0, 0, 0)}, false},
	} {
		if got := attentionAdds(tc.doc); got != tc.ok {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

// A status whose attention doesn't add up keeps everything but its
// attention and nowSenders; the server's stations reach the page's hello.
func TestStatusAttentionAddsUp(t *testing.T) {
	bad := `{"version":1,"updated":"x","running":true,"unread":0,"senders":[],` +
		`"attention":{"now":1,"today":0,"later":0,"never":0},"nowSenders":["Eve"],` +
		`"accounts":[{"name":"personal","unread":0,"state":"ready","attention":{"now":1,"today":0,"later":0,"never":0}}]}`
	hello := strings.Replace(helloBlock(bad), `"status":`, `"stations":true,"status":`, 1)
	r, _, _ := scriptRig(t, newScript(nil, hello))
	doc := waitV2(t, r.status, "the status", func(d StatusV2) bool { return len(d.Accounts) == 1 })
	if doc.Attention != nil || doc.NowSenders != nil || doc.Accounts[0].Attention != nil || doc.Accounts[0].Name != "personal" {
		t.Fatalf("contradictory attention kept: %+v", doc)
	}
	if h := r.page().handshaken(); h.Stations == nil || !*h.Stations {
		t.Errorf("page hello stations %v", h.Stations)
	}
}
