package web

import (
	"strings"
	"testing"
	"time"

	"github.com/modfin/zdap/internal/controller/fleet"
	"github.com/modfin/zdap/internal/controller/store"
	"github.com/modfin/zdap/internal/jobs"
	"github.com/modfin/zdap/internal/replication"
)

func at(base time.Time, s int) *time.Time { t := base.Add(time.Duration(s) * time.Second); return &t }

// A build as zdapd records it: queued, downloaded, waited for the lock,
// restored, snapshotted, sent.
func builtJob(id string, start time.Time) fleet.Job {
	return fleet.Job{
		ID: id, Kind: jobs.Build, Resource: "postgres-trade", Trigger: jobs.ByCron, State: jobs.Done,
		Started: start, Finished: at(start, 100), Dataset: "zdap-postgres-trade-base-x", Size: 3 << 30,
		Stages: []jobs.Stage{
			{Name: "wait_download", Started: start, Finished: at(start, 5)},
			{Name: "download", Started: *at(start, 5), Finished: at(start, 20)},
			{Name: "wait_restore", Started: *at(start, 20), Finished: at(start, 30)},
			{Name: "restore", Started: *at(start, 30), Finished: at(start, 80)},
			{Name: "snapshot", Started: *at(start, 80), Finished: at(start, 82)},
			{Name: "send", Started: *at(start, 82), Finished: at(start, 100)},
		},
		Progress: map[string]replication.Progress{"127.0.0.1:43223": {Peer: "127.0.0.1:43223", Sent: 1 << 30, Total: 1 << 30, Rate: 50 << 20}},
	}
}

func Test_resourceHistory(t *testing.T) {
	now := time.Now()
	t0 := now.Add(-time.Hour)
	in := map[int64]store.Instance{1: {ID: 1, Name: "zdapd-1"}, 4: {ID: 4, Name: "zdapd-4"}}

	old := builtJob("old", t0)
	recv := fleet.Job{ID: "recv", Kind: jobs.Receive, Resource: "postgres-trade", Trigger: jobs.ByPeer, State: jobs.Done,
		Started: *at(t0, 90), Finished: at(t0, 99), Dataset: "zdap-postgres-trade-base-x",
		Progress: map[string]replication.Progress{"zdapd-1 (127.0.0.1)": {Sent: 1 << 30, Rate: 60 << 20}}}
	other := builtJob("other", t0)
	other.Resource = "postgres-shop"
	stored := []store.InstanceJob{{InstanceID: 1, Job: old}, {InstanceID: 4, Job: recv}, {InstanceID: 1, Job: other}}

	// Running now, and the instance still reports the stored one too.
	live := builtJob("live", now.Add(-40*time.Second))
	live.State, live.Finished, live.Progress = jobs.Running, nil, nil
	live.Stages = live.Stages[:4]
	live.Stages[3].Finished = nil
	snaps := []*fleet.Snapshot{{Instance: in[1], Jobs: []fleet.Job{live, old}}}

	builds, transfers := resourceHistory("postgres-trade", stored, snaps, in, now)
	if len(builds) != 2 || builds[0].Job.ID != "live" || builds[1].Job.ID != "old" {
		t.Fatalf("builds %+v, want live then old, each once, no other resource", builds)
	}
	b := builds[1]
	if b.Waited != 15*time.Second || b.Stages["download"] != 15*time.Second || b.Stages["restore"] != 50*time.Second ||
		b.Stages["send"] != 18*time.Second || b.Total != 100*time.Second {
		t.Errorf("old build: waited %s, stages %v, total %s", b.Waited, b.Stages, b.Total)
	}
	if got := builds[0].Stages["restore"]; got != 10*time.Second {
		t.Errorf("an open stage counts to now: restore %s, want 10s", got)
	}

	if len(transfers) != 2 {
		t.Fatalf("transfers %+v, want the receive and the build's send", transfers)
	}
	r, s := transfers[0], transfers[1]
	if !r.Received || r.From != "zdapd-1 (127.0.0.1)" || r.To != "zdapd-4" || r.Took != 9*time.Second {
		t.Errorf("receive %+v", r)
	}
	if s.Received || s.From != "zdapd-1" || s.To != "127.0.0.1:43223" || s.Total != 1<<30 || s.Took != 18*time.Second {
		t.Errorf("send %+v: want zdapd-1 to the peer, timed by its send stage", s)
	}
}

func Test_resource_showsHistory(t *testing.T) {
	now := time.Now()
	in := map[int64]store.Instance{1: {ID: 1, Name: "zdapd-1"}}
	failed := builtJob("bad", now.Add(-2*time.Hour))
	failed.State, failed.Error, failed.Size = jobs.Failed, "exit status 3", 0
	builds, transfers := resourceHistory("postgres-trade", []store.InstanceJob{{InstanceID: 1, Job: builtJob("good", now.Add(-time.Hour))}, {InstanceID: 1, Job: failed}}, nil, in, now)
	out := render(t, "resource", "layout", resourceView{Resource: "postgres-trade", Builds: builds, Transfers: transfers, BuildStages: buildStages})
	wantIn(t, out, "<h2>Builds</h2>", `href="/instances/1/jobs/good"`, "3.0 GiB", "<b>1m 40s</b>", `title="exit status 3">failed<`,
		"<h2>Transfers</h2>", "127.0.0.1:43223", "of 1.0 GiB", "50.0 MiB/s")
	out = render(t, "resource", "layout", resourceView{Resource: "postgres-trade", BuildStages: buildStages, JobsErr: "boom"})
	wantIn(t, out, "No builds recorded.", "No sends or receives recorded.", "Could not read the history: boom")
	if strings.Contains(out, "<td class=\"num\"></td><td class=\"num\"></td><td class=\"num\"></td><td class=\"num\"></td><td class=\"num\"></td><td class=\"num sub\">") {
		t.Error("an empty history renders rows")
	}
}

func Test_since(t *testing.T) {
	for d, want := range map[time.Duration]string{0: "", 300 * time.Millisecond: "<1s", 9 * time.Second: "9s", 100 * time.Second: "1m 40s", 3*time.Hour + 5*time.Minute: "3h 05m"} {
		if got := since(d); got != want {
			t.Errorf("since(%s) = %q, want %q", d, got, want)
		}
	}
}
