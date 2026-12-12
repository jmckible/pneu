package peer

import (
	"strings"
	"testing"
	"time"
)

// A deadline is on both clocks, and passes when either says so (W1).
func TestDeadline(t *testing.T) {
	if s := SystemClock().Wall().String(); strings.Contains(s, "m=") {
		t.Fatalf("the wall clock carries a monotonic reading: %s", s)
	}
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	at := func(wall, mono time.Duration) Instant { return Instant{wall: base.Add(wall), mono: mono} }
	d := at(0, 0).Add(time.Minute)
	for _, c := range []struct {
		name       string
		wall, mono time.Duration
		left       time.Duration
	}{
		{"awake", 10 * time.Second, 10 * time.Second, 50 * time.Second},
		{"suspended an hour", time.Hour, 10 * time.Second, -time.Hour + time.Minute},
		{"wall stepped back an hour", -time.Hour + 30*time.Second, 30 * time.Second, 30 * time.Second},
		{"wall stepped back, a minute awake", -time.Hour + time.Minute, time.Minute, 0},
	} {
		if got := d.Left(at(c.wall, c.mono)); got != c.left {
			t.Errorf("%s: %v left, want %v", c.name, got, c.left)
		}
	}
	if !(Deadline{}).Lapsed(at(0, 0)) {
		t.Error("the zero deadline hasn't passed")
	}
}
