package testpark

import "testing"

func waitsHere(c chan struct{}) { <-c }

func TestAt(t *testing.T) {
	c, done := make(chan struct{}), make(chan struct{})
	if At("testpark.waitsHere(") {
		t.Fatal("parked before it was called")
	}
	go func() { waitsHere(c); close(done) }()
	Wait(t, done, "testpark.waitsHere(", "[chan receive")
	if At("testpark.waitsHere(", "[select") {
		t.Fatal("a state it isn't in")
	}
	close(c)
	<-done
}
