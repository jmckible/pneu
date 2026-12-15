package control

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var hashPh = strings.Repeat("cd", 32)

func TestPhonesReload(t *testing.T) {
	var calls atomic.Int32
	var fail atomic.Bool
	_, path := startServer(t, Handler{PhonesReload: func(gen uint64, hash string) error {
		calls.Add(1)
		if gen != 4 || hash != hashPh {
			t.Errorf("handler got %d %s", gen, hash)
		}
		if fail.Load() {
			return errors.New("a connection still open")
		}
		return nil
	}})
	if err := ReloadPhones(path, 4, hashPh); err != nil {
		t.Fatal(err)
	}
	if got := raw(t, path, []byte("phones-reload 4 "+hashPh+"\n")); got != "ok 4 "+hashPh+"\n" {
		t.Fatalf("wire ack %q", got)
	}
	fail.Store(true)
	if err := ReloadPhones(path, 4, hashPh); err == nil || errors.Is(err, ErrPhonesOff) || errors.Is(err, ErrNotRunning) {
		t.Fatalf("failed reload: %v", err)
	}
	n := calls.Load()
	for _, line := range []string{"phones-reload 4", "phones-reload 04 " + hashPh, "phones-reload 0 " + hashPh, "phones-reload 4 " + hashPh[:63],
		"phones-reload 4 " + strings.ToUpper(hashPh), "phones-reload 4 " + hashPh + " x", "phones-reload  4 " + hashPh} {
		if got := raw(t, path, []byte(line+"\n")); got != "error bad phones-reload\n" {
			t.Errorf("%q: %q", line, got)
		}
	}
	if calls.Load() != n {
		t.Fatal("handler ran for a malformed line")
	}
	// No daemon: not running, never done.
	if err := ReloadPhones(path+"-gone", 4, hashPh); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("no daemon: %v", err)
	}
}

func TestPhoneConfirm(t *testing.T) {
	var last string
	_, path := startServer(t, Handler{PhoneConfirm: func(name, number string) (Confirmed, error) {
		last = name + " " + number
		switch number {
		case "123456":
			return Confirmed{Session: hashPh}, nil
		case "000000":
			return Confirmed{Left: 2}, ErrWrongNumber
		case "999999":
			return Confirmed{}, errors.New("no attempt: enter the code on the phone first")
		}
		return Confirmed{}, nil // no session: refused, never "ok"
	}})
	if got := raw(t, path, []byte("phone-confirm iphone 123456\n")); got != "ok "+hashPh+" "+Instance()+"\n" {
		t.Fatalf("the confirming instance rides with the session: %q", got)
	}
	if c, err := ConfirmPhone(path, "iphone", "123456"); err != nil || c.Session != hashPh || c.Instance != Instance() || last != "iphone 123456" {
		t.Fatalf("right number: %+v %v", c, err)
	}
	if c, err := ConfirmPhone(path, "iphone", "000000"); !errors.Is(err, ErrWrongNumber) || c.Left != 2 || c.Session != "" {
		t.Fatalf("wrong number: %+v %v", c, err)
	}
	if _, err := ConfirmPhone(path, "iphone", "999999"); err == nil || !strings.Contains(err.Error(), "no attempt") {
		t.Fatalf("no attempt: %v", err)
	}
	if _, err := ConfirmPhone(path, "iphone", "111111"); err == nil {
		t.Fatal("an answer without a session confirmed")
	}
	last = ""
	for _, line := range []string{"phone-confirm iphone", "phone-confirm iphone 12345", "phone-confirm iphone 1234567", "phone-confirm iphone 12345a",
		"phone-confirm iPhone 123456", "phone-confirm ../x 123456", "phone-confirm iphone 123456 x", "phone-confirm  iphone 123456",
		"phone-confirm iphone ١٢٣٤٥٦", "phone-confirm " + strings.Repeat("a", 33) + " 123456"} {
		if got := raw(t, path, []byte(line+"\n")); got != "error bad phone-confirm\n" {
			t.Errorf("%q: %q", line, got)
		}
	}
	if last != "" {
		t.Fatalf("handler ran for a malformed line: %q", last)
	}
	for _, bad := range [][2]string{{"Phone", "123456"}, {"iphone", "12 456"}} {
		if _, err := ConfirmPhone(path, bad[0], bad[1]); err == nil {
			t.Errorf("%q sent", bad)
		}
	}
}

