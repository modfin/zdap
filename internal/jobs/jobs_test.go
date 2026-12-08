package jobs

import (
	"context"
	"errors"
	"strings"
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
func finish(t *testing.T, r *Registry, err error) string {
	t.Helper()
	done := make(chan struct{})
	id := r.Start(Build, "res", ByAPI, func(context.Context) error {
		close(done)
		return err
	})
	<-done
	waitFor(t, func() bool {
		j, _ := r.Get(id)
		return j.State != "running"
	})
	return id
}

func Test_list_newestFirst(t *testing.T) {
	r := NewRegistry()
	for range 3 {
		finish(t, r, nil)
		time.Sleep(2 * time.Millisecond) // distinct Started timestamps
	}
	got := r.List("")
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
	r := NewRegistry()
	finish(t, r, nil)
	block := make(chan struct{})
	defer close(block)
	r.Start(Build, "res", ByAPI, func(context.Context) error {
		<-block
		return nil
	})

	waitFor(t, func() bool { return len(r.List("running")) == 1 })
	for state, want := range map[string]int{"done": 1, "": 2, "failed": 0} {
		if got := len(r.List(state)); got != want {
			t.Errorf("list(%q) has %d jobs, want %d", state, got, want)
		}
	}
}

// Finished jobs are pruned, so a daemon replicating nightly does not
// accumulate them for its whole lifetime.
func Test_prune_boundsFinishedJobs(t *testing.T) {
	r := NewRegistry()
	for range keepFinished + 25 {
		finish(t, r, nil)
	}
	if got := len(r.List("")); got > keepFinished+1 {
		t.Errorf("%d jobs kept, want at most %d: finished jobs must be bounded", got, keepFinished+1)
	}
}

// A running job must never be pruned, however many finish around it.
func Test_prune_keepsRunningJobs(t *testing.T) {
	r := NewRegistry()
	block := make(chan struct{})
	defer close(block)
	running := r.Start(Build, "res", ByAPI, func(context.Context) error {
		<-block
		return nil
	})
	for range keepFinished + 50 {
		finish(t, r, nil)
	}
	if _, ok := r.Get(running); !ok {
		t.Error("a running job was pruned")
	}
}

func Test_list_copiesProgress(t *testing.T) {
	r := NewRegistry()
	block := make(chan struct{})
	defer close(block)
	r.Start(Replicate, "res", ByAPI, func(ctx context.Context) error {
		FromContext(ctx).Report(replication.Progress{Peer: "10.0.0.1", Sent: 42})
		<-block
		return nil
	})
	waitFor(t, func() bool {
		l := r.List("running")
		return len(l) == 1 && len(l[0].Progress) == 1
	})

	// Mutating what we got back must not reach the registry.
	got := r.List("running")[0]
	got.Progress["10.0.0.1"] = replication.Progress{Sent: 999}
	if sent := r.List("running")[0].Progress["10.0.0.1"].Sent; sent != 42 {
		t.Errorf("registry reports Sent = %d, want 42", sent)
	}
}

// A cron build runs in the cron's own goroutine, so Run waits, and the job is
// still in the list afterwards with how it was started.
func Test_Run_registersAndWaits(t *testing.T) {
	r := NewRegistry()
	err := r.Run(context.Background(), Build, "postgres-trade", ByCron, func(ctx context.Context) error {
		if FromContext(ctx) == nil {
			t.Error("the work's context carries no job")
		}
		return errors.New("boom")
	})
	if err == nil || err.Error() != "boom" {
		t.Fatalf("Run returned %v, want the work's error", err)
	}
	l := r.List("")
	if len(l) != 1 {
		t.Fatalf("%d jobs, want 1", len(l))
	}
	j := l[0]
	if j.Kind != Build || j.Resource != "postgres-trade" || j.Trigger != ByCron || j.State != Failed || j.Error != "boom" || j.Finished == nil {
		t.Errorf("job = %+v", j)
	}
}

func Test_Stage_endsThePreviousAndTheJobEndsTheLast(t *testing.T) {
	r := NewRegistry()
	_ = r.Run(context.Background(), Build, "res", ByCron, func(ctx context.Context) error {
		j := FromContext(ctx)
		j.Stage("download")
		j.Stage("restore")
		return nil
	})
	st := r.List("")[0].Stages
	if len(st) != 2 || st[0].Name != "download" || st[1].Name != "restore" {
		t.Fatalf("stages = %+v", st)
	}
	for _, s := range st {
		if s.Finished == nil {
			t.Errorf("stage %s was not ended", s.Name)
		}
	}
	if !st[0].Finished.Equal(st[1].Started) {
		t.Error("a stage must end when the next one starts")
	}
}

// Without a job, code that reports on one must still run.
func Test_nilTracker(t *testing.T) {
	var j *Tracker
	j.Stage("x")
	j.SetDataset("x")
	j.Note("x")
	j.Report(replication.Progress{})
	out, errw, done := j.Script("/bin/true")
	_, _ = out.Write([]byte("x\n"))
	_, _ = errw.Write([]byte("x\n"))
	done()
	if FromContext(context.Background()) != nil {
		t.Error("an empty context has a job")
	}
}

func Test_Script_logsLinesPerStream(t *testing.T) {
	r := NewRegistry()
	var id string
	_ = r.Run(context.Background(), Build, "res", ByCron, func(ctx context.Context) error {
		j := FromContext(ctx)
		id = j.ID()
		out, errw, done := j.Script("/zdap/config/scripts/trade.creation.sh")
		_, _ = out.Write([]byte("restoring tab"))
		_, _ = out.Write([]byte("le a\nprogress 10%\rprogress 90%\r\n"))
		_, _ = errw.Write([]byte("warning: x\n"))
		_, _ = out.Write([]byte("no newline at end"))

		running, _ := r.Get(id)
		if running.Script != "trade.creation.sh" {
			t.Errorf("Script = %q while running", running.Script)
		}
		done()
		return nil
	})

	j, _ := r.Get(id)
	if j.Script != "" {
		t.Errorf("Script = %q after the script ended", j.Script)
	}
	if j.LastLine != "no newline at end" {
		t.Errorf("LastLine = %q", j.LastLine)
	}
	l, _ := r.Log(id, 0)
	var got []string
	for _, line := range l.Lines {
		got = append(got, line.Stream+":"+line.Text)
		if line.Script != "trade.creation.sh" {
			t.Errorf("line %q has script %q", line.Text, line.Script)
		}
	}
	want := []string{"stdout:restoring table a", "stdout:progress 90%", "stderr:warning: x", "stdout:no newline at end"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("log = %q, want %q", got, want)
	}
	if l.Total != 4 || j.LogLines != 4 {
		t.Errorf("Total = %d, LogLines = %d, want 4", l.Total, j.LogLines)
	}
	if after, _ := r.Log(id, 3); len(after.Lines) != 1 || after.Lines[0].Seq != 4 {
		t.Errorf("Log(after 3) = %+v", after.Lines)
	}
}

// A verbose restore keeps its first and last lines; the middle is dropped and
// counted.
func Test_log_keepsHeadAndTail(t *testing.T) {
	b := newLogBuffer()
	n := headLines + tailLines + 500
	for i := 1; i <= n; i++ {
		b.add(time.Now(), StreamStdout, "s", strings.Repeat("x", maxLine+10))
	}
	l := b.since(0)
	if len(l.Lines) != headLines+tailLines || l.Dropped != 500 || l.Total != n {
		t.Fatalf("lines %d, dropped %d, total %d", len(l.Lines), l.Dropped, l.Total)
	}
	if l.Lines[headLines-1].Seq != headLines || l.Lines[headLines].Seq != headLines+501 || l.Lines[len(l.Lines)-1].Seq != n {
		t.Error("head and tail are not the first and last lines")
	}
	if len(l.Lines[0].Text) > maxLine+len(" …") {
		t.Errorf("line of %d bytes kept", len(l.Lines[0].Text))
	}
}

// A failed restore's reason is its last error on stderr, not its last line,
// which here is the timing that `time` prints after the error.
func Test_Script_keepsTheLastStderrError(t *testing.T) {
	r := NewRegistry()
	var id string
	_ = r.Run(context.Background(), Build, "res", ByCron, func(ctx context.Context) error {
		j := FromContext(ctx)
		id = j.ID()
		out, errw, done := j.Script("x.creation.sh")
		_, _ = out.Write([]byte("an error on stdout is not it\n"))
		_, _ = errw.Write([]byte("pg_restore: error: first\n"))
		_, _ = errw.Write([]byte("ERROR:  role \"filedup\" does not exist\n"))
		_, _ = out.Write([]byte("CREATE TABLE\n"))
		_, _ = errw.Write([]byte("\nreal\t0m0,070s\n"))
		done()
		return errors.New("exit status 3")
	})
	j, _ := r.Get(id)
	if j.ErrorLine != `ERROR:  role "filedup" does not exist` || j.ErrorSeq != 3 {
		t.Errorf("ErrorLine = %q at %d", j.ErrorLine, j.ErrorSeq)
	}
	if j.LastLine != "real\t0m0,070s" {
		t.Errorf("LastLine = %q", j.LastLine)
	}
}
