package zfs

import (
	"strings"
	"testing"
)

// A snapshot is found by rebuilding its name from its zdap:created_at, so the
// time a base is stamped with has to give back the base's own name.
func TestBaseTimeRoundTripsTheName(t *testing.T) {
	z := NewZFS("zdap/1/databases")
	for _, name := range []string{testBase, "zdap-postgres-shop-v2-base-2026-11-22T04.07.40"} {
		at, err := BaseTime(name)
		if err != nil {
			t.Fatalf("BaseTime(%q): %v", name, err)
		}
		resource := name[len("zdap-"):strings.LastIndex(name, "-base-")]
		if got := z.GetDatasetSnapNameAt(resource, at); got != name+"@snap" {
			t.Errorf("snapshot name from BaseTime(%q) = %q, want %q", name, got, name+"@snap")
		}
	}
	for _, name := range []string{testSnap, testClone, "scratch", ""} {
		if _, err := BaseTime(name); err == nil {
			t.Errorf("BaseTime(%q) succeeded, want an error", name)
		}
	}
}
