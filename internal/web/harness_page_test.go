package web

import (
	"bytes"
	"encoding/json"
	"flag"
	"html/template"
	"os"
	"regexp"
	"testing"

	"github.com/jmckible/pneu/internal/gmi"
)

var updateHarness = flag.Bool("update-harness", false, "rewrite testdata/hostile/app-thread.html, app-list.html and the phone's two")

// harnessPage is the thread page the hostile harness runs app.js on
// (testdata/hostile/app-thread.html): base.html and thread.html as the
// server renders them, for a two-message thread whose first message has a
// text body with a sign-in link and whose last has an HTML body, both in
// a sorted inbox. harnessList is the inbox it is in, beside it in the
// split (app-list.html). app-phone-thread.html and app-phone-list.html
// are the same two as the phone listener renders them (Page.Phone), the
// list's second row starred and its first unread, for the touch cases.
// They are checked in so the harness needs no server, with each static
// file's pinned query and each launch image's v taken out (unpinned);
// this test fails when the templates change until they are regenerated
// with
//
//	go test ./internal/web -run TestHarnessThreadPage -update-harness
const (
	harnessPage      = "../../testdata/hostile/app-thread.html"
	harnessList      = "../../testdata/hostile/app-list.html"
	harnessPhonePage = "../../testdata/hostile/app-phone-thread.html"
	harnessPhoneList = "../../testdata/hostile/app-phone-list.html"
)

// pinnedRE is a static file's pinned query, which the committed pages
// leave out: the corpus serves the plain paths, and an edit to a static
// file needn't regenerate them. launchRE is a launch image's v, left out
// for the same reason.
var (
	pinnedRE = regexp.MustCompile(`(/static/[^"?]+)\?v=[0-9a-f]+`)
	launchRE = regexp.MustCompile(`(/phone/launch\.png\?size=[0-9x]+&amp;scheme=[a-z]+)&amp;v=[0-9a-f]+`)
)

func unpinned(b []byte) []byte {
	return launchRE.ReplaceAll(pinnedRE.ReplaceAll(b, []byte("$1")), []byte("$1"))
}

func TestHarnessThreadPage(t *testing.T) {
	pages, err := parsePages()
	if err != nil {
		t.Fatal(err)
	}
	// The #accounts strip as accountsJSON writes it, one ready account.
	acct, err := json.Marshal([]AccountView{{Name: "personal", State: gmi.StateReady, Pulled: true}})
	if err != nil {
		t.Fatal(err)
	}
	data := threadPage{
		Page: Page{
			Origin:   "http://pneu.localhost:7317",
			Title:    "Your pull request was reviewed",
			Accounts: template.HTMLAttr(`data-accounts="` + template.HTMLEscapeString(string(acct)) + `"`),
			Label:    viewLabel{Epoch: "00000000000000e1", Gen: 1},
		},
		Account: "personal",
		Thread:  "00000000000000a1",
		Subject: "Your pull request was reviewed",
		Messages: []messageView{
			{
				ID: "h1@hostile.test", MsgID: "h1@hostile.test", Pos: 1, Class: "message collapsed",
				FromName: "Robin Hale", FromAddr: "robin@example.com", Monogram: "RH", To: "you@example.com",
				Date: "Mon, Sep 28, 9:12 AM", ISO: "2026-09-28T09:12:00Z", Kind: "text",
				Text: RenderText("An earlier message. Sign in with this link:\n\nhttps://login.example/m/1\n\n-- \nRobin https://robin.example", false, false),
			},
			{
				ID: "h2@hostile.test", MsgID: "h2@hostile.test", Pos: 2, Class: "message collapsed",
				FromName: "GitHub", FromAddr: "notifications@github.com", Monogram: "G", To: "you@example.com",
				Date: "Mon, Sep 28, 10:40 AM", ISO: "2026-09-28T10:40:00Z", Kind: "html",
				BodyURL: "/body/personal/h2@hostile.test",
			},
		},
		Total:   2,
		MsgIDs:  "h1%40hostile.test h2%40hostile.test",
		Attn:    "today",
		AttnBy:  byNone,
		AttnIDs: "h1%40hostile.test h2%40hostile.test",
	}
	var b bytes.Buffer
	if err := pages["thread"].ExecuteTemplate(&b, "base", data); err != nil {
		t.Fatal(err)
	}
	list := listPage{
		Page: Page{Origin: data.Origin, Title: "Inbox", View: "inbox", Accounts: data.Accounts, Label: data.Label},
		Rows: []row{
			{Account: "personal", Thread: "00000000000000a1", URL: "/t/personal/00000000000000a1", MsgIDs: data.MsgIDs, ThreadIDs: data.MsgIDs,
				Gmail: "/gmail/personal/00000000000000a1", Class: "row", Authors: "Robin, GitHub", AllAuthors: "Robin Hale, GitHub",
				Subject: data.Subject, Total: 2, Date: "Sep 28", ISO: "2026-09-28T10:40:00Z", Title: "Mon, Sep 28, 10:40 AM",
				Attn: "today", AttnBy: byNone, AttnMsg: "h2@hostile.test"},
			{Account: "personal", Thread: "00000000000000a2", URL: "/t/personal/00000000000000a2", MsgIDs: "h3%40hostile.test", ThreadIDs: "h3%40hostile.test",
				Gmail: "/gmail/personal/00000000000000a2", Class: "row", Authors: "Sam", AllAuthors: "Sam Ortega",
				Subject: "Another thread", Total: 1, Date: "Sep 27", ISO: "2026-09-27T10:40:00Z", Title: "Sun, Sep 27, 10:40 AM",
				Attn: "today", AttnBy: byNone, AttnMsg: "h3@hostile.test"},
		},
	}
	var lb bytes.Buffer
	if err := pages["list"].ExecuteTemplate(&lb, "base", list); err != nil {
		t.Fatal(err)
	}
	// The phone's page differs only in data-images, which the harness's
	// phone check puts in the same place (harness.html pagePhoneChecks).
	data.PartsOnly = true
	var pb bytes.Buffer
	if err := pages["thread"].ExecuteTemplate(&pb, "base", data); err != nil {
		t.Fatal(err)
	}
	if want := bytes.Replace(b.Bytes(), []byte(`<body data-origin=`), []byte(`<body data-images="parts" data-origin=`), 1); !bytes.Equal(pb.Bytes(), want) {
		t.Fatal("the phone's thread page differs from the desk's by more than data-images")
	}
	// The phone's: its listener's origin, parts only, and its page.
	data.Origin, data.Phone = "https://host.tailnet-example.ts.net:7321", true
	var tb bytes.Buffer
	if err := pages["thread"].ExecuteTemplate(&tb, "base", data); err != nil {
		t.Fatal(err)
	}
	list.Origin, list.PartsOnly, list.Phone = data.Origin, true, true
	list.Rows[0].Class, list.Rows[1].Class = "row unread", "row flagged"
	var plb bytes.Buffer
	if err := pages["list"].ExecuteTemplate(&plb, "base", list); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string][]byte{harnessPage: b.Bytes(), harnessList: lb.Bytes(), harnessPhonePage: tb.Bytes(), harnessPhoneList: plb.Bytes()} {
		want = unpinned(want)
		if *updateHarness {
			if err := os.WriteFile(path, want, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(unpinned(got), want) {
			t.Fatalf("%s is stale: the templates changed; rerun with -update-harness", path)
		}
	}
}
