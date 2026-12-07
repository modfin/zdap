package core

import (
	"slices"
	"testing"

	"github.com/modfin/zdap/internal"
	"github.com/modfin/zdap/internal/clonepool"
)

func Test_loadResources(t *testing.T) {
	rs, err := loadResources("./testdata/resources")
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 1 {
		t.Fatalf("loaded %d resources, want 1", len(rs))
	}
	r := rs[0]
	if r.Name != "postgres-dbname" {
		t.Errorf("Name = %q, want postgres-dbname", r.Name)
	}
	if r.ClonePool.MinClones != 8 || r.ClonePool.MaxClones != 16 {
		t.Errorf("clone pool = %d..%d, want 8..16", r.ClonePool.MinClones, r.ClonePool.MaxClones)
	}
	if want := []string{"/srv/zdap/dumps:/dumps:ro", "/srv/zdap/scratch:/scratch"}; !slices.Equal(r.RestoreParams.Binds, want) {
		t.Errorf("Binds = %q, want %q", r.RestoreParams.Binds, want)
	}
}

func Test_latestBaseOf(t *testing.T) {
	bases := []string{
		"zdap-postgres-shop-base-2026-11-20T04.00.00",
		"zdap-postgres-shop-base-2026-11-22T04.00.00",
		"zdap-postgres-shop-base-2026-11-21T04.00.00",
		// Another resource whose name starts with this one's, and newer.
		"zdap-postgres-shop-v2-base-2026-11-23T04.00.00",
		// A dot is a literal in a resource name, not any character.
		"zdap-postgres-shopxv2-base-2026-11-24T04.00.00",
		"zdap-postgres-shop.v2-base-2026-11-19T04.00.00",
	}
	for _, tc := range []struct{ resource, want string }{
		{"postgres-shop", "zdap-postgres-shop-base-2026-11-22T04.00.00"},
		{"postgres-shop-v2", "zdap-postgres-shop-v2-base-2026-11-23T04.00.00"},
		{"postgres-shop.v2", "zdap-postgres-shop.v2-base-2026-11-19T04.00.00"},
	} {
		got, err := latestBaseOf(bases, tc.resource)
		if err != nil {
			t.Errorf("%s: %v", tc.resource, err)
			continue
		}
		if got != tc.want {
			t.Errorf("latest base of %s = %s, want %s", tc.resource, got, tc.want)
		}
	}

	if _, err := latestBaseOf(bases, "postgres-other"); err == nil {
		t.Error("want an error for a resource with no bases")
	}
}

func TestTriggerClonePoolReportsWhetherThereIsAPool(t *testing.T) {
	c := &Core{clonePools: map[string]*clonepool.ClonePool{
		"postgres-shop": clonepool.NewClonePool(internal.Resource{Name: "postgres-shop"}, nil),
	}}
	if !c.TriggerClonePool("postgres-shop") {
		t.Error("TriggerClonePool = false for a resource with a pool")
	}
	if c.TriggerClonePool("postgres-app") {
		t.Error("TriggerClonePool = true for a resource without a pool")
	}
}
