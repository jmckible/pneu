package testslot

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/teststand"
)

// holdEnv makes this binary a holder: it takes slots, starts a child that
// outlives it, says so with the child's pid, and holds until its stdin
// closes.
const holdEnv = "PNEU_TESTSLOT_HOLD"

func TestMain(m *testing.M) {
	if spec := os.Getenv(holdEnv); spec != "" {
		if err := hold(spec); err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func hold(spec string) error {
	var k, weight int
	var dir string
	if _, err := fmt.Sscanf(spec, "%d %d %s", &k, &weight, &dir); err != nil {
		return err
	}
	held, err := testPool(dir, k).take(weight)
	if err != nil {
		return err
	}
	child := exec.Command("cat")
	child.Stdin, child.Stdout = os.NewFile(3, "ask"), os.NewFile(4, "answer")
	if err := child.Start(); err != nil {
		return err
	}
	fmt.Println("held", child.Process.Pid)
	io.Copy(io.Discard, os.Stdin)
	release(held)
	return nil
}

func testPool(dir string, k int) pool { return pool{dir: dir, k: k, poll: 2 * time.Millisecond} }

func newPool(t *testing.T, k int) pool { return testPool(filepath.Join(t.TempDir(), "slots"), k) }

type holder struct {
	t     *testing.T
	cmd   *exec.Cmd
	stdin io.Closer
	out   *bufio.Scanner
	// Its child's stdin and stdout, a cat's, which ends with ask.
	ask, answer *os.File
}

func startHolder(t *testing.T, p pool, weight int) *holder {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), fmt.Sprintf("%s=%d %d %s", holdEnv, p.k, weight, p.dir))
	// A group, which its child is in: a holder that says nothing leaves
	// no child whose pid is known.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	asked, ask, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	answer, answered, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ask.Close(); answer.Close() })
	cmd.ExtraFiles = []*os.File{asked, answered}
	err = cmd.Start()
	asked.Close()
	answered.Close()
	if err != nil {
		t.Fatal(err)
	}
	h := &holder{t, cmd, in, bufio.NewScanner(out), ask, answer}
	t.Cleanup(func() {
		if cmd.ProcessState == nil { // not waited for: the pid is its own
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			cmd.Wait()
		}
	})
	return h
}

// holding waits until the holder has its slots and its child, and sees to
// it that the child ends with the test. The
// pid is the child's own as it is said, the holder living and not waiting
// for it, and the handle taken then is the child's for good.
func (h *holder) holding() {
	h.t.Helper()
	h.out.Scan()
	s, ok := strings.CutPrefix(h.out.Text(), "held ")
	pid, err := strconv.Atoi(s)
	if !ok || err != nil {
		h.t.Fatalf("the holder said %q", h.out.Text())
	}
	child, err := teststand.Find(pid, "cat")
	if err != nil {
		h.t.Fatalf("the holder's child: %v", err)
	}
	h.t.Cleanup(func() { child.Kill() })
}

func (p pool) free(t *testing.T, weight int) bool {
	t.Helper()
	held, err := p.try(weight)
	if err != nil {
		t.Fatal(err)
	}
	release(held)
	return held != nil
}

func TestLimitAcrossProcesses(t *testing.T) {
	p := newPool(t, 2)
	a, b := startHolder(t, p, 1), startHolder(t, p, 1)
	a.holding()
	b.holding()
	if p.free(t, 1) {
		t.Fatal("a third slot of two")
	}
	c := startHolder(t, p, 1)
	a.stdin.Close()
	c.holding()
	if p.free(t, 1) {
		t.Fatal("a third slot of two, after one was handed on")
	}
}

func TestAllOrNothing(t *testing.T) {
	p := newPool(t, 3)
	h := startHolder(t, p, 2)
	h.holding()
	if p.free(t, 2) {
		t.Fatal("two slots with one free")
	}
	if !p.free(t, 1) {
		t.Fatal("the failed try kept a slot")
	}
	two := startHolder(t, p, 2)
	h.stdin.Close()
	two.holding()
}

