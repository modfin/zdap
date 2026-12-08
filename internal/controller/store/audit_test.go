package store

import (
	"errors"
	"path/filepath"
	"testing"
)

func Test_audit_recordsAddAndRemoveWithWho(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "c.db"))
	ctx := t.Context()
	i, err := s.AddInstance(ctx, "dev@example.com", "zdapd-1", "127.0.0.1:43211", 43220)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Instance(ctx, i.ID)
	if err != nil || got.AddedBy != "dev@example.com" {
		t.Fatalf("instance %+v, %v: want added by dev@example.com", got, err)
	}
	// A refused add records nothing.
	if _, err := s.AddInstance(ctx, "dev@example.com", "again", "127.0.0.1:43211", 43220); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate add: %v", err)
	}
	if err := s.DeleteInstance(ctx, "ops@example.com", i.ID); err != nil {
		t.Fatal(err)
	}
	// Nor does removing one that is gone.
	if err := s.DeleteInstance(ctx, "ops@example.com", i.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	es, err := s.Audit(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 2 {
		t.Fatalf("%d entries, want 2: %+v", len(es), es)
	}
	want := "zdapd-1 (API 127.0.0.1:43211, replication port 43220)"
	if e := es[0]; e.User != "ops@example.com" || e.Action != ActionRemoveInstance || e.Detail != want {
		t.Errorf("newest %+v", e)
	}
	if e := es[1]; e.User != "dev@example.com" || e.Action != ActionAddInstance || e.Detail != want || e.At.IsZero() {
		t.Errorf("oldest %+v", e)
	}
}