func TestPhoneStateAndReset(t *testing.T) {
	var state atomic.Value
	state.Store(PhoneCertDenied)
	var reset string
	var domain atomic.Value
	domain.Store("")
	_, path := startServer(t, Handler{PhoneState: func() (string, string) { return state.Load().(string), domain.Load().(string) },
		PhoneReset: func(name string) error {
			if name == "ipod" {
				return fmt.Errorf("wrapped: %w", ErrOutcomeUnknown)
			}
			if name != "iphone" {
				return errors.New("no paired phone named " + name)
			}
			reset = name
			return nil
		}})
	if st, d, err := AskPhoneState(path); err != nil || st != PhoneCertDenied || d != "" {
		t.Fatalf("state %q %q %v", st, d, err)
	}
	state.Store("something else")
	if _, _, err := AskPhoneState(path); err == nil {
		t.Fatal("a state outside the set was answered")
	}
	// Listening names the name served, a ts.net one, and only then. The
	// server's replies on their own (review T8):
	state.Store(PhoneListening)
	if got := raw(t, path, []byte("phone-state\n")); got != "error phone-state: no name\n" {
		t.Fatalf("listening without a name: %q", got)
	}
	domain.Store("host.tailnet-example.ts.net")
	if got := raw(t, path, []byte("phone-state\n")); got != "ok listening host.tailnet-example.ts.net\n" {
		t.Fatalf("listening: %q", got)
	}
	if st, d, err := AskPhoneState(path); err != nil || st != PhoneListening || d != "host.tailnet-example.ts.net" {
		t.Fatalf("listening: %q %q %v", st, d, err)
	}
	domain.Store("evil.example.com")
	if got := raw(t, path, []byte("phone-state\n")); got != "error phone-state: no name\n" {
		t.Fatalf("a name that isn't ts.net: %q", got)
	}
	state.Store(PhoneCertDenied)
	if got := raw(t, path, []byte("phone-state\n")); got != "ok cert-denied\n" {
		t.Fatalf("a state with a name beside it: %q", got)
	}
	state.Store(PhoneBindFailed)
	domain.Store("")
	if st, _, err := AskPhoneState(path); err != nil || st != PhoneBindFailed {
		t.Fatalf("bind-failed: %q %v", st, err)
	}
	if err := ResetPhone(path, "iphone"); err != nil || reset != "iphone" {
		t.Fatalf("reset: %v", err)
	}
	if err := ResetPhone(path, "ipad"); err == nil || !strings.Contains(err.Error(), "no paired phone") {
		t.Fatalf("reset unknown: %v", err)
	}
	// The daemon stopping before it answered: the count may be written.
	if got := raw(t, path, []byte("phone-reset ipod\n")); got != "unknown\n" {
		t.Fatalf("an unknown outcome %q", got)
	}
	if err := ResetPhone(path, "ipod"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("an unknown outcome: %v", err)
	}
	if got := raw(t, path, []byte("phone-reset Bad\n")); got != "error bad phone-reset\n" {
		t.Fatalf("bad reset %q", got)
	}
	if got := raw(t, path, []byte("phone-state x\n")); got != "error unknown command\n" {
		t.Fatalf("phone-state with an argument %q", got)
	}
}

// The client's parser on its own (review T8): a malformed success reply
// is refused however the server came to send it.
func TestParsePhoneState(t *testing.T) {
	for _, bad := range []string{
		"ok listening",
		"ok listening evil.example.com",
		"ok listening host.tailnet-example.ts.net extra",
		"ok listening HOST.tailnet-example.ts.net",
		"ok cert-denied host.tailnet-example.ts.net",
		"ok cert-denied ",
		"ok something-else",
		"ok ",
		"listening host.tailnet-example.ts.net",
	} {
		if st, d, err := parsePhoneState(bad); err == nil {
			t.Errorf("%q parsed as %q %q", bad, st, d)
		}
	}
	if st, d, err := parsePhoneState("ok listening host.tailnet-example.ts.net"); err != nil || st != PhoneListening || d != "host.tailnet-example.ts.net" {
		t.Fatalf("%q %q %v", st, d, err)
	}
	if st, d, err := parsePhoneState("ok bind-failed"); err != nil || st != PhoneBindFailed || d != "" {
		t.Fatalf("%q %q %v", st, d, err)
	}
}

