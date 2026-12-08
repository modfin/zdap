package replication

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// A peer certificate proves who is pushing, not what. These cases must be
// refused by authorize() before any zfs command runs -- the assertion is that
// the error is *Rejected rather than a zfs failure, which is what proves the
// gate came first rather than the pool simply not existing.
func Test_Recv_refusesUnauthorizedDatasets(t *testing.T) {
	r := NewReceiver("zdap/databases", func(resource string) bool {
		return resource == "postgres-app"
	}, func(resource string) {
		t.Errorf("a refused dataset was reported as received (%s)", resource)
	})

	for name, dataset := range map[string]string{
		"not a base name":        "tank/anything",
		"path traversal":         "../../../etc/passwd",
		"a clone, not a base":    "zdap-postgres-app-base-2026-11-22T10.54.02-clone-2026-11-22T11.00.00.abc",
		"snapshot suffix":        "zdap-postgres-app-base-2026-11-22T10.54.02@snap",
		"resource not on node":   "zdap-postgres-elsewhere-base-2026-11-22T10.54.02",
		"empty":                  "",
		"plausible but bogus ts": "zdap-postgres-app-base-tomorrow",
	} {
		err := r.Recv(context.Background(), dataset, "peer", strings.NewReader(""), nil)
		var rejected *Rejected
		if !errors.As(err, &rejected) {
			t.Errorf("%s: expected a *Rejected before zfs ran, got %v", name, err)
		}
	}
}

func Test_ResumeToken_refusesUnauthorizedDatasets(t *testing.T) {
	r := NewReceiver("zdap/databases", func(string) bool { return false }, nil)

	_, err := r.ResumeToken(context.Background(), "zdap-postgres-app-base-2026-11-22T10.54.02")
	var rejected *Rejected
	if !errors.As(err, &rejected) {
		t.Fatalf("expected a *Rejected, got %v", err)
	}
	if !strings.Contains(err.Error(), "not configured on this node") {
		t.Errorf("err = %v, want it to say the resource is not configured", err)
	}
}

// A name this node does serve must get past the gate and on to zfs, which is
// where it then fails in a unit test because there is no pool. The assertion is
// only that the failure is NOT a *Rejected -- naming the exact zfs command
// would tie the test to whether zfs is installed on the machine running it.
func Test_Recv_authorizedNameReachesZfs(t *testing.T) {
	r := NewReceiver("zdap/databases", func(string) bool { return true }, nil)

	err := r.Recv(context.Background(), "zdap-postgres-app-base-2026-11-22T10.54.02", "peer", strings.NewReader(""), nil)
	if err == nil {
		t.Fatal("receive without a pool succeeded")
	}

	var rejected *Rejected
	if errors.As(err, &rejected) {
		t.Errorf("should have passed the gate, got %v", err)
	}
}

func Test_alreadyComplete_unknownDatasetIsNotComplete(t *testing.T) {
	r := NewReceiver("zdap/databases", func(string) bool { return true }, nil)

	complete, err := r.alreadyComplete(context.Background(), "zdap-postgres-nope-base-2026-11-22T10.54.02")
	if err != nil {
		t.Skipf("needs a working zfs binary: %v", err)
	}
	if complete {
		t.Error("an unknown dataset reported as complete")
	}
}

// fakeZfs stands in for the zfs commands a receive runs.
type fakeZfs struct {
	exists  bool   // whether `zfs list` finds the dataset
	token   string // what `zfs get receive_resume_token` prints
	recvErr string // when set, `zfs recv` fails printing this

	ran      []string        // the subcommands run, in order
	received strings.Builder // what `zfs recv` read from its stdin
}

func (f *fakeZfs) install(t *testing.T) {
	t.Helper()
	prev := zfsCommand
	zfsCommand = func(ctx context.Context, args ...string) *exec.Cmd {
		f.ran = append(f.ran, args[0])
		switch args[0] {
		case "list":
			if f.exists {
				return exec.CommandContext(ctx, "true")
			}
			return exec.CommandContext(ctx, "sh", "-c", `echo "cannot open: dataset does not exist" >&2; exit 1`)
		case "get":
			return exec.CommandContext(ctx, "echo", f.token)
		case "recv":
			if f.recvErr != "" {
				return exec.CommandContext(ctx, "sh", "-c", `cat >/dev/null; echo "$1" >&2; exit 1`, "sh", f.recvErr)
			}
			cmd := exec.CommandContext(ctx, "cat")
			cmd.Stdout = &f.received
			return cmd
		}
		t.Errorf("unexpected zfs call %q", args)
		return exec.CommandContext(ctx, "false")
	}
	t.Cleanup(func() { zfsCommand = prev })
}

