package client

import (
	"encoding/json"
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
// contacts health on; an unknown one drops that field alone, and the
// event and status.json still go through.
func TestContactsOverTheWire(t *testing.T) {
	acct := func(contacts string) string {
		return `{"name":"personal","state":"ready","pulled":true,"failures":0,"error":null,"authing":false,"progress":null,` +
			`"lastSync":"2026-09-30T10:00:00Z","queued":false,"running":false,"contacts":` + contacts + `}`
	}
	hello := block("hello", `{"epoch":"abcd","gen":3,"accounts":[`+acct(`"consent"`)+`],"status":`+
		`{"version":1,"updated":"x","running":true,"unread":1,"senders":[],"accounts":[{"name":"personal","unread":1,"state":"ready","contacts":"full"}]}}`)
	release := make(chan struct{})
	r, _, _ := scriptRig(t, newScript(release,
		hello,
		sleep(1500*time.Millisecond), // hello's status written before the next
		block("account", acct(`"<b>Google's words</b>"`)),
		block("account", acct(`"api-disabled"`)),
		statusBlock(2, `[]`, `[{"name":"personal","unread":2,"state":"ready","contacts":"sync-me"}]`),
	))
	p := r.page()
	close(release)
	if a := p.handshaken().Accounts[0]; a.Contacts != "consent" {
		t.Fatalf("hello's account: %+v", a)
	}
	doc := waitV2(t, r.status, "hello's status", func(d StatusV2) bool { return d.Unread == 1 })
	if doc.Accounts[0].Contacts != "full" {
		t.Fatalf("status.json from hello: %+v", doc.Accounts[0])
	}
	for i, want := range []string{"", `"contacts":"api-disabled"`} {
		ev := p.until("account", ownLinkUp)
		var av web.AccountView
		if err := json.Unmarshal(ev.data, &av); err != nil || av.Name != "personal" {
			t.Fatalf("account %d dropped or mangled: %s", i, ev.data)
		}
		s := string(ev.data)
		if strings.Contains(s, "Google") || strings.Contains(s, "<") {
			t.Errorf("account %d passed upstream text: %s", i, s)
		}
		if want == "" && strings.Contains(s, `"contacts"`) || want != "" && !strings.Contains(s, want) {
			t.Errorf("account %d: %s", i, s)
		}
	}
	waitV2(t, r.status, "the last status", func(d StatusV2) bool { return d.Unread == 2 })
	doc, raw := readV2(t, r.status)
	if doc.Accounts[0].Contacts != "" || raw["accounts"].([]any)[0].(map[string]any)["contacts"] != nil {
		t.Fatalf("status.json kept an unknown contacts health: %v", raw)
	}
}