// Callers that want most of the slots among callers that want one: each
// gets its turn, and no more than k are ever held.
func TestContention(t *testing.T) {
	p := newPool(t, 3)
	var held atomic.Int32
	var wg sync.WaitGroup
	for i := range 8 {
		weight := 1 + i%2
		wg.Go(func() {
			for range 5 {
				files, err := p.take(weight)
				if err != nil {
					t.Error(err)
					return
				}
				if n := held.Add(int32(weight)); n > 3 {
					t.Errorf("%d slots held of 3", n)
				}
				time.Sleep(time.Millisecond)
				held.Add(int32(-weight))
				release(files)
			}
		})
	}
	wg.Wait()
}

func TestKilledHolder(t *testing.T) {
	p := newPool(t, 1)
	h := startHolder(t, p, 1)
	h.holding()
	if p.free(t, 1) {
		t.Fatal("the holder holds nothing")
	}
	h.cmd.Process.Kill()
	h.cmd.Wait()
	if !p.free(t, 1) {
		t.Fatal("the slot outlived its holder")
	}
	// It lived as the slot was found free: it answers what it is asked only
	// now. One killed with the holder never does, however long its exit takes.
	h.ask.Write([]byte("?"))
	h.answer.SetReadDeadline(time.Now().Add(30 * time.Second))
	if _, err := io.ReadFull(h.answer, make([]byte, 1)); err != nil {
		t.Fatalf("the holder's child ended with it: %v", err)
	}
}

func TestReleasedOnCleanup(t *testing.T) {
	p := newPool(t, 1)
	t.Run("holding", func(t *testing.T) {
		p.browser(t, 1)
		if p.free(t, 1) {
			t.Fatal("nothing held")
		}
	})
	if !p.free(t, 1) {
		t.Fatal("held after the test")
	}
}

func TestWeightRefused(t *testing.T) {
	p := newPool(t, 2)
	for _, weight := range []int{-1, 0, 3} {
		if held, err := p.take(weight); err == nil {
			release(held)
			t.Errorf("weight %d of 2 taken", weight)
		}
	}
}

func TestDirectory(t *testing.T) {
	root := t.TempDir()
	uid := os.Getuid()
	ours := filepath.Join(root, "ours")
	for range 2 {
		if err := ensureDir(ours, uid); err != nil {
			t.Fatal(err)
		}
	}
	if fi, err := os.Stat(ours); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("made %v, %v", fi.Mode(), err)
	}
	if ensureDir(ours, uid+1) == nil {
		t.Error("another user's directory taken")
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(ours, link); err != nil {
		t.Fatal(err)
	}
	if ensureDir(link, uid) == nil {
		t.Error("a symlink taken")
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if ensureDir(file, uid) == nil {
		t.Error("a file taken")
	}
	if err := os.Chmod(ours, 0o750); err != nil {
		t.Fatal(err)
	}
	if ensureDir(ours, uid) == nil {
		t.Error("a directory open to the group taken")
	}
}

func TestCount(t *testing.T) {
	for _, c := range []struct {
		override, online string
		want             int
	}{
		{"", "0-19\n", 8},
		{"", "0-3\n", 4},
		{"", "0\n", 4},
		{"", "0-7,16-23,30\n", 6},
		{"3", "0-19\n", 3},
		{"40", "0-19\n", 40},
	} {
		if got, err := count(c.override, c.online); err != nil || got != c.want {
			t.Errorf("count(%q, %q) = %d, %v; want %d", c.override, c.online, got, err, c.want)
		}
	}
	for _, bad := range []string{"0", "-1", "all"} {
		if n, err := count(bad, "0-19\n"); err == nil {
			t.Errorf("%s=%s gave %d", envCount, bad, n)
		}
	}
	if n, err := count("", "nonsense"); err != nil || n < 4 {
		t.Errorf("no CPU list: %d, %v", n, err)
	}
}
