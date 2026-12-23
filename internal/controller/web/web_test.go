package web

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/modfin/zdap"
	"github.com/modfin/zdap/internal/controller/fleet"
	"github.com/modfin/zdap/internal/controller/store"
	"github.com/modfin/zdap/internal/jobs"
	"github.com/modfin/zdap/internal/replication"
)

// Templates only fail when they run, so every page and partial is rendered
// here with the data that exercises its branches.

func running() fleet.Job {
	now := time.Now()
	return fleet.Job{
		ID: "0123456789abcdef", Kind: jobs.Build, Resource: "postgres-trade", Trigger: jobs.ByCron,
		State: jobs.Running, Started: now.Add(-90 * time.Second),
		Stages:   []jobs.Stage{{Name: "download", Started: now.Add(-90 * time.Second), Finished: &now}, {Name: "restore", Started: now}},
		Script:   "postgres-trade.creation.sh",
		LastLine: "pg_restore: processing item 3813",
		Progress: map[string]replication.Progress{"10.0.0.2": {Peer: "10.0.0.2", Sent: 50, Total: 100}},
	}
}

func snapshot() *fleet.Snapshot {
	now := time.Now()
	return &fleet.Snapshot{
		Instance: store.Instance{ID: 7, Name: "zdapd-1", APIAddr: "127.0.0.1:43211", ReplicationPort: 43220, Mode: store.ModeMonitoring},
		Polled:   now, Seen: now,
		Status:    &zdap.ServerStatus{TotalDisk: 100, UsedDisk: 40, FreeDisk: 60, TotalMem: 10, UsedMem: 5},
		Resources: []zdap.PublicResource{{Name: "postgres-trade"}},
		Jobs:      []fleet.Job{running()},
	}
}

func render(t *testing.T, page, name string, data any) string {
	t.Helper()
	s, err := New(nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := s.pages[page].ExecuteTemplate(&buf, name, data); err != nil {
		t.Fatalf("%s/%s: %v", page, name, err)
	}
	return buf.String()
}

func wantIn(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q", w)
		}
	}
}

func Test_overview_showsWhatRunningJobsAreDoing(t *testing.T) {
	out := render(t, "overview", "layout", overviewData{Snaps: []*fleet.Snapshot{snapshot()}})
	wantIn(t, out, "/instances/7/jobs/0123456789abcdef", "postgres-trade", ">restore<",
		"postgres-trade.creation.sh: pg_restore: processing item 3813", "app.css?v="+assetVersion)
}

func Test_instance_listsJobs(t *testing.T) {
	done := running()
	done.ID, done.State, done.Script, done.Error = "feedface", jobs.Failed, "", "exit status 1"
	done.ErrorLine = "pg_restore: error: could not execute query"
	f := time.Now()
	done.Finished = &f
	out := render(t, "instance", "layout", instanceView{Snapshot: snapshot(), History: []fleet.Job{running(), done}})
	wantIn(t, out, "/instances/7/jobs/feedface", "exit status 1", `<span class="bad mono" title="pg_restore: error: could not execute query">`, "<b>postgres-trade.creation.sh</b>", "width:50%")
}

func Test_job_pageAndPartials(t *testing.T) {
	v := jobView{
		Instance: snapshot().Instance, Job: running(), Live: true,
		Log: jobs.Log{Total: 2500, Dropped: 300, Lines: []jobs.Line{
			{Seq: 1, Stream: jobs.StreamZdapd, Text: "Retrieving data"},
			{Seq: 200, Stream: jobs.StreamStdout, Script: "x.sh", Text: "<b>not html</b>"},
			{Seq: 501, Stream: jobs.StreamStderr, Script: "x.sh", Text: "after the gap"},
		}},
	}
	out := render(t, "job", "layout", v)
	wantIn(t, out, `hx-get="/partials/instances/7/jobs/0123456789abcdef/log"`, "300 lines dropped",
		"&lt;b&gt;not html&lt;/b&gt;", `class="stage open"`, "10.0.0.2")
	if strings.Index(out, "300 lines dropped") > strings.Index(out, "after the gap") {
		t.Error("the gap marker must come before the first line after it")
	}

	f := time.Now()
	v.Job.State, v.Job.Finished = jobs.Done, &f
	if out := render(t, "job", "layout", v); strings.Contains(out, "hx-trigger") {
		t.Error("a finished job's page still polls")
	}
	render(t, "job", "info", v)

	v.Job.State, v.Job.Error = jobs.Failed, "exit status 3"
	v.Job.ErrorLine, v.Job.ErrorSeq = `ERROR:  role "filedup" does not exist`, 200
	out = render(t, "job", "layout", v)
	wantIn(t, out, `<div class="mono errline">ERROR:  role &#34;filedup&#34; does not exist</div>`,
		`href="#l200"`, `id="l200" class="stdout hit"`, "exit status 3")
	if strings.Contains(out, `id="l1" class="zdapd hit"`) {
		t.Error("a line that is not the error is highlighted")
	}
	render(t, "job", "log", jobView{LogErr: "boom"})

	// Done, but with an error on stderr: flagged as a warning, not a failure.
	v.Job.State, v.Job.Error = jobs.Done, ""
	out = render(t, "job", "layout", v)
	wantIn(t, out, `<div class="warning">`, `href="#l200"`, `id="l200" class="stdout warnhit"`)
	if strings.Contains(out, `class="error"`) || strings.Contains(out, " hit\"") {
		t.Error("a job that finished is shown as failed")
	}
	v.Job.ErrorLine, v.Job.ErrorSeq = "", 0
	if out := render(t, "job", "layout", v); strings.Contains(out, "warning") || strings.Contains(out, "warnhit") {
		t.Error("a clean job is flagged")
	}
}