// A daemon without a phone listener says phones off; a client's daemon
// refuses every phone command, and never runs a handler.
func TestPhoneCommandsOffAndClient(t *testing.T) {
	_, path := startServer(t, Handler{})
	if err := ReloadPhones(path, 1, hashPh); !errors.Is(err, ErrPhonesOff) {
		t.Fatalf("off reload: %v", err)
	}
	if _, _, err := AskPhoneState(path); !errors.Is(err, ErrPhonesOff) {
		t.Fatalf("off state: %v", err)
	}
	var ran atomic.Int32
	_, cpath := startServer(t, Handler{Client: true,
		PhonesReload: func(uint64, string) error { ran.Add(1); return nil },
		PhoneConfirm: func(string, string) (Confirmed, error) { ran.Add(1); return Confirmed{Session: hashPh}, nil },
		PhoneState:   func() (string, string) { ran.Add(1); return PhoneListening, "host.tailnet-example.ts.net" },
		PhoneReset:   func(string) error { ran.Add(1); return nil }})
	for _, line := range []string{"phones-reload 1 " + hashPh, "phone-confirm iphone 123456", "phone-state", "phone-reset iphone"} {
		if got := raw(t, cpath, []byte(line+"\n")); got != "error "+phoneClientMsg+"\n" {
			t.Errorf("client %q: %q", line, got)
		}
	}
	if ran.Load() != 0 {
		t.Fatal("a client's daemon ran a phone handler")
	}
}

// V2: a reload that left a pairing unable to finish names it on the wire,
// and only valid names; V5: PhonesOff makes all four answer phones off.
func TestPhonesInterruptedAndOff(t *testing.T) {
	var names atomic.Value
	var off atomic.Bool
	_, path := startServer(t, Handler{
		PhonesReload: func(uint64, string) error { return &InterruptedError{Names: names.Load().([]string)} },
		PhoneConfirm: func(string, string) (Confirmed, error) { return Confirmed{Session: hashPh}, nil },
		PhoneState:   func() (string, string) { return PhoneStarting, "" },
		PhoneReset:   func(string) error { return nil },
		PhonesOff:    off.Load,
	})
	names.Store([]string{"ipad", "iphone"})
	if got := raw(t, path, []byte("phones-reload 4 "+hashPh+"\n")); got != "interrupted ipad iphone\n" {
		t.Fatalf("wire %q", got)
	}
	var ie *InterruptedError
	if err := ReloadPhones(path, 4, hashPh); !errors.As(err, &ie) || strings.Join(ie.Names, ",") != "ipad,iphone" {
		t.Fatalf("%v", err)
	}
	names.Store([]string{"Bad Name"})
	if err := ReloadPhones(path, 4, hashPh); err == nil || errors.As(err, &ie) {
		t.Fatalf("an invalid name: %v", err)
	}
	off.Store(true)
	for _, line := range []string{"phones-reload 4 " + hashPh, "phone-confirm iphone 123456", "phone-state", "phone-reset iphone"} {
		if got := raw(t, path, []byte(line+"\n")); got != "error phones off\n" {
			t.Errorf("%q off: %q", line, got)
		}
	}
}

