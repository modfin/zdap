package bases

import (
	"testing"
	"time"
)

// The restore container must not keep being probed once it is up: every probe
// is a connection, and a connection that lands during the shutdown checkpoint
// can make PostgreSQL 10 abort the shutdown (pylon, 2026-11-29).
func TestBaseHealthcheckOnlyProbesWhileStarting(t *testing.T) {
	hc := baseHealthcheck("echo SELECT 1 | psql -U postgres")

	if got := hc.Test; len(got) != 2 || got[0] != "CMD-SHELL" || got[1] != "echo SELECT 1 | psql -U postgres" {
		t.Errorf("Test = %q, want the resource's command run through the shell", got)
	}
	if hc.StartInterval != time.Second {
		t.Errorf("StartInterval = %s, want 1s so a started database is noticed at once", hc.StartInterval)
	}
	// Longer than any restore, so no probe runs during the restore or the stop
	// that follows it. jamboree takes over 6 h.
	if hc.Interval < 12*time.Hour {
		t.Errorf("Interval = %s, want it longer than any restore", hc.Interval)
	}
	// A probe that fails after the start period is next tried a whole Interval
	// later, and the wait for a healthy container has no timeout.
	if hc.StartPeriod < 10*time.Minute {
		t.Errorf("StartPeriod = %s, want room for a slow start", hc.StartPeriod)
	}
}
