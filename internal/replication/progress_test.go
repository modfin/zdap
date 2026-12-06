package replication

import (
	"io"
	"math"
	"strings"
	"sync"
	"testing"
)

// The total comes from `zfs send -P`, which prints a tab-separated header
// before any data moves. Neither -v nor -P emits periodic progress, so this is
// the only thing worth parsing out of stderr.
func Test_sizeFromSendHeader_readsTotal(t *testing.T) {
	s := &sizeFromSendHeader{}
	_, _ = io.WriteString(s, "full\tzdap/databases/zdap-x-base-2026-01-01T00.00.00@snap\t127167190064\n")
	_, _ = io.WriteString(s, "size\t127167190064\n")

	if got := s.total.Load(); got != 127167190064 {
		t.Errorf("total = %d, want 127167190064", got)
	}
	if !strings.Contains(s.String(), "size") {
		t.Errorf("tail = %q: stderr is still kept for error reporting", s.String())
	}
}

// Writes do not arrive aligned to lines.
func Test_sizeFromSendHeader_handlesSplitWrites(t *testing.T) {
	s := &sizeFromSendHeader{}
	for _, chunk := range []string{"full\tds@snap\t12", "3\nsi", "ze\t4", "56\n"} {
		_, _ = io.WriteString(s, chunk)
	}
	if got := s.total.Load(); got != 456 {
		t.Errorf("total = %d, want 456", got)
	}
}

func Test_sizeFromSendHeader_ignoresHumanFormat(t *testing.T) {
	s := &sizeFromSendHeader{}
	// Without -P, zfs prints "estimated size is 118G" -- unparseable, and must
	// leave the total at zero rather than guessing.
	_, _ = io.WriteString(s, "full send of ds@snap estimated size is 118G\ntotal estimated size is 118G\n")
	if got := s.total.Load(); got != 0 {
		t.Errorf("total = %d, want 0", got)
	}
}

func Test_sizeFromSendHeader_tailIsBounded(t *testing.T) {
	s := &sizeFromSendHeader{}
	for range 1000 {
		_, _ = io.WriteString(s, strings.Repeat("noise ", 100)+"\n")
	}
	if n := len(s.String()); n >= 16384 {
		t.Errorf("kept %d bytes: a chatty failure must not grow without limit", n)
	}
}

func Test_countingReader_counts(t *testing.T) {
	c := &countingReader{r: strings.NewReader(strings.Repeat("x", 5000))}
	n, err := io.Copy(io.Discard, c)
	if err != nil {
		t.Fatal(err)
	}
	if n != 5000 || c.n.Load() != 5000 {
		t.Errorf("copied %d, counted %d, want 5000 both", n, c.n.Load())
	}
}

// The real pattern: one goroutine streams while the progress ticker samples the
// counter. Concurrent Reads are not a case that happens, and testing them would
// only prove that strings.Reader is not thread-safe.
func Test_countingReader_safeToSampleWhileReading(t *testing.T) {
	c := &countingReader{r: strings.NewReader(strings.Repeat("x", 100000))}

	var wg sync.WaitGroup
	done := make(chan struct{})
	wg.Go(func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, c)
	})
	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
					_ = c.n.Load()
				}
			}
		})
	}
	wg.Wait()
	if got := c.n.Load(); got != 100000 {
		t.Errorf("counted %d, want 100000", got)
	}
}

func Test_Progress_Percent(t *testing.T) {
	if got := (Progress{Sent: 50, Total: 100}).Percent(); math.Abs(got-50) > 0.001 {
		t.Errorf("Percent = %v, want 50", got)
	}
	if got := (Progress{Sent: 50}).Percent(); got != -1 {
		t.Errorf("Percent = %v, want -1 for an unknown total, not a divide by zero", got)
	}

	// Total is an estimate from `zfs send -P`, and a transfer can send slightly
	// more than it predicted.
	if got := (Progress{Sent: 127882641408, Total: 127167190064}).Percent(); got != 100 {
		t.Errorf("Percent = %v: an overshooting estimate must not report more than 100%%", got)
	}
}
