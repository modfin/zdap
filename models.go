package zdap

import (
	"fmt"
	"time"

	"github.com/modfin/zdap/internal"
)

type PublicResource struct {
	Name      string                   `json:"name"`
	Alias     string                   `json:"alias"`
	Snaps     []PublicSnap             `json:"snaps"`
	ClonePool internal.ClonePoolConfig `json:"pooled_clones"`
}
type PublicSnap struct {
	Name      string        `json:"name"`
	Resource  string        `json:"resource"`
	CreatedAt time.Time     `json:"created_at"`
	Clones    []PublicClone `json:"clones"`
}
type PublicClone struct {
	Name        string     `json:"name"`
	Resource    string     `json:"resource"`
	Owner       string     `json:"owner"`
	CreatedAt   time.Time  `json:"created_at"`
	SnappedAt   time.Time  `json:"snapped_at"`
	Server      string     `json:"server"`
	APIPort     int        `json:"api_port"`
	Port        int        `json:"port"`
	ClonePooled bool       `json:"clone_pooled"`
	Healthy     bool       `json:"healthy"`
	ExpiresAt   *time.Time `json:"expires_at"`
	Broken      bool       `json:"broken"` // clone exist, but is in a broken state
}

func (c *PublicClone) YAML(listenPort int) string {
	return fmt.Sprintf(`
  %s:
    image: modfin/zdap-proxy:latest
    environment:
      - LISTEN_PORT=%d
      - TARGET_ADDRESS=%s:%d
    ports:
      - "%d:%d"
`, c.Resource, listenPort, c.Server, c.Port, listenPort, listenPort)
}

type ServerStatus struct {
	Address         string                           `json:"address"`
	Resources       []string                         `json:"resources"`
	ResourceDetails map[string]ServerResourceDetails `json:"resource_details"`
	Snaps           int                              `json:"snaps"`
	Clones          int                              `json:"clones"`
	FreeDisk        uint64                           `json:"free_disk"`
	UsedDisk        uint64                           `json:"used_disk"`
	TotalDisk       uint64                           `json:"total_disk"`
	Load1           float64                          `json:"load_1"`
	Load5           float64                          `json:"load_5"`
	Load15          float64                          `json:"load_15"`
	FreeMem         uint64                           `json:"free_mem"`
	CachedMem       uint64                           `json:"cached_mem"`
	TotalMem        uint64                           `json:"total_mem"`
	UsedMem         uint64                           `json:"used_mem"`

	// ZFS ARC, in bytes. The ARC is kernel memory, so UsedMem includes ArcSize.
	// ArcTarget is the size the ARC is currently aiming for; it shrinks when the
	// kernel asks for memory back, so a warm host whose target sits well below
	// ArcMax has been short of memory. All zero when the server does not report
	// them.
	ArcSize   uint64 `json:"arc_size,omitempty"`
	ArcTarget uint64 `json:"arc_target,omitempty"`
	ArcMin    uint64 `json:"arc_min,omitempty"`
	ArcMax    uint64 `json:"arc_max,omitempty"`
	// ArcCompressed and ArcUncompressed are the ARC's compressed buffers as
	// they are stored and as they would be decompressed; their ratio is the
	// compression the ARC is getting.
	ArcCompressed   uint64 `json:"arc_compressed,omitempty"`
	ArcUncompressed uint64 `json:"arc_uncompressed,omitempty"`
	// ArcReclaims counts the times the kernel asked the ARC to give memory
	// back, and ArcThrottles the times writes were held back for lack of
	// memory, both since the ZFS module was loaded.
	ArcReclaims  uint64 `json:"arc_reclaims,omitempty"`
	ArcThrottles uint64 `json:"arc_throttles,omitempty"`
}

type ServerResourceDetails struct {
	Name                  string `json:"name"`
	PooledClonesAvailable int    `json:"pooled_clones_available"`

	// SnapClones counts the resource's clones per snapshot, keyed by the
	// snapshot's creation time, whoever owns them (pooled clones included).
	// Nil from zdapd versions that did not report it.
	SnapClones map[time.Time]int `json:"snap_clones"`
}

// CloneCount is the resource's clones across all its snapshots.
func (d ServerResourceDetails) CloneCount() int {
	var n int
	for _, c := range d.SnapClones {
		n += c
	}
	return n
}
