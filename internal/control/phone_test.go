package control

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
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
