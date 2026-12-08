package zfs

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// Size returns the space a base takes in the pool, in bytes: its "used",
// which counts its snapshot. A base does not change after its snapshot, so
// read then, this is what each copy of it costs, on this node and on the
// nodes it is sent to.
func (z *ZFS) Size(ctx context.Context, name string) (int64, error) {
	if !IsBaseName(name) {
		return 0, fmt.Errorf("%q is not a zdap base name", name)
	}
	ds := z.pool + "/" + name
	stdout, stderr, err := execZfs(ctx, "get", "-Hp", "-o", "value", "used", ds)
	if err != nil {
		return 0, fmt.Errorf("could not read the size of %s: %w: %s", ds, err, zcpMessage(stderr, stdout))
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(stdout)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("could not read the size of %s: %q is not a number", ds, strings.TrimSpace(string(stdout)))
	}
	return n, nil
}
