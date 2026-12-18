package client

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/web"
)

// C9: contacts health is a string from the closed enum but off (absent
// is off); anything else, of any type, drops it and nothing more.
func TestCleanContacts(t *testing.T) {
	for _, c := range []struct{ raw, want string }{
		{`"starting"`, "starting"}, {`"ok"`, "ok"}, {`"consent"`, "consent"}, {`"identity"`, "identity"},
		{`"api-disabled"`, "api-disabled"}, {`"too-many"`, "too-many"}, {`"full"`, "full"}, {`"failing"`, "failing"},

		{``, ""}, {`null`, ""}, {`"off"`, ""}, {`""`, ""}, {`"OK"`, ""}, {`"ok "`, ""},
		{`"syncing"`, ""}, {`"<script>alert(1)</script>"`, ""}, {`"Google says: no"`, ""},
		{`7`, ""}, {`true`, ""}, {`["ok"]`, ""}, {`{"state":"ok"}`, ""}, {`"ok`, ""},
	} {
		if got := cleanContacts(json.RawMessage(c.raw)); got != c.want {
			t.Errorf("%s: got %q, want %q", c.raw, got, c.want)
		}
	}
}

// Over the wire: hello's accounts, `account` and `status` carry a valid
// contacts health on; an unknown one, a string or an object, drops that
// field alone, and every other field of the account, the event and
// status.json still go through.
func TestContactsOverTheWire(t *testing.T) {
	// Every other field set, none to its zero value.
	acctRest := `"name":"personal","state":"pulling","pulled":true,"failures":2,"error":"gmi exited 1","authing":true,` +
		`"progress":{"phase":"content","done":3,"total":9,"listed":9,"percent":33,"frontier":"2026-09-01T00:00:00Z"},` +
		`"lastSync":"2026-09-30T10:00:00Z","queued":true,"running":true,` +
		`"push":{"state":"failing","reason":"network","lastDelivery":"2026-10-03T11:58:00Z"},"pollEvery":30,"attention":{"mode":"rules"}`
	acct := func(contacts string) string { return `{` + acctRest + `,"contacts":` + contacts + `}` }
	statRest := `"name":"personal","unread":%d,"pulled":true,"lastSync":"2026-09-30T10:00:00Z","failures":2,"error":"gmi exited 1",` +
		`"state":"pulling","progress":{"phase":"content","done":3,"total":9,"listed":9,"percent":33,"frontier":"2026-09-01T00:00:00Z"},` +
		`"push":{"state":"failing","reason":"network","lastDelivery":"2026-10-03T11:58:00Z"}`
	stat := func(unread int, contacts string) string {
		return `[{` + fmt.Sprintf(statRest, unread) + `,"contacts":` + contacts + `}]`
	}
	// What the client must pass on, but contacts: the upstream's own.
	var wantAcct web.AccountView
	if err := json.Unmarshal([]byte(acct(`"ok"`)), &wantAcct); err != nil {
		t.Fatal(err)
	}
	wantAcct.Contacts = ""
	wantStat := func(unread int) web.StatusAccount {
		var w []web.StatusAccount
		if err := json.Unmarshal([]byte(stat(unread, `"ok"`)), &w); err != nil {
			t.Fatal(err)
		}
		w[0].Contacts = ""
		return w[0]
	}
	same := func(what string, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			g, _ := json.Marshal(got)
			w, _ := json.Marshal(want)
			t.Errorf("%s lost a field:\n got %s\nwant %s", what, g, w)
		}
	}

	hello := block("hello", `{"epoch":"abcd","gen":3,"accounts":[`+acct(`"consent"`)+`],"status":`+
		`{"version":1,"updated":"x","running":true,"unread":1,"senders":[],"accounts":`+stat(1, `"full"`)+`}}`)
	release := make(chan struct{})
	r, _, _ := scriptRig(t, newScript(release,
		hello,
		sleep(1500*time.Millisecond), // hello's status written before the next
		block("account", acct(`"<b>Google's words</b>"`)),
		block("account", acct(`{"state":"ok"}`)),
		block("account", acct(`"api-disabled"`)),
		statusBlock(2, `[]`, stat(2, `{"state":"ok"}`)),
		sleep(1500*time.Millisecond),
		statusBlock(3, `[]`, stat(3, `"sync-me"`)),
		sleep(1500*time.Millisecond),
		statusBlock(4, `[]`, stat(4, `"too-many"`)),
	))
	p := r.page()
	close(release)
	a := p.handshaken().Accounts[0]
	if a.Contacts != "consent" {
		t.Fatalf("hello's account: %+v", a)
	}
	a.Contacts = ""
	same("hello's account", a, wantAcct)
	doc := waitV2(t, r.status, "hello's status", func(d StatusV2) bool { return d.Unread == 1 })
	if doc.Accounts[0].Contacts != "full" {
		t.Fatalf("status.json from hello: %+v", doc.Accounts[0])
	}
	doc.Accounts[0].Contacts = ""
	same("status.json from hello", doc.Accounts[0], wantStat(1))

	for i, want := range []string{"", "", "api-disabled"} {
		ev := p.until("account", ownLinkUp)
		var av web.AccountView
		if err := json.Unmarshal(ev.data, &av); err != nil || av.Name != "personal" {
			t.Fatalf("account %d dropped or mangled: %s", i, ev.data)
		}
		s := string(ev.data)
		if strings.Contains(s, "Google") || strings.Contains(s, "<") || strings.Contains(s, `{"state":"ok"}`) {
			t.Errorf("account %d passed upstream text: %s", i, s)
		}
		if av.Contacts != want || want == "" && strings.Contains(s, `"contacts"`) {
			t.Errorf("account %d: %s", i, s)
		}
		av.Contacts = ""
		same(fmt.Sprintf("account %d", i), av, wantAcct)
	}
	for _, unread := range []int{2, 3} {
		waitV2(t, r.status, fmt.Sprintf("status %d", unread), func(d StatusV2) bool { return d.Unread == unread })
		doc, raw := readV2(t, r.status)
		if doc.Accounts[0].Contacts != "" || raw["accounts"].([]any)[0].(map[string]any)["contacts"] != nil {
			t.Fatalf("status.json kept an unknown contacts health: %v", raw)
		}
		same(fmt.Sprintf("status %d", unread), doc.Accounts[0], wantStat(unread))
	}
	doc = waitV2(t, r.status, "the last status", func(d StatusV2) bool { return d.Unread == 4 })
	if doc.Accounts[0].Contacts != "too-many" {
		t.Fatalf("status.json dropped a valid contacts health: %+v", doc.Accounts[0])
	}
	doc.Accounts[0].Contacts = ""
	same("the last status", doc.Accounts[0], wantStat(4))
}
