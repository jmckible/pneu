package peer

import "time"

// Clock is what a whois lease runs on: two clocks, because each misses a
// case the other catches. The wall clock keeps going through a suspend,
// which Go's monotonic clock doesn't (internal/wake); the monotonic clock
// can't be stepped backward, which the wall clock can. A lease is lapsed
// as soon as either says so. The phone listener's leases use it too.
type Clock struct {
	Wall func() time.Time     // without the monotonic reading
	Mono func() time.Duration // awake time: stops in suspend, never steps
}

// SystemClock is the real pair.
func SystemClock() Clock {
	start := time.Now()
	return Clock{
		Wall: func() time.Time { return time.Now().Round(0) },
		Mono: func() time.Duration { return time.Since(start) },
	}
}

// Instant is one reading of both clocks.
type Instant struct {
	wall time.Time
	mono time.Duration
}

// Now reads both clocks.
func (c Clock) Now() Instant { return Instant{wall: c.Wall(), mono: c.Mono()} }

// Deadline is an Instant plus a duration on both clocks. The zero
// Deadline has always passed.
type Deadline struct {
	wall time.Time
	mono time.Duration
	set  bool
}

// Add is the deadline d after i: a lease granted by a whois asked at i.
func (i Instant) Add(d time.Duration) Deadline {
	return Deadline{wall: i.wall.Add(d), mono: i.mono + d, set: true}
}

// Left is the time left at i: the smaller of the two clocks' remainders.
func (d Deadline) Left(i Instant) time.Duration {
	if !d.set {
		return -1
	}
	return min(d.wall.Sub(i.wall), d.mono-i.mono)
}

// Lapsed: no time left at i.
func (d Deadline) Lapsed(i Instant) bool { return d.Left(i) <= 0 }