// The notification commands: arguments checked before any handler runs,
// a wrong number's tries left within bounds, the pending description
// read strictly, and nothing on a client.
func TestPhoneNotifyCommands(t *testing.T) {
	var last []string
	var pending atomic.Value
	pending.Store(NotifyPending{Version: 4, Confirmed: time.Unix(1767225600, 0), Active: true})
	_, path := startServer(t, Handler{
		NotifyPending: func(name string) (NotifyPending, error) {
			last = append(last, name)
			if name == "ipad" {
				return NotifyPending{}, errors.New("notifications are unavailable")
			}
			return pending.Load().(NotifyPending), nil
		},
		NotifyConfirm: func(name string, version uint64, number string) (int, error) {
			last = append(last, fmt.Sprintf("%s %d %s", name, version, number))
			switch number {
			case "123456":
				return 0, nil
			case "000000":
				return 1, ErrWrongNumber
			case "000001":
				return 7, ErrWrongNumber
			case "999999":
				return 2, ErrOutcomeUnknown
			}
			return 0, errors.New("no number is waiting for iphone")
		},
		NotifyTest: func(name string) error {
			last = append(last, name)
			if name == "ipad" {
				return errors.New("ipad has no active subscription")
			}
			return nil
		},
		PhoneState: func() (string, string) { return PhoneListening, "host.tailnet-example.ts.net" },
	})
	if p, err := PendingNotify(path, "iphone"); err != nil || p.Version != 4 || !p.Active || p.Confirmed.Unix() != 1767225600 {
		t.Fatalf("pending: %+v %v", p, err)
	}
	for _, p := range []NotifyPending{{}, {Version: 9}, {Version: 2, Confirmed: time.Unix(1767225600, 0)}} {
		pending.Store(p)
		got, err := PendingNotify(path, "iphone")
		if err != nil || got.Version != p.Version || got.Active != p.Active || !got.Confirmed.Equal(p.Confirmed) {
			t.Fatalf("pending %+v: %+v %v", p, got, err)
		}
	}
	// One the daemon can't describe within the shape isn't sent.
	pending.Store(NotifyPending{Version: 3, Active: true})
	if _, err := PendingNotify(path, "iphone"); err == nil {
		t.Fatal("active without a confirmation passed")
	}
	if _, err := PendingNotify(path, "ipad"); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("pending error: %v", err)
	}
	for _, reply := range []string{"pending 0 0 0", "pending 01 0 0", "pending 1 0 1", "pending 1 12 0", "pending 1 0 2", "pending 1 0", "pending 1 0 0 x", "ok", "pending  1 0 0"} {
		if _, err := parsePending(reply); err == nil {
			t.Errorf("parsed %q", reply)
		}
	}
	if left, err := ConfirmNotify(path, "iphone", 4, "123456"); err != nil || left != 0 {
		t.Fatalf("right: %d %v", left, err)
	}
	if last[len(last)-1] != "iphone 4 123456" {
		t.Fatalf("the version didn't travel: %q", last)
	}
	if left, err := ConfirmNotify(path, "iphone", 4, "000000"); !errors.Is(err, ErrWrongNumber) || left != 1 {
		t.Fatalf("wrong: %d %v", left, err)
	}
	if got := raw(t, path, []byte("phone-notify-confirm iphone 4 000001\n")); got != "wrong 3\n" {
		t.Fatalf("tries left past the bound: %q", got)
	}
	if left, err := ConfirmNotify(path, "iphone", 4, "999999"); !errors.Is(err, ErrOutcomeUnknown) || left != 0 {
		t.Fatalf("unknown: %d %v", left, err)
	}
	if _, err := ConfirmNotify(path, "iphone", 4, "222222"); err == nil || !strings.Contains(err.Error(), "no number is waiting") {
		t.Fatalf("none waiting: %v", err)
	}
	if err := SendTestNotification(path, "iphone"); err != nil {
		t.Fatal(err)
	}
	if err := SendTestNotification(path, "ipad"); err == nil || !strings.Contains(err.Error(), "no active subscription") {
		t.Fatalf("test: %v", err)
	}
	last = nil
	for _, line := range []string{"phone-notify-confirm iphone 123456", "phone-notify-confirm iphone 4 12345", "phone-notify-confirm iPhone 4 123456",
		"phone-notify-confirm iphone 4 123456 x", "phone-notify-confirm  iphone 4 123456", "phone-notify-confirm iphone 4 ١٢٣٤٥٦",
		"phone-notify-confirm iphone 0 123456", "phone-notify-confirm iphone 04 123456", "phone-notify-confirm iphone -4 123456",
		"phone-notify-confirm iphone 99999999999999999999 123456",
		"phone-notify-pending", "phone-notify-pending iPhone", "phone-notify-pending iphone x",
		"phone-notify-test", "phone-notify-test iPhone", "phone-notify-test iphone x", "phone-notify-test ../x"} {
		if got := raw(t, path, []byte(line+"\n")); !strings.HasPrefix(got, "error bad phone-notify-") && got != "error unknown command\n" {
			t.Errorf("%q: %q", line, got)
		}
	}
	if len(last) != 0 {
		t.Fatalf("a handler ran for a malformed line: %q", last)
	}
	for _, bad := range []struct {
		name    string
		version uint64
		number  string
	}{{"Phone", 1, "123456"}, {"iphone", 1, "12 456"}, {"iphone", 0, "123456"}} {
		if _, err := ConfirmNotify(path, bad.name, bad.version, bad.number); err == nil {
			t.Errorf("%+v sent", bad)
		}
	}
	if err := SendTestNotification(path, "a b"); err == nil {
		t.Error("a bad name sent")
	}

	var ran atomic.Int32
	_, cpath := startServer(t, Handler{Client: true,
		NotifyPending: func(string) (NotifyPending, error) { ran.Add(1); return NotifyPending{}, nil },
		NotifyConfirm: func(string, uint64, string) (int, error) { ran.Add(1); return 0, nil },
		NotifyTest:    func(string) error { ran.Add(1); return nil }})
	for _, line := range []string{"phone-notify-pending iphone", "phone-notify-confirm iphone 1 123456", "phone-notify-test iphone"} {
		if got := raw(t, cpath, []byte(line+"\n")); got != "error "+phoneClientMsg+"\n" {
			t.Errorf("client %q: %q", line, got)
		}
	}
	_, opath := startServer(t, Handler{})
	if _, err := ConfirmNotify(opath, "iphone", 1, "123456"); !errors.Is(err, ErrPhonesOff) {
		t.Errorf("off: %v", err)
	}
	if _, err := PendingNotify(opath, "iphone"); !errors.Is(err, ErrPhonesOff) {
		t.Errorf("off: %v", err)
	}
	if ran.Load() != 0 {
		t.Fatal("a client's daemon ran a notification handler")
	}
}

