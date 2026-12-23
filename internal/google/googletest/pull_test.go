package googletest

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/google"
)

const pullSub = "pneu-personal"

// pullSetup is a fake with a subscription, an API on it and the owner's
// access token. Pulls are held for as long as the test runs.
func pullSetup(t *testing.T) (*Fake, *google.API, string) {
	t.Helper()
	f := New(t)
	f.PullHold = time.Hour
	f.AddTopic(pullSub)
	f.SetSubscription(pullSub, pullSub, `{"ackDeadlineSeconds":30}`)
	u := f.AddUser("owner@example.com")
	const access = "ya29.owner"
	f.access[access] = &accessTok{g: &grant{user: &u, kind: google.Owner}, expiry: Epoch.Add(24 * time.Hour)}
	return f, f.NewAPI(google.Options{PullTimeout: 2 * time.Hour}), access
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// From the moment a cancelled Pull has returned, the fake holds nothing for
// it, and the next message is the next pull's.
func TestGivenUpPullTakesNothing(t *testing.T) {
	f, api, access := pullSetup(t)
	for range 50 {
		ctx, cancel := context.WithCancel(context.Background())
		gaveUp := make(chan error, 1)
		go func() { _, err := api.Pull(ctx, access, f.Project, pullSub); gaveUp <- err }()
		eventually(t, "the pull held", func() bool { return f.Holding(pullSub) == 1 })
		cancel()
		if err := <-gaveUp; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if n := f.Holding(pullSub); n != 0 {
			t.Fatalf("%d pulls held with their client gone", n)
		}
		f.Publish(pullSub, 1)
		ids, err := api.Pull(context.Background(), access, f.Project, pullSub)
		if err != nil || len(ids) != 1 {
			t.Fatal(ids, err)
		}
		if err := api.Ack(context.Background(), access, f.Project, pullSub, ids); err != nil {
			t.Fatal(err)
		}
	}
}

// A pull given up while its request was still on its way: arriving, it
// takes nothing and isn't logged.
func TestGivenUpBeforeArriving(t *testing.T) {
	f, _, access := pullSetup(t)
	f.Publish(pullSub, 1)
	pull := func(id string) {
		r := httptest.NewRequest("POST", "/"+google.PubSubHost+"/v1/projects/"+f.Project+"/subscriptions/"+pullSub+":pull",
			strings.NewReader(`{"maxMessages":10}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+access)
		r.Header.Set(callHeader, id)
		f.serve(httptest.NewRecorder(), r)
	}
	f.calls["late"], f.calls["live"] = &call{gone: true}, &call{}
	pull("late")
	if f.Queued(pullSub) != 1 || f.Calls(google.OpPull) != 0 {
		t.Fatalf("queued %d, %d pulls logged", f.Queued(pullSub), f.Calls(google.OpPull))
	}
	pull("live")
	if f.Outstanding(pullSub) != 1 || f.Calls(google.OpPull) != 1 {
		t.Fatalf("outstanding %d, %d pulls logged", f.Outstanding(pullSub), f.Calls(google.OpPull))
	}
	if h := f.Requests()[0].Header.Get(callHeader); h != "" {
		t.Fatalf("%s logged: %q", callHeader, h)
	}
}

// A message delivered and not acked is queued again once its subscription's
// ack deadline passes on the fake's clock, a pull held then getting it; an
// acked one never.
func TestAckDeadline(t *testing.T) {
	f, api, access := pullSetup(t)
	ctx := context.Background()
	f.Publish(pullSub, 2)
	ids, err := api.Pull(ctx, access, f.Project, pullSub)
	if err != nil || len(ids) != 2 {
		t.Fatal(ids, err)
	}
	if err := api.Ack(ctx, access, f.Project, pullSub, ids[:1]); err != nil {
		t.Fatal(err)
	}
	again := make(chan int, 1)
	go func() { ids, _ := api.Pull(ctx, access, f.Project, pullSub); again <- len(ids) }()
	eventually(t, "the pull held", func() bool { return f.Holding(pullSub) == 1 })
	f.Clock.Advance(30*time.Second - time.Nanosecond)
	if f.Outstanding(pullSub) != 1 || f.Queued(pullSub) != 0 {
		t.Fatalf("before the deadline: outstanding %d, queued %d", f.Outstanding(pullSub), f.Queued(pullSub))
	}
	f.Clock.Advance(time.Nanosecond)
	if n := <-again; n != 1 {
		t.Fatalf("%d messages at the deadline, want 1", n)
	}
}
