package testpark

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func waitsHere(c chan struct{}) { <-c }

func TestAt(t *testing.T) {
	c, done := make(chan struct{}), make(chan struct{})
	if len(at("chan receive", "testpark.waitsHere(")) != 0 {
		t.Fatal("parked before it was called")
	}
	go func() { waitsHere(c); close(done) }()
	p := Wait(t, done, "chan receive", "testpark.waitsHere(")
	Still(t, p, done)
	for _, state := range []string{"select", "chan", "chan receive ", ""} {
		if len(at(state, "testpark.waitsHere(")) != 0 {
			t.Fatalf("found in %q, a state it isn't in", state)
		}
	}
	// Another goroutine at the same place isn't the one that was found.
	c2, done2 := make(chan struct{}), make(chan struct{})
	go func() { waitsHere(c2); close(done2) }()
	for late := time.Now().Add(30 * time.Second); len(at("chan receive", "testpark.waitsHere(")) != 2; time.Sleep(time.Millisecond) {
		if time.Now().After(late) {
			t.Fatalf("%d goroutines parked, want both", len(at("chan receive", "testpark.waitsHere(")))
		}
	}
	close(c)
	<-done
	if ids := at("chan receive", "testpark.waitsHere("); len(ids) != 1 || ids[0] == p.id {
		t.Fatalf("%v, with %s gone", ids, p.id)
	}
	close(c2)
	<-done2
}

// In a bubble whose clock a mutex has stopped, too.
func TestWaitInBubble(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		mu.Lock()
		done := make(chan struct{})
		go func() { lockHere(&mu); close(done) }()
		start := time.Now()
		p := Wait(t, done, "sync.Mutex.Lock", "testpark.lockHere(")
		Still(t, p, done)
		mu.Unlock()
		<-done
		if d := time.Since(start); d != 0 {
			t.Fatalf("the bubble's clock moved %v", d)
		}
	})
}

func lockHere(mu *sync.Mutex) { mu.Lock() }