// Once phone-reset's line is written, a reply that never comes whole, or
// a whole one that is neither ok nor an error line, is ErrOutcomeUnknown:
// the count may have been written. Before the line is written (no
// daemon) it is ErrNotRunning, and an error line stays a refusal.
func TestResetPhoneReplyLost(t *testing.T) {
	path := filepath.Join(sockDir(t), "pneu", "control")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ResetPhone(path, "iphone"); !errors.Is(err, ErrNotRunning) || errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("no daemon: %v", err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	answer := func(reply string) <-chan string {
		got := make(chan string, 1)
		go func() {
			c, err := ln.Accept()
			if err != nil {
				got <- ""
				return
			}
			defer c.Close()
			line, _ := bufio.NewReader(c).ReadString('\n')
			got <- line
			c.Write([]byte(reply))
		}()
		return got
	}
	for _, reply := range []string{"okay\n", "OK\n", "wrong 2\n", "unknown now\n", "\n", "error\n"} {
		got := answer(reply)
		if err := ResetPhone(path, "iphone"); !errors.Is(err, ErrOutcomeUnknown) {
			t.Errorf("reply %q: %v", reply, err)
		}
		<-got
	}
	got := answer("error no paired phone named iphone\n")
	if err := ResetPhone(path, "iphone"); err == nil || errors.Is(err, ErrOutcomeUnknown) || !strings.Contains(err.Error(), "no paired phone named iphone") {
		t.Errorf("a refusal: %v", err)
	}
	<-got
	for _, answer := range []string{"", "o", "ok"} {
		got := make(chan string, 1)
		go func() {
			c, err := ln.Accept()
			if err != nil {
				got <- ""
				return
			}
			defer c.Close()
			line, _ := bufio.NewReader(c).ReadString('\n')
			got <- line
			c.Write([]byte(answer))
		}()
		if err := ResetPhone(path, "iphone"); !errors.Is(err, ErrOutcomeUnknown) {
			t.Errorf("reply %q: %v", answer, err)
		}
		if l := <-got; l != "phone-reset iphone\n" {
			t.Errorf("sent %q", l)
		}
	}
}

// O3: once the number's line is written, a reply that never comes whole
// (the daemon closed, or answered half a line) is ErrOutcomeUnknown, not
// a failure: a slow write can promote after the deadline. Before the
// line is written (no daemon) it stays ErrNotRunning.
func TestConfirmNotifyReplyLost(t *testing.T) {
	path := filepath.Join(sockDir(t), "pneu", "control")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := ConfirmNotify(path, "iphone", 4, "123456"); !errors.Is(err, ErrNotRunning) || errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("no daemon: %v", err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	for _, answer := range []string{"", "o", "wrong 2"} {
		got := make(chan string, 1)
		go func() {
			c, err := ln.Accept()
			if err != nil {
				got <- ""
				return
			}
			defer c.Close()
			line, _ := bufio.NewReader(c).ReadString('\n')
			got <- line
			c.Write([]byte(answer))
		}()
		left, err := ConfirmNotify(path, "iphone", 4, "123456")
		if !errors.Is(err, ErrOutcomeUnknown) || left != 0 {
			t.Errorf("reply %q: %d %v", answer, left, err)
		}
		if l := <-got; l != "phone-notify-confirm iphone 4 123456\n" {
			t.Errorf("sent %q", l)
		}
	}
}
