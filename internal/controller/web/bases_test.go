package web

import (
	"strings"
	"testing"
	"time"

	"github.com/modfin/zdap"
	"github.com/modfin/zdap/internal/controller/fleet"
	"github.com/modfin/zdap/internal/controller/store"
	"github.com/modfin/zdap/internal/jobs"
)

func node(id int64, name, addr string, up bool, res ...zdap.PublicResource) *fleet.Snapshot {
	sn := &fleet.Snapshot{Instance: store.Instance{ID: id, Name: name, APIAddr: addr}, Resources: res}
	if up {
		sn.Status = &zdap.ServerStatus{}
	} else {
		sn.StatusErr = "connection refused"
	}
	return sn
}

func snaps(name string, at ...time.Time) zdap.PublicResource {
	r := zdap.PublicResource{Name: name}
	for _, t := range at {
		r.Snaps = append(r.Snaps, zdap.PublicSnap{Name: "zdap-" + name + "-base-" + t.UTC().Format("2006-01-02T15.04.05"), Resource: name, CreatedAt: t})
	}
	return r
}

func Test_attachCommand_namesTheBaseInUTC(t *testing.T) {
	at := time.Date(2026, 12, 23, 12, 31, 20, 0, time.FixedZone("CET", 3600))
	got := attachCommand("10.100.0.70:43210", "postgres-boris", at)
	if want := "zdap attach @10.100.0.70:43210 postgres-boris 2026-12-23T11:31:20Z"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func Test_fleetBases_groupsEachBaseWithTheNodesThatHaveIt(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	newer, older := now.Add(-2*time.Hour), now.Add(-50*time.Hour)
	all := []*fleet.Snapshot{
		node(1, "bro00", "10.0.0.70:43210", true, snaps("postgres-boris", older, newer)),
		node(2, "bro01", "10.0.0.71:43210", false, snaps("postgres-boris", newer)),
		node(3, "bro02", "10.0.0.72:43210", true, snaps("postgres-trade")),
	}
	got := fleetBases(all, nil, now)
	if len(got) != 2 || got[0].Resource != "postgres-boris" || got[1].Resource != "postgres-trade" {
		t.Fatalf("resources: %+v", got)
	}
	boris := got[0]
	if boris.Nodes != 2 || len(boris.Bases) != 2 {
		t.Fatalf("boris: %d nodes, %d bases", boris.Nodes, len(boris.Bases))
	}
	if b := boris.Bases[0]; !b.Created.Equal(newer) || len(b.Nodes) != 2 || b.Nodes[1].Up {
		t.Errorf("newest base: %+v", b)
	}
	if b := boris.Bases[1]; !b.Created.Equal(older) || len(b.Nodes) != 1 || b.Nodes[0].Instance.Name != "bro00" {
		t.Errorf("older base: %+v", b)
	}
	if d := boris.Default(); d == nil || d.Instance.Name != "bro00" || d.Command != attachCommand("10.0.0.70:43210", "postgres-boris", newer) {
		t.Errorf("default: %+v", d)
	}
	if boris.Health() != "ok" {
		t.Errorf("boris health %q", boris.Health())
	}
	if trade := got[1]; trade.Health() != "none" || trade.Default() != nil {
		t.Errorf("trade: %q %+v", trade.Health(), trade.Default())
	}
}

func Test_fleetBases_isAsFreshAsItsBestNode(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	all := []*fleet.Snapshot{
		node(1, "a", "a:1", true, snaps("r", now.Add(-72*time.Hour))),
		node(2, "b", "b:1", true, snaps("r", now.Add(-3*time.Hour))),
	}
	if h := fleetBases(all, nil, now)[0].Health(); h != "ok" {
		t.Errorf("health %q, want ok: b's base is fresh", h)
	}
	all[1].Resources = []zdap.PublicResource{snaps("r", now.Add(-40*time.Hour))}
	if h := fleetBases(all, nil, now)[0].Health(); h != "stale" {
		t.Errorf("health %q, want stale", h)
	}
}

func Test_fleetBases_flagsOnlyAFailureNewerThanTheBase(t *testing.T) {
	now := time.Now()
	base := now.Add(-5 * time.Hour)
	sn := node(1, "a", "a:1", true, snaps("r", base))
	failed := fleet.Job{ID: "f", Kind: jobs.Build, Resource: "r", State: jobs.Failed, Started: now.Add(-time.Hour), Error: "exit status 1"}
	building := fleet.Job{ID: "b", Kind: jobs.Build, Resource: "r", State: jobs.Running, Started: now.Add(-time.Minute)}
	sn.Jobs = []fleet.Job{failed, building}
	r := fleetBases([]*fleet.Snapshot{sn}, nil, now)[0]
	if r.Failed == nil || r.Failed.Job.ID != "f" || len(r.Building) != 1 {
		t.Fatalf("failed %+v, building %+v", r.Failed, r.Building)
	}

	// A failure before the newest base was made no longer matters.
	sn.Jobs[0].Started = base.Add(-time.Hour)
	if r := fleetBases([]*fleet.Snapshot{sn}, nil, now)[0]; r.Failed != nil {
		t.Errorf("old failure flagged: %+v", r.Failed)
	}
	// Nor does one followed by a build that worked.
	sn.Jobs = []fleet.Job{failed, {ID: "ok", Kind: jobs.Build, Resource: "r", State: jobs.Done, Started: now.Add(-30 * time.Minute)}}
	if r := fleetBases([]*fleet.Snapshot{sn}, nil, now)[0]; r.Failed != nil {
		t.Errorf("failure before a good build flagged: %+v", r.Failed)
	}
}

func Test_bases_page(t *testing.T) {
	now := time.Now()
	up := node(1, "bro00", "10.0.0.70:43210", true, snaps("postgres-boris", now.Add(-2*time.Hour)))
	up.Jobs = []fleet.Job{running()}
	down := node(2, "bro01", "10.0.0.71:43210", false, snaps("postgres-boris", now.Add(-2*time.Hour)))
	all := []*fleet.Snapshot{up, down}
	v := basesView{Resources: fleetBases(all, nil, now), Down: []store.Instance{down.Instance}}
	out := render(t, "bases", "layout", v)
	cmd := attachCommand("10.0.0.70:43210", "postgres-boris", now.Add(-2*time.Hour))
	wantIn(t, out, `value="`+cmd+`"`, `data-cmd="`+cmd+`"`, `class="node down"`, "Not answering", "/instances/2",
		`<span class="health ok">ok</span>`, "zdap-postgres-boris-base-", "/resources/postgres-boris",
		`<span class="state running">building</span> on bro00`, "postgres-trade", "bases.js?v="+assetVersion)

	empty := render(t, "bases", "layout", basesView{})
	wantIn(t, empty, "No instance has reported any resource yet.")
}

func Test_fleetBases_countsClonesPerBaseFromTheStatus(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	newer, older := now.Add(-2*time.Hour), now.Add(-50*time.Hour)
	bro00 := node(1, "bro00", "10.0.0.70:43210", true, snaps("postgres-boris", older, newer))
	bro00.Status.ResourceDetails = map[string]zdap.ServerResourceDetails{
		"postgres-boris": {Name: "postgres-boris", SnapClones: map[time.Time]int{older: 4}},
	}
	got := fleetBases([]*fleet.Snapshot{bro00}, nil, now)
	if len(got) != 1 || len(got[0].Bases) != 2 {
		t.Fatalf("bases: %+v", got)
	}
	if n := got[0].Bases[0].Nodes[0].Clones; n != 0 {
		t.Errorf("newest base has %d clones, want 0", n)
	}
	if n := got[0].Bases[1].Nodes[0].Clones; n != 4 {
		t.Errorf("older base has %d clones, want 4", n)
	}
}

func Test_instance_resourcesByNameAndSortable(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	sn := node(1, "bro00", "10.0.0.70:43210", true,
		snaps("postgres-trade", now.Add(-50*time.Hour)), snaps("postgres-boris", now.Add(-time.Hour)), snaps("postgres-jamboree"))
	rows := resourceRows(sn)
	if len(rows) != 3 || rows[0].Resource != "postgres-boris" || rows[1].Resource != "postgres-jamboree" || rows[2].Resource != "postgres-trade" {
		t.Fatalf("rows: %+v", rows)
	}
	out := render(t, "instance", "live", instanceView{Snapshot: sn, Rows: rows})
	wantIn(t, out, `data-sortable="instance-resources" data-sort-default="0"`, `<th class="num" data-sort="num">Clones</th>`,
		`data-v="`+itoa(now.Add(-time.Hour).Unix())+`"`, `data-v="-`+itoa(now.Add(-time.Hour).Unix())+`"`)
	if b, j := strings.Index(out, "postgres-boris"), strings.Index(out, "postgres-jamboree"); b < 0 || j < b {
		t.Errorf("boris should come before jamboree")
	}
}