func Test_instance_flagsDoneJobsWithErrors(t *testing.T) {
	f := time.Now()
	dirty := running()
	dirty.ID, dirty.State, dirty.Script, dirty.Finished = "d1", jobs.Done, "", &f
	dirty.ErrorLine = "pg_restore: warning: errors ignored on restore: 2"
	clean := dirty
	clean.ID, clean.ErrorLine = "c1", ""
	out := render(t, "instance", "live", instanceView{Snapshot: snapshot(), History: []fleet.Job{dirty, clean}})
	if n := strings.Count(out, ">with errors<"); n != 1 {
		t.Errorf("%d jobs flagged, want 1", n)
	}
	wantIn(t, out, `<span class="warn mono" title="pg_restore: warning: errors ignored on restore: 2">`)
}

func receiving() fleet.Job {
	j := running()
	j.ID, j.Kind, j.Trigger, j.Script, j.LastLine = "r1", jobs.Receive, jobs.ByPeer, "", ""
	j.Stages = []jobs.Stage{{Name: "receive", Started: time.Now()}}
	j.Progress = map[string]replication.Progress{"zdapd-2 (10.0.0.2)": {Peer: "zdapd-2 (10.0.0.2)", Sent: 3 << 30, Rate: 200 << 20}}
	return j
}

// An instance taking in a base is busy: the overview says with what, and how
// far it has got.
func Test_overview_showsTransfers(t *testing.T) {
	sn := snapshot()
	sn.Jobs = []fleet.Job{receiving(), running()}
	out := render(t, "overview", "rows", overviewData{Snaps: []*fleet.Snapshot{sn}})
	wantIn(t, out, "/instances/7/jobs/r1", ">receive<", "← zdapd-2 (10.0.0.2) · 3.0 GiB received · 200.0 MiB/s", "→ 10.0.0.2 · 50 B of 100 B")
}

func Test_job_receive(t *testing.T) {
	v := jobView{Instance: snapshot().Instance, Job: receiving(), Live: true}
	out := render(t, "job", "info", v)
	wantIn(t, out, "<h2>Received from</h2>", "<th>Received</th>", "zdapd-2 (10.0.0.2)", "the sender has the estimate")
	out = render(t, "instance", "live", instanceView{Snapshot: snapshot(), History: []fleet.Job{receiving()}})
	wantIn(t, out, "receive from zdapd-2 (10.0.0.2)")
}

func Test_job_prunedLog(t *testing.T) {
	f := time.Now()
	j := running()
	j.State, j.Finished = jobs.Done, &f
	out := render(t, "job", "layout", jobView{Instance: snapshot().Instance, Job: j, Log: jobs.Log{Total: 2500}, LogPruned: true})
	wantIn(t, out, "This job's log (2500 lines) was removed by the controller's log retention.")
	if strings.Contains(out, "Could not read the log") {
		t.Error("a pruned log is shown as an error")
	}
}

func Test_overview_namesTheMostOutdatedBase(t *testing.T) {
	sn := snapshot()
	now := time.Now()
	sn.Resources = []zdap.PublicResource{
		{Name: "postgres-trade", Snaps: []zdap.PublicSnap{{CreatedAt: now.Add(-50 * time.Hour)}}},
	}
	d := overviewData{Snaps: []*fleet.Snapshot{sn}, Due: map[int64]*due{7: {Base: sn.Bases()[0], Scheduled: true, Late: 26 * time.Hour}}}
	out := render(t, "overview", "rows", d)
	wantIn(t, out, `<a href="/resources/postgres-trade" title="postgres-trade across the fleet"><span class="warn">2d 2h old</span><div class="sub">postgres-trade</div>`,
		`<span class="warn">overdue 26h 0m</span>`)

	d.Due[7] = &due{Base: sn.Bases()[0], Late: -3 * time.Hour}
	wantIn(t, render(t, "overview", "rows", d), `<span class="">2d 2h old</span>`, "due in 3h 0m", "(no schedule)")

	delete(d.Due, 7)
	wantIn(t, render(t, "overview", "rows", d), "no bases")
}

func Test_timeTag_showsUTC(t *testing.T) {
	at := time.Date(2026, 12, 23, 11, 43, 55, 0, time.FixedZone("CET", 3600))
	if got, want := string(timeTag(at, "")), `<time datetime="2026-12-23T10:43:55Z" title="2026-12-23 10:43:55 UTC">2026-12-23 10:43:55</time>`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	if got, want := string(timeTag(at, "clock")), `<time datetime="2026-12-23T10:43:55Z" data-fmt="clock" title="2026-12-23 10:43:55 UTC">10:43:55</time>`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	if timeTag(time.Time{}, "") != "" {
		t.Error("a zero time shows as nothing")
	}
	out := render(t, "audit", "layout", auditView{Entries: []store.AuditEntry{{At: at, User: "u", Action: "a"}}})
	wantIn(t, out, `<time datetime="2026-12-23T10:43:55Z"`, "time.js?v="+assetVersion, "data-tz-toggle")
}
