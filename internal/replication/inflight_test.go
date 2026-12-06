package replication

import (
	"sync"
	"testing"
)

// Two pushes of the same base to the same peer fight over one `zfs recv` and
// the loser fails. A retry issued while the previous attempt is still
// unwinding, such as a scheduler retrying a slow transfer, would do exactly
// that.
func Test_begin_refusesTheSamePairTwice(t *testing.T) {
	c := &Client{inFlight: map[string]struct{}{}}

	const x1 = "192.0.2.1|zdap-x-base-2026-01-01T00.00.00"
	if !c.begin(x1) {
		t.Fatal("first push refused")
	}
	if c.begin(x1) {
		t.Error("second push of the same base to the same peer must be refused")
	}

	// Different peer, and different base on the same peer, are independent.
	for _, key := range []string{
		"192.0.2.2|zdap-x-base-2026-01-01T00.00.00",
		"192.0.2.1|zdap-y-base-2026-01-01T00.00.00",
	} {
		if !c.begin(key) {
			t.Errorf("%s refused, want it independent of %s", key, x1)
		}
	}

	// Releasing lets the next attempt through, so a failed transfer can retry.
	c.end(x1)
	if !c.begin(x1) {
		t.Error("push refused after the previous one ended")
	}
}

func Test_begin_isRaceFree(t *testing.T) {
	c := &Client{inFlight: map[string]struct{}{}}

	var mu sync.Mutex
	won := 0
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if c.begin("peer|dataset") {
				mu.Lock()
				won++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if won != 1 {
		t.Errorf("%d callers hold the pair, want exactly 1", won)
	}
}
