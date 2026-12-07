package replication

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/modfin/zdap/internal/config"
)

// RefreshClonePool asks the zdapd serving the replication listener at addr,
// the one on this host, to run a resource's clone pool now. It reports whether
// the resource has a pool there.
func RefreshClonePool(ctx context.Context, m *config.TLSMaterial, addr, resource string) (bool, error) {
	u := "https://" + addr + "/replication/resources/" + url.PathEscape(resource) + "/clone-pool/refresh"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	if err != nil {
		return false, err
	}
	tlsConfig, err := m.SelfTLS()
	if err != nil {
		return false, err
	}
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConfig}}
	defer hc.CloseIdleConnections()
	resp, err := hc.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusAccepted:
		return true, nil
	case http.StatusNoContent:
		return false, nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	return false, fmt.Errorf("zdapd answered %s: %s", resp.Status, strings.TrimSpace(string(body)))
}
