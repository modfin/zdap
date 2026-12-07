package main

import (
	"context"
	"fmt"
	"time"

	"github.com/modfin/zdap/internal/config"
	"github.com/modfin/zdap/internal/replication"
)

// refreshDaemonClonePool asks the zdapd serving on this host to run a
// resource's clone pool now, so that a base made by this command is used
// without waiting for the pool's next hourly pass. The request goes through
// the replication listener, so a node without replication TLS cannot make it.
// The base is already made either way, so a failure is reported and nothing
// more.
func refreshDaemonClonePool(ctx context.Context, m *config.TLSMaterial, port int, resource string) {
	if m == nil {
		fmt.Println("Replication TLS is not configured, so zdapd cannot be asked to refresh the", resource,
			"clone pool; it picks up the new base on its next pass")
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	pooled, err := replication.RefreshClonePool(ctx, m, fmt.Sprintf("127.0.0.1:%d", port), resource)
	if err != nil {
		fmt.Println("Could not ask zdapd to refresh the", resource, "clone pool, it picks up the new base on its next pass:", err)
		return
	}
	if pooled {
		fmt.Println("Asked zdapd to refresh the", resource, "clone pool")
	}
}
