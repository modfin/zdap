package utils

import "testing"

func TestHumanBytes(t *testing.T) {
	for _, tc := range []struct {
		in   uint64
		want string
	}{
		{0, "0 B"},
		{1024, "1024 B"}, // a unit is used once the value exceeds it
		{1025, "1.0 KB"},
		{1536 * KB, "1.5 MB"},
		{GB, "1024.0 MB"},
		{12*GB + 300*MB, "12.3 GB"},
		{3 * TB, "3.0 TB"},
		{^uint64(0), "16.0 EB"},
	} {
		if got := HumanBytes(tc.in); got != tc.want {
			t.Errorf("HumanBytes(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
