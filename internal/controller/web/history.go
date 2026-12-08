package web

import (
	"sort"
	"time"

	"github.com/modfin/zdap/internal/controller/fleet"
	"github.com/modfin/zdap/internal/controller/store"
	"github.com/modfin/zdap/internal/jobs"
)

// resourceJobLimit is how many of a resource's jobs its page goes through for
// its history: builds, sends and receives across the fleet.
const resourceJobLimit = 200

// buildRow is one build of a resource: how long each of its stages took.
type buildRow struct {
	Instance store.Instance
	Job      fleet.Job
	// Stages holds each stage's duration by name; an open stage counts up
	// to now.
	Stages map[string]time.Duration
	// Waited is the time spent queued: for the download slot and for the
	// node's restore lock.
	Waited time.Duration
	Total  time.Duration
}

// transferRow is one base going from one instance to another, as either end
// recorded it. A send between two instances that both report jobs shows
// twice: once as sent, once as received.
type transferRow struct {
	Instance store.Instance // where the job ran
	Job      fleet.Job
	From, To string
	Received bool
	Sent     int64
	Total    int64 // the sender's estimate; 0 on the receiving side
	Rate     int64
	Took     time.Duration
}

// buildStages are the stages a build row shows a column for, in order.
var buildStages = []string{"download", "image", "restore", "snapshot", "send"}

// resourceHistory sorts a resource's jobs into builds and transfers, newest
// first. live are the jobs the instances report now, which include running
// ones and finished ones the controller has not stored yet.
func resourceHistory(resource string, stored []store.InstanceJob, snaps []*fleet.Snapshot, insts map[int64]store.Instance, now time.Time) ([]buildRow, []transferRow) {
	type key struct {
		inst int64
		id   string
	}
	seen := map[key]bool{}
	type ij struct {
		inst store.Instance
		job  fleet.Job
	}
	var all []ij
	for _, sn := range snaps {
		for _, j := range sn.Jobs {
			if j.Resource == resource {
				seen[key{sn.Instance.ID, j.ID}] = true
				all = append(all, ij{sn.Instance, j})
			}
		}
	}
	for _, s := range stored {
		if s.Resource == resource && !seen[key{s.InstanceID, s.ID}] {
			inst, ok := insts[s.InstanceID]
			if !ok {
				inst = store.Instance{ID: s.InstanceID, Name: "?"}
			}
			all = append(all, ij{inst, s.Job})
		}
	}
	sort.SliceStable(all, func(a, b int) bool { return all[a].job.Started.After(all[b].job.Started) })

	var builds []buildRow
	var transfers []transferRow
	for _, x := range all {
		j := x.job
		end := now
		if j.Finished != nil {
			end = *j.Finished
		}
		if j.Kind == jobs.Build {
			r := buildRow{Instance: x.inst, Job: j, Stages: map[string]time.Duration{}, Total: end.Sub(j.Started)}
			for _, st := range j.Stages {
				stEnd := end
				if st.Finished != nil {
					stEnd = *st.Finished
				}
				d := stEnd.Sub(st.Started)
				if st.Name == "wait_download" || st.Name == "wait_restore" {
					r.Waited += d
				} else {
					r.Stages[st.Name] += d
				}
			}
			builds = append(builds, r)
		}
		took := end.Sub(j.Started)
		if j.Kind == jobs.Build {
			took = stageTime(j, "send", end)
		}
		peers := make([]string, 0, len(j.Progress))
		for p := range j.Progress {
			peers = append(peers, p)
		}
		sort.Strings(peers)
		for _, peer := range peers {
			p := j.Progress[peer]
			t := transferRow{Instance: x.inst, Job: j, Sent: p.Sent, Total: p.Total, Rate: p.Rate, Took: took}
			if j.Kind == jobs.Receive {
				t.From, t.To, t.Received = peer, x.inst.Name, true
			} else {
				t.From, t.To = x.inst.Name, peer
			}
			transfers = append(transfers, t)
		}
	}
	return builds, transfers
}

// stageTime is how long a job's named stage took, 0 if it had none.
func stageTime(j fleet.Job, name string, end time.Time) time.Duration {
	var d time.Duration
	for _, st := range j.Stages {
		if st.Name != name {
			continue
		}
		stEnd := end
		if st.Finished != nil {
			stEnd = *st.Finished
		}
		d += stEnd.Sub(st.Started)
	}
	return d
}
