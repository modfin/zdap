package utils

import "fmt"

// Binary byte units.
const (
	KB uint64 = 1 << (10 * (iota + 1))
	MB
	GB
	TB
	PB
	EB
)

// HumanBytes renders a byte count with one decimal in the largest unit it
// exceeds, such as "12.3 GB". Units are binary, as in 1 GB = 1024 MB.
func HumanBytes(b uint64) string {
	for _, u := range []struct {
		size uint64
		name string
	}{{EB, "EB"}, {PB, "PB"}, {TB, "TB"}, {GB, "GB"}, {MB, "MB"}, {KB, "KB"}} {
		if b > u.size {
			return fmt.Sprintf("%.1f %s", float64(b)/float64(u.size), u.name)
		}
	}
	return fmt.Sprintf("%d B", b)
}
