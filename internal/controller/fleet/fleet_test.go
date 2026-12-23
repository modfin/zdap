package fleet

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/modfin/zdap"
)

// statusFromZdapd round-trips a status through JSON, as the poller gets it.
func statusFromZdapd(t *testing.T, s zdap.ServerStatus) *zdap.ServerStatus {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var out zdap.ServerStatus
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return &out
}

func Test_Bases_countsEveryOwnersClonesFromTheStatus(t *testing.T) {
	older := time.Date(2026, 12, 22, 1, 20, 0, 0, time.UTC)
	newer := older.Add(24 * time.Hour)
	sn := &Snapshot{
		// The listed resources only carry the controller's own clones: none.
		Resources: []zdap.PublicResource{{Name: "postgres-boris", Snaps: []zdap.PublicSnap{{CreatedAt: older}, {CreatedAt: newer}}}},
		Status: statusFromZdapd(t, zdap.ServerStatus{ResourceDetails: map[string]zdap.ServerResourceDetails{
			"postgres-boris": {Name: "postgres-boris", SnapClones: map[time.Time]int{older: 3, newer: 2}},
		}}),
	}
	b := sn.Base("postgres-boris")
	if b == nil || !b.ClonesKnown || b.Clones != 5 {
		t.Fatalf("base: %+v", b)
	}
	counts, ok := sn.SnapClones("postgres-boris")
	if !ok || counts[older.Unix()] != 3 || counts[newer.In(time.FixedZone("CET", 3600)).Unix()] != 2 {
		t.Errorf("per base: %v %v", counts, ok)
	}
}

func Test_Bases_clonesUnknownFromAnOlderZdapd(t *testing.T) {
	sn := &Snapshot{
		Resources: []zdap.PublicResource{{Name: "postgres-boris"}},
		Status: statusFromZdapd(t, zdap.ServerStatus{Clones: 70, ResourceDetails: map[string]zdap.ServerResourceDetails{
			"postgres-boris": {Name: "postgres-boris"},
		}}),
	}
	if b := sn.Base("postgres-boris"); b == nil || b.ClonesKnown {
		t.Errorf("base: %+v", b)
	}
	if _, ok := sn.SnapClones("postgres-boris"); ok {
		t.Error("an older zdapd reported clones per base")
	}
}

func Test_Bases_noClonesIsKnownZero(t *testing.T) {
	sn := &Snapshot{
		Resources: []zdap.PublicResource{{Name: "postgres-boris"}},
		Status: statusFromZdapd(t, zdap.ServerStatus{ResourceDetails: map[string]zdap.ServerResourceDetails{
			"postgres-boris": {Name: "postgres-boris", SnapClones: map[time.Time]int{}},
		}}),
	}
	if b := sn.Base("postgres-boris"); b == nil || !b.ClonesKnown || b.Clones != 0 {
		t.Errorf("base: %+v", b)
	}
}
