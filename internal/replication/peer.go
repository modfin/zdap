package replication

import (
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
)

// hostname is one RFC 1123 host name: dot-separated labels of letters, digits
// and inner hyphens. It is what makes a peer address unable to carry anything
// but a host -- no scheme, path, query, fragment or userinfo can get through.
var hostname = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

// ParsePeer turns "host" or "host:port" into a canonical "host:port", using
// defaultPort when none is given.
//
// Anything else is refused. The address is the host half of the URL a base is
// pushed to, and the push carries this node's client certificate, so a value
// that is not purely a host -- "a.example/x?", "user@host", a full URL -- would
// otherwise be able to point that certificate somewhere the string's author
// chose rather than at the host it appears to name.
func ParsePeer(peer string, defaultPort int) (string, error) {
	if peer == "" || strings.TrimSpace(peer) != peer {
		return "", fmt.Errorf("invalid peer address %q", peer)
	}

	host, port := peer, strconv.Itoa(defaultPort)
	if h, p, err := net.SplitHostPort(peer); err == nil {
		host, port = h, p
	}

	if ip := net.ParseIP(host); ip == nil {
		if len(host) > 253 || !hostname.MatchString(host) {
			return "", fmt.Errorf("invalid peer address %q: %q is not a host name or IP address", peer, host)
		}
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("invalid peer address %q: port %q", peer, port)
	}
	return net.JoinHostPort(strings.ToLower(host), strconv.Itoa(n)), nil
}

// resolvePeer finds the configured peer a target refers to.
//
// It returns the configured entry, for messages and progress, and its address.
// Both come from configuration rather than from the caller: the caller's string
// only selects which configured peer is meant. "10.100.0.71" and
// "10.100.0.71:<default port>" are the same peer, so they also share one
// in-flight slot rather than racing each other into the same `zfs recv`.
func (c *Client) resolvePeer(target string) (name, addr string, err error) {
	want, err := ParsePeer(target, c.defaultPort)
	if err != nil {
		return "", "", err
	}
	for _, p := range c.peers() {
		have, err := ParsePeer(p, c.defaultPort)
		if err != nil {
			// A malformed entry is reported at startup by the config check; it
			// can never equal a target that parsed, so it is simply no match.
			continue
		}
		if have == want {
			return p, have, nil
		}
	}
	return "", "", fmt.Errorf("%q is not a configured replication peer (no resource lists it in replicate_to)", target)
}

// ResolvePeer reports whether target names a configured peer, so a caller can
// refuse a request up front rather than through a failed transfer.
func (c *Client) ResolvePeer(target string) (string, error) {
	name, _, err := c.resolvePeer(target)
	return name, err
}
