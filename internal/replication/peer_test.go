package replication

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

const testPort = 43220

func Test_ParsePeer(t *testing.T) {
	for _, tc := range []struct {
		in, want string
	}{
		{"192.0.2.1", "192.0.2.1:43220"},
		{"192.0.2.1:9000", "192.0.2.1:9000"},
		{"node01", "node01:43220"},
		{"Node01.Example.com", "node01.example.com:43220"},
		{"::1", "[::1]:43220"},
		{"[::1]:9000", "[::1]:9000"},
	} {
		got, err := ParsePeer(tc.in, testPort)
		if err != nil {
			t.Errorf("ParsePeer(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParsePeer(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// Each of these would put something other than a host in front of the
	// path, and with it this node's client certificate.
	for _, bad := range []string{
		"",
		" 192.0.2.1",
		"192.0.2.1 ",
		"https://192.0.2.1",
		"192.0.2.1/x",
		"192.0.2.1/x?",
		"attacker.example#192.0.2.1",
		"192.0.2.1@attacker.example",
		"user:pass@192.0.2.1",
		"192.0.2.1:0",
		"192.0.2.1:65536",
		"192.0.2.1:http",
		"-node01",
		"node_01",
		"192.0.2.1%2F",
	} {
		if got, err := ParsePeer(bad, testPort); err == nil {
			t.Errorf("ParsePeer(%q) = %q, must be refused", bad, got)
		}
	}
}

// failingTransport stands in for the network. It records where a request was
// going and fails it, so a test can see the URL without anything listening.
type failingTransport struct{ urls []string }

func (f *failingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.urls = append(f.urls, r.URL.String())
	return nil, errors.New("no network in tests")
}

func testClient(peers ...string) (*Client, *failingTransport) {
	ft := &failingTransport{}
	return &Client{
		http:        &http.Client{Transport: ft},
		defaultPort: testPort,
		peers:       func() []string { return peers },
		inFlight:    map[string]struct{}{},
	}, ft
}

const testBase = "zdap-postgres-shop-v2-base-2026-11-22T04.07.40"

// A target that is not configured is refused before any connection is opened,
// whoever passed it in.
func Test_Push_refusesUnconfiguredTargetsWithoutConnecting(t *testing.T) {
	c, ft := testClient("192.0.2.1", "192.0.2.2")

	for _, target := range []string{
		"192.0.2.99",        // well-formed, just not ours
		"attacker.example",  // a host on the internet
		"192.0.2.1/x?",      // a configured host with a URL tail
		"192.0.2.1@evil",    // userinfo trick
		"192.0.2.1:9999",    // a configured host on another port
		"https://192.0.2.1", // a URL rather than an address
	} {
		err := c.Push(context.Background(), target, "zdap/databases", testBase, nil)
		if err == nil || !strings.Contains(err.Error(), "refusing to send") {
			t.Errorf("push to %q: err = %v, want it refused", target, err)
		}
	}
	if len(ft.urls) != 0 {
		t.Errorf("requested %q: nothing may be dialled for a refused target", ft.urls)
	}
}

// The URL is built from the configured peer, so the caller's spelling selects
// a peer but does not reach the request.
func Test_Push_usesTheConfiguredPeer(t *testing.T) {
	c, ft := testClient("192.0.2.1")

	err := c.Push(context.Background(), "192.0.2.1:43220", "zdap/databases", testBase, nil)
	if err == nil {
		t.Fatal("push succeeded through a transport that always fails")
	}

	if len(ft.urls) != 1 {
		t.Fatalf("requested %q, want only the resume-token request", ft.urls)
	}
	if want := "https://192.0.2.1:43220/replication/bases/" + testBase + "/resume"; ft.urls[0] != want {
		t.Errorf("requested %q, want %q", ft.urls[0], want)
	}
	// Errors name the peer as configured, not as asked for.
	if !strings.Contains(err.Error(), "could not ask 192.0.2.1 for a resume token") {
		t.Errorf("err = %v, want it to name the configured peer", err)
	}
}

// "host" and "host:<default port>" are one peer. Before they were two in-flight
// keys, so a push of the same base under each spelling raced into one zfs recv.
func Test_Push_spellingsOfOnePeerShareTheInFlightSlot(t *testing.T) {
	c, _ := testClient("192.0.2.1")
	addr, err := ParsePeer("192.0.2.1", testPort)
	if err != nil {
		t.Fatal(err)
	}
	if !c.begin(addr + "|" + testBase) {
		t.Fatal("could not claim the in-flight slot")
	}

	err = c.Push(context.Background(), "192.0.2.1:43220", "zdap/databases", testBase, nil)
	if err == nil || !strings.HasPrefix(err.Error(), "already replicating") {
		t.Errorf("err = %v, want already replicating", err)
	}
}

// Peers come from a function so a reload is seen on the next push.
func Test_Push_followsThePeerListAsItChanges(t *testing.T) {
	peers := []string{}
	ft := &failingTransport{}
	c := &Client{
		http: &http.Client{Transport: ft}, defaultPort: testPort,
		peers: func() []string { return peers }, inFlight: map[string]struct{}{},
	}

	err := c.Push(context.Background(), "192.0.2.2", "zdap/databases", testBase, nil)
	if err == nil || !strings.Contains(err.Error(), "not a configured replication peer") {
		t.Errorf("err = %v, want the peer refused", err)
	}
	if len(ft.urls) != 0 {
		t.Errorf("requested %q for an unconfigured peer", ft.urls)
	}

	peers = []string{"192.0.2.2"}
	_ = c.Push(context.Background(), "192.0.2.2", "zdap/databases", testBase, nil)
	if len(ft.urls) != 1 {
		t.Errorf("requested %q: a peer added since must be accepted without a restart", ft.urls)
	}
}

func Test_ResolvePeer_returnsTheConfiguredName(t *testing.T) {
	c, _ := testClient("Node01", "192.0.2.2:9000")

	for target, want := range map[string]string{
		"node01:43220":   "Node01",
		"192.0.2.2:9000": "192.0.2.2:9000",
	} {
		name, err := c.ResolvePeer(target)
		if err != nil {
			t.Errorf("ResolvePeer(%q): %v", target, err)
		} else if name != want {
			t.Errorf("ResolvePeer(%q) = %q, want %q", target, name, want)
		}
	}

	if _, err := c.ResolvePeer("192.0.2.2"); err == nil {
		t.Error("192.0.2.2 resolved, but the default port is not the configured one")
	}
}
