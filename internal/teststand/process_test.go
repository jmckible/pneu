package teststand

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
)

func TestFind(t *testing.T) {
	t.Parallel()
	for _, pid := range []int{-1, 0, 1} {
		if p, err := Find(pid, ""); err == nil {
			t.Errorf("a handle to %d: %v", pid, p)
		}
	}
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	t.Cleanup(func() {
		if !waited {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	if _, err := find(cmd.Process.Pid, "another", 0); err == nil {
		t.Error("a handle to a process of another command line")
	}
	if _, err := find(cmd.Process.Pid, "slee", 0); err == nil {
		t.Error("a handle by part of an argument")
	}
	p, err := Find(cmd.Process.Pid, "sleep")
	if err != nil {
		t.Fatal(err)
	}
	if !Alive(p) {
		t.Error("not alive while it sleeps")
	}
	p.Kill()
	if !Ended(p) {
		t.Error("alive once killed, though not waited for")
	}
	if p.Signal(syscall.Signal(0)) != nil {
		t.Error("waited for already, so not the state that was meant")
	}
	cmd.Wait()
	waited = true
	if Alive(p) {
		t.Error("alive once waited for")
	}
	if err := p.Kill(); err != os.ErrProcessDone {
		t.Errorf("a signal after its end: %v", err)
	}
	if _, err := Find(cmd.Process.Pid, "sleep"); err == nil {
		t.Error("a handle to a process that has ended")
	}
}
