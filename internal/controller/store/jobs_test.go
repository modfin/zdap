package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/modfin/zdap/internal/jobs"
)

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func failedJob() (jobs.Job, jobs.Log) {
	start := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
	end := start.Add(5 * time.Second)
	j := jobs.Job{
		ID: "j1", Kind: jobs.Build, Resource: "postgres-jamboree", Trigger: jobs.ByAPI,
		State: jobs.Failed, Started: start, Finished: &end, Error: "exit status 3",
		Stages:    []jobs.Stage{{Name: "restore", Started: start, Finished: &end}},
		LastLine:  "sys\t0m0,011s",
		ErrorLine: `ERROR:  role "filedup" does not exist`, ErrorSeq: 2,
	}
	l := jobs.Log{Total: 3, Lines: []jobs.Line{
		{Seq: 1, Time: start, Stream: jobs.StreamStdout, Script: "c.sh", Text: "CREATE TABLE"},
		{Seq: 2, Time: start, Stream: jobs.StreamStderr, Script: "c.sh", Text: `ERROR:  role "filedup" does not exist`},
		{Seq: 3, Time: start, Stream: jobs.StreamStderr, Script: "c.sh", Text: "sys\t0m0,011s"},
	}}
	return j, l
}

func Test_SaveJob_roundTrip(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "c.db"))
	i, err := s.AddInstance(ctx, "someone@example.com", "zdapd-1", "127.0.0.1:43211", 43220)
	if err != nil {
		t.Fatal(err)
	}
	j, l := failedJob()
	if err := s.SaveJob(ctx, i.ID, j, l); err != nil {
		t.Fatal(err)
	}
	got, err := s.Job(ctx, i.ID, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if got.ErrorLine != j.ErrorLine || got.ErrorSeq != 2 || got.State != jobs.Failed || got.LogLines != 3 ||
		!got.Finished.Equal(*j.Finished) || len(got.Stages) != 1 {
		t.Errorf("stored job = %+v", got)
	}
	gl, err := s.JobLog(ctx, i.ID, "j1", 1)
	if err != nil || len(gl.Lines) != 2 || gl.Lines[0].Seq != 2 {
		t.Errorf("JobLog(after 1) = %+v, %v", gl, err)
	}
	if done, _ := s.StoredFinished(ctx, i.ID); !done["j1"] {
		t.Error("a stored finished job is not reported as stored")
	}
	if err := s.DeleteInstance(ctx, "someone@example.com", i.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.JobLog(ctx, i.ID, "j1", 0); err != ErrNotFound {
		t.Errorf("job survived its instance: %v", err)
	}
}

// Jobs stored before the error line was reported get it from their log.
func Test_migration3_backfillsErrorLine(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "c.db")
	all := migrations
	migrations = all[:2]
	s, err := Open(ctx, path)
	if err != nil {
		migrations = all
		t.Fatal(err)
	}
	j, l := failedJob()
	_, err = s.db.ExecContext(ctx, `INSERT INTO instances (name, api_addr, replication_port, created_at) VALUES ('a', 'h:1', 2, ?)`, ts(time.Now()))
	if err == nil {
		_, err = s.db.ExecContext(ctx, `INSERT INTO jobs (instance_id, job_id, kind, state, started) VALUES (1, 'j1', 'build', 'failed', ?)`, ts(j.Started))
	}
	for _, line := range l.Lines {
		if err == nil {
			_, err = s.db.ExecContext(ctx, `INSERT INTO job_log (instance_id, job_id, seq, t, stream, text) VALUES (1, 'j1', ?, ?, ?, ?)`, line.Seq, ts(line.Time), line.Stream, line.Text)
		}
	}
	s.Close()
	migrations = all
	if err != nil {
		t.Fatal(err)
	}

	got, err := open(t, path).Job(ctx, 1, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if got.ErrorLine != `ERROR:  role "filedup" does not exist` || got.ErrorSeq != 2 {
		t.Errorf("backfilled %q at %d", got.ErrorLine, got.ErrorSeq)
	}
}

func Test_ResourceJobs_acrossInstancesWithSize(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "c.db"))
	ctx := context.Background()
	a, _ := s.AddInstance(ctx, "dev@example.com", "zdapd-1", "127.0.0.1:43211", 43220)
	b, _ := s.AddInstance(ctx, "dev@example.com", "zdapd-2", "127.0.0.1:43212", 43221)
	older, log := failedJob()
	newer := older
	newer.ID, newer.State, newer.Error, newer.Size = "j2", jobs.Done, "", 10804248
	newer.Started = older.Started.Add(time.Second)
	other := older
	other.ID, other.Resource = "j3", "postgres-shop"
	for _, x := range []struct {
		inst int64
		j    jobs.Job
	}{{a.ID, older}, {b.ID, newer}, {a.ID, other}} {
		if err := s.SaveJob(ctx, x.inst, x.j, log); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ResourceJobs(ctx, "postgres-jamboree", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "j2" || got[0].InstanceID != b.ID || got[0].Size != 10804248 ||
		got[1].ID != "j1" || got[1].InstanceID != a.ID || got[1].Size != 0 {
		t.Errorf("got %+v, want j2 on zdapd-2 with its size, then j1 on zdapd-1", got)
	}
	if got, _ := s.ResourceJobs(ctx, "postgres-jamboree", 1); len(got) != 1 {
		t.Errorf("limit 1 gave %d", len(got))
	}
}

func Test_PruneJobs_logsFirstThenJobs(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "c.db"))
	ctx := context.Background()
	i, _ := s.AddInstance(ctx, "dev@example.com", "zdapd-1", "127.0.0.1:43211", 43220)
	now := time.Now()
	base, log := failedJob()
	save := func(id string, finishedDaysAgo int) {
		j := base
		j.ID = id
		j.Started = now.AddDate(0, 0, -finishedDaysAgo).Add(-time.Minute)
		if finishedDaysAgo >= 0 {
			f := now.AddDate(0, 0, -finishedDaysAgo)
			j.Finished = &f
		} else {
			j.State, j.Finished = jobs.Running, nil
		}
		if err := s.SaveJob(ctx, i.ID, j, log); err != nil {
			t.Fatal(err)
		}
	}
	save("ancient", 200)
	save("old", 100)
	save("recent", 10)
	save("running", -1)

	// Zero times keep everything.
	if p, err := s.PruneJobs(ctx, time.Time{}, time.Time{}); err != nil || p != (Pruned{}) {
		t.Fatalf("no-op prune: %+v, %v", p, err)
	}
	p, err := s.PruneJobs(ctx, now.AddDate(0, 0, -30), now.AddDate(0, 0, -150))
	if err != nil {
		t.Fatal(err)
	}
	if p.Jobs != 1 || p.Logs != 1 || p.LogLines != 3 {
		t.Errorf("pruned %+v, want ancient removed and old's 3 log lines", p)
	}
	if _, err := s.Job(ctx, i.ID, "ancient"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ancient: %v, want it gone", err)
	}
	var lines int
	_ = s.db.QueryRow(`SELECT count(*) FROM job_log WHERE job_id = 'ancient'`).Scan(&lines)
	if lines != 0 {
		t.Errorf("ancient left %d log lines", lines)
	}
	if j, err := s.Job(ctx, i.ID, "old"); err != nil || j.ErrorLine == "" || len(j.Stages) == 0 {
		t.Errorf("old: %+v, %v: the job stays with its summary", j, err)
	}
	if l, err := s.JobLog(ctx, i.ID, "old", 0); !errors.Is(err, ErrLogPruned) || l.Total != 3 || len(l.Lines) != 0 {
		t.Errorf("old log: %+v, %v: want pruned, its total kept", l, err)
	}
	for _, id := range []string{"recent", "running"} {
		if l, err := s.JobLog(ctx, i.ID, id, 0); err != nil || len(l.Lines) != 3 {
			t.Errorf("%s log: %d lines, %v: want it untouched", id, len(l.Lines), err)
		}
	}
	// Once done, a prune finds nothing more.
	if p, err := s.PruneJobs(ctx, now.AddDate(0, 0, -30), now.AddDate(0, 0, -150)); err != nil || p != (Pruned{}) {
		t.Errorf("second prune: %+v, %v", p, err)
	}
}