// receive runs one Recv of testBase, a base of postgres-shop-v2, against f and returns the resources that
// were reported as received.
func receive(t *testing.T, f *fakeZfs) ([]string, error) {
	t.Helper()
	f.install(t)
	var got []string
	r := NewReceiver("zdap/databases", func(string) bool { return true },
		func(resource string) { got = append(got, resource) })
	err := r.Recv(context.Background(), testBase, "peer", strings.NewReader("stream"), nil)
	return got, err
}

// The clone pool only picks up a base when it runs, so a new base has to be
// reported or the pool keeps handing out clones of the old one for up to an
// hour.
func Test_Recv_reportsTheResourceOfANewBase(t *testing.T) {
	f := &fakeZfs{token: "-"}
	got, err := receive(t, f)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"postgres-shop-v2"}) {
		t.Errorf("reported %q, want the resource once", got)
	}
	if !slices.Contains(f.ran, "recv") {
		t.Errorf("zfs ran %q, want a recv", f.ran)
	}
}

// A complete base is not received again but is still reported: the push that
// delivered it may have failed after the data landed, before anything was told.
func Test_Recv_reportsABaseAlreadyHere(t *testing.T) {
	f := &fakeZfs{exists: true, token: "-"}
	got, err := receive(t, f)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"postgres-shop-v2"}) {
		t.Errorf("reported %q, want the resource once", got)
	}
	if slices.Contains(f.ran, "recv") {
		t.Errorf("zfs ran %q, want no recv for a base already here", f.ran)
	}
}

// A dataset holding a resume token is a partial receive: it has to be resumed,
// and it is only reported once that has finished.
func Test_Recv_resumesAPartialBase(t *testing.T) {
	f := &fakeZfs{exists: true, token: "1-abc-def"}
	got, err := receive(t, f)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.ran, "recv") {
		t.Errorf("zfs ran %q, want a recv to resume the partial base", f.ran)
	}
	if got := f.received.String(); got != "stream" {
		t.Errorf("zfs recv read %q, want the stream", got)
	}
	if !slices.Equal(got, []string{"postgres-shop-v2"}) {
		t.Errorf("reported %q, want the resource once", got)
	}
}

func Test_Recv_doesNotReportAFailedReceive(t *testing.T) {
	f := &fakeZfs{token: "-", recvErr: "cannot receive: out of space"}
	got, err := receive(t, f)
	if err == nil {
		t.Fatal("want an error when zfs recv fails")
	}
	if !strings.Contains(err.Error(), "out of space") {
		t.Errorf("error = %v, want what zfs printed", err)
	}
	if len(got) != 0 {
		t.Errorf("reported %q for a receive that failed", got)
	}
}

func Test_Recv_withoutACallback(t *testing.T) {
	(&fakeZfs{token: "-"}).install(t)
	r := NewReceiver("zdap/databases", func(string) bool { return true }, nil)
	if err := r.Recv(context.Background(), testBase, "peer", strings.NewReader("stream"), nil); err != nil {
		t.Fatal(err)
	}
}

type watched struct {
	reports []Progress
	notes   []string
}

func (w *watched) Report(p Progress) { w.reports = append(w.reports, p) }
func (w *watched) Note(format string, args ...any) {
	w.notes = append(w.notes, fmt.Sprintf(format, args...))
}

// A receive is a job on the receiving node, so it reports what has arrived and
// from whom.
func Test_Recv_reportsBytesReceived(t *testing.T) {
	(&fakeZfs{token: "-"}).install(t)
	r := NewReceiver("zdap/databases", func(string) bool { return true }, nil)
	w := &watched{}
	if err := r.Recv(context.Background(), testBase, "zdapd-1 (10.0.0.1)", strings.NewReader("stream"), w); err != nil {
		t.Fatal(err)
	}
	if len(w.reports) == 0 {
		t.Fatal("no progress reported")
	}
	last := w.reports[len(w.reports)-1]
	if last.Peer != "zdapd-1 (10.0.0.1)" || last.Dataset != testBase || last.Sent != int64(len("stream")) || last.Total != 0 {
		t.Errorf("last report %+v, want 6 bytes from zdapd-1 with no total", last)
	}
}

func Test_Recv_notesABaseAlreadyHere(t *testing.T) {
	(&fakeZfs{exists: true, token: "-"}).install(t)
	r := NewReceiver("zdap/databases", func(string) bool { return true }, nil)
	w := &watched{}
	if err := r.Recv(context.Background(), testBase, "peer", strings.NewReader("stream"), w); err != nil {
		t.Fatal(err)
	}
	if len(w.notes) != 1 || !strings.Contains(w.notes[0], "already here") {
		t.Errorf("notes %q, want one saying the base is already here", w.notes)
	}
}
