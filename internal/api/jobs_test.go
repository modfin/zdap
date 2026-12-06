package api

import (
	"context"
	"testing"
	"time"

	"github.com/modfin/zdap/internal/replication"
)

// waitFor polls cond until it holds, failing the test after a second.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met within 1s")
		}
		time.Sleep(time.Millisecond)
	}
}

// finish runs a job to completion so the registry sees a terminal state.
func finish(t *testing.T, r *jobRegistry, err error) string {
	t.Helper()
	done := make(chan struct{})
	id := r.start(func(context.Context, func(replication.Progress)) error {
		close(done)
		return err
	})
	<-done
	waitFor(t, func() bool {
		j, _ := r.get(id)
		return j.State != "running"
	})
	return id
}

func Test_list_newestFirst(t *testing.T) {
	r := newJobs()
	for range 3 {
		finish(t, r, nil)
		time.Sleep(2 * time.Millisecond) // distinct Started timestamps
	}
	got := r.list("")
	if len(got) != 3 {
		t.Fatalf("listed %d jobs, want 3", len(got))
	}
	for i := 1; i < len(got); i++ {
		if got[i].Started.After(got[i-1].Started) {
			t.Errorf("job %d started after job %d: must be newest first", i, i-1)
		}
	}
}

// The query a scheduler actually makes: what is in flight right now?
func Test_list_filtersByState(t *testing.T) {
	r := newJobs()
	finish(t, r, nil)
	block := make(chan struct{})
	defer close(block)
	r.start(func(context.Context, func(replication.Progress)) error {
		<-block
		return nil
	})

	waitFor(t, func() bool { return len(r.list("running")) == 1 })
	for state, want := range map[string]int{"done": 1, "": 2, "failed": 0} {
		if got := len(r.list(state)); got != want {
			t.Errorf("list(%q) has %d jobs, want %d", state, got, want)
		}
	}
}

// Finished jobs are pruned, so a daemon replicating nightly does not
// accumulate them for its whole lifetime.
func Test_prune_boundsFinishedJobs(t *testing.T) {
	r := newJobs()
	for range keepFinished + 25 {
		finish(t, r, nil)
	}
	if got := len(r.list("")); got > keepFinished+1 {
		t.Errorf("%d jobs kept, want at most %d: finished jobs must be bounded", got, keepFinished+1)
	}
}

// A running job must never be pruned, however many finish around it.
func Test_prune_keepsRunningJobs(t *testing.T) {
	r := newJobs()
	block := make(chan struct{})
	defer close(block)
	running := r.start(func(context.Context, func(replication.Progress)) error {
		<-block
		return nil
	})
	for range keepFinished + 50 {
		finish(t, r, nil)
	}
	if _, ok := r.get(running); !ok {
		t.Error("a running job was pruned")
	}
}

func Test_list_copiesProgress(t *testing.T) {
	r := newJobs()
	block := make(chan struct{})
	defer close(block)
	r.start(func(_ context.Context, report func(replication.Progress)) error {
		report(replication.Progress{Peer: "10.0.0.1", Sent: 42})
		<-block
		return nil
	})
	waitFor(t, func() bool {
		l := r.list("running")
		return len(l) == 1 && len(l[0].Progress) == 1
	})

	// Mutating what we got back must not reach the registry.
	got := r.list("running")[0]
	got.Progress["10.0.0.1"] = replication.Progress{Sent: 999}
	if sent := r.list("running")[0].Progress["10.0.0.1"].Sent; sent != 42 {
		t.Errorf("registry reports Sent = %d, want 42", sent)
	}
}
