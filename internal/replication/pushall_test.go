package replication

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// sameElements reports whether a and b hold the same strings in any order.
func sameElements(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

type fakePusher struct {
	mu       sync.Mutex
	seen     []string
	inFlight int
	peak     int
	hold     time.Duration
	fail     map[string]error
}

func (f *fakePusher) Push(ctx context.Context, peer, pool, dataset string, report func(Progress)) error {
	f.mu.Lock()
	f.seen = append(f.seen, peer)
	f.inFlight++
	if f.inFlight > f.peak {
		f.peak = f.inFlight
	}
	f.mu.Unlock()

	time.Sleep(f.hold)

	f.mu.Lock()
	f.inFlight--
	err := f.fail[peer]
	f.mu.Unlock()
	return err
}

// The point of the change: the sends must overlap. Run in sequence, a base
// bigger than the free ARC is read off the platters once per peer.
func Test_PushAll_runsTargetsConcurrently(t *testing.T) {
	f := &fakePusher{hold: 50 * time.Millisecond}
	targets := []string{"a", "b", "c"}

	start := time.Now()
	if err := PushAll(context.Background(), f, "pool", "zdap-x-base-2026-01-01T00.00.00", targets, nil); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)

	if f.peak != 3 {
		t.Errorf("%d sends in flight at once, want all 3", f.peak)
	}
	if elapsed >= 120*time.Millisecond {
		t.Errorf("took %s: sequential would take at least 150ms", elapsed)
	}
	if !sameElements(f.seen, targets) {
		t.Errorf("pushed to %q, want %q", f.seen, targets)
	}
}

// One unreachable peer must not stop the others, and every failure must be
// reported rather than only the first.
func Test_PushAll_oneFailureDoesNotStopTheRest(t *testing.T) {
	boom := errors.New("connection refused")
	f := &fakePusher{fail: map[string]error{"b": boom}}

	err := PushAll(context.Background(), f, "pool", "zdap-x-base-2026-01-01T00.00.00", []string{"a", "b", "c"}, nil)

	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want it to wrap %v", err, boom)
	}
	if !strings.Contains(err.Error(), "to b") {
		t.Errorf("err = %v, want it to name peer b", err)
	}
	if want := []string{"a", "b", "c"}; !sameElements(f.seen, want) {
		t.Errorf("pushed to %q, want %q: a and c still attempted", f.seen, want)
	}
}

func Test_PushAll_reportsEveryFailure(t *testing.T) {
	one, two := errors.New("one"), errors.New("two")
	f := &fakePusher{fail: map[string]error{"a": one, "c": two}}

	err := PushAll(context.Background(), f, "pool", "zdap-x-base-2026-01-01T00.00.00", []string{"a", "b", "c"}, nil)

	if !errors.Is(err, one) || !errors.Is(err, two) {
		t.Errorf("err = %v, want both failures reported", err)
	}
}

func Test_PushAll_noTargets(t *testing.T) {
	f := &fakePusher{}
	if err := PushAll(context.Background(), f, "pool", "zdap-x", nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(f.seen) != 0 {
		t.Errorf("pushed to %q, want nothing", f.seen)
	}
}
