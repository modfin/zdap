package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/modfin/zdap/internal/fileset"
)

func fset(path, content string) fileset.Set {
	return fileset.Set{Path: path, Resource: "r-" + path, Files: []fileset.File{{Path: path, Content: []byte(content), SHA256: content}}}
}

func Test_RecordConfig_versions(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "c.db"))
	i, _ := s.AddInstance(ctx, "someone@example.com", "zdapd-1", "127.0.0.1:43211", 43220)
	key := func(st fileset.Set) string { return "key-" + string(st.Files[0].Content) }
	t0 := time.Now()

	n, err := s.RecordConfig(ctx, i.ID, []fileset.Set{fset("a.resource.yml", "1"), fset("b.resource.yml", "1")}, key, t0)
	if err != nil || n != 2 {
		t.Fatalf("first read: %d changes, %v", n, err)
	}
	// Unchanged: no new versions.
	if n, _ := s.RecordConfig(ctx, i.ID, []fileset.Set{fset("a.resource.yml", "1"), fset("b.resource.yml", "1")}, key, t0.Add(time.Minute)); n != 0 {
		t.Errorf("unchanged read made %d changes", n)
	}
	// a changes, b disappears.
	if n, _ := s.RecordConfig(ctx, i.ID, []fileset.Set{fset("a.resource.yml", "2")}, key, t0.Add(2*time.Minute)); n != 2 {
		t.Errorf("changed read made %d changes, want 2", n)
	}
	cur, err := s.CurrentConfigs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(cur) != 1 || cur[0].Path != "a.resource.yml" || cur[0].BaseKey != "key-2" || string(cur[0].Set.Files[0].Content) != "2" {
		t.Fatalf("current = %+v", cur)
	}
	prev, err := s.PreviousConfig(ctx, cur[0])
	if err != nil || string(prev.Set.Files[0].Content) != "1" || !prev.LastSeen.Equal(t0.Add(time.Minute).UTC()) {
		t.Errorf("previous = %+v, %v", prev, err)
	}
	h, _ := s.ConfigHistory(ctx, "r-b.resource.yml", 10)
	if len(h) != 1 || h[0].Removed == nil {
		t.Errorf("b's history = %+v", h)
	}
	// b comes back.
	if n, _ := s.RecordConfig(ctx, i.ID, []fileset.Set{fset("a.resource.yml", "2"), fset("b.resource.yml", "1")}, key, t0.Add(3*time.Minute)); n != 1 {
		t.Errorf("returning set made %d changes, want 1", n)
	}
	if cur, _ := s.CurrentConfigs(ctx); len(cur) != 2 {
		t.Errorf("%d current sets, want 2", len(cur))
	}
}
