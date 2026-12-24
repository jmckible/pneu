package web

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/teststand"
)

// However a driver goes, what it started goes with it, and close returns.
// The driver here is a shell and its browser a stand-in of its group.
func TestLineDriverClose(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		during func(t *testing.T, d *lineDriver)
		signal syscall.Signal
	}{
		"told to quit": {},
		// Dead at once, with no shutdown of its own.
		"killed": {signal: syscall.SIGKILL},
		// Stuck: it reads nothing, so a request past the pipe's size
		// can't be written either.
		"stopped": {signal: syscall.SIGSTOP, during: func(t *testing.T, d *lineDriver) {
			if _, err := d.do("eval", map[string]any{"js": strings.Repeat("x", 4<<20)}); err == nil {
				t.Error("a stopped driver answered")
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			said := filepath.Join(t.TempDir(), "browser")
			d, err := startLineDriver(t, exec.Command("sh", "-c", `sh -c '`+strings.ReplaceAll(teststand.Idle(), "'", `'\''`)+`' browser </dev/null >/dev/null 2>&1 &
echo $! >`+teststand.Quote(said)+`
echo '{"ready":true}'
read -r _
echo '{"id":1,"ok":true}'`))
			if err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(said)
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil {
				t.Fatal(err)
			}
			browser, err := teststand.Find(pid, "browser")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { browser.Kill() })
			if c.signal != 0 {
				// It never answers again, so how long it is given
				// changes nothing but the test's own time.
				d.answers, d.quits = time.Second, time.Second
				d.cmd.Process.Signal(c.signal)
			}
			if c.during != nil {
				c.during(t, d)
			}
			if !teststand.Alive(browser) {
				t.Fatal("the browser ended before the driver was closed")
			}
			d.close()
			if !teststand.Ended(browser) {
				t.Error("the browser outlived its driver")
			}
		})
	}
}
