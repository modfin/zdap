package core

import (
	"slices"
	"testing"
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
