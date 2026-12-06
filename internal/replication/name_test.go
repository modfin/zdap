package replication

import (
	"testing"
)

func Test_ParseBaseName(t *testing.T) {
	for _, tc := range []struct {
		in       string
		resource string
		ok       bool
	}{
		{"zdap-postgres-app-base-2026-11-22T10.54.02", "postgres-app", true},
		// resource names contain hyphens
		{"zdap-postgres-shop-v2-base-2026-11-22T04.07.40", "postgres-shop-v2", true},

		// everything below must be refused: these are what a hostile or
		// confused peer would send to get a dataset created somewhere else.
		{"zdap-postgres-app-base-2026-11-22T10.54.02-clone-2026-11-22T11.00.00.abc", "", false},
		{"zdap-postgres-app-base-2026-11-22T10.54.02@snap", "", false},
		{"../../etc/passwd", "", false},
		{"tank/secrets", "", false},
		{"zdap-postgres-app-base-nonsense", "", false},
		{"zdap--base-2026-11-22T10.54.02", "", false},
		// a resource part that would leave its segment in a path or a URL
		{"zdap-a/b-base-2026-11-22T10.54.02", "", false},
		{"zdap-a/../b-base-2026-11-22T10.54.02", "", false},
		{"zdap-a?x=1-base-2026-11-22T10.54.02", "", false},
		{"zdap-a#b-base-2026-11-22T10.54.02", "", false},
		{"zdap-a%2Fb-base-2026-11-22T10.54.02", "", false},
		{"zdap-a b-base-2026-11-22T10.54.02", "", false},
		{"", "", false},
	} {
		resource, ok := ParseBaseName(tc.in)
		if ok != tc.ok || resource != tc.resource {
			t.Errorf("ParseBaseName(%q) = %q, %t, want %q, %t", tc.in, resource, ok, tc.resource, tc.ok)
		}
	}
}

func Test_SnapshotOf_and_Path(t *testing.T) {
	if got, want := SnapshotOf("zdap-x-base-2026-01-01T00.00.00"), "zdap-x-base-2026-01-01T00.00.00@snap"; got != want {
		t.Errorf("SnapshotOf = %q, want %q", got, want)
	}
	if got, want := Path("zdap/databases", "zdap-x"), "zdap/databases/zdap-x"; got != want {
		t.Errorf("Path = %q, want %q", got, want)
	}
}
