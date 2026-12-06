package replication

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
		require.NoError(t, err, tc.in)
		assert.Equal(t, tc.want, got, tc.in)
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
		"bro_01",
		"192.0.2.1%2F",
	} {
		_, err := ParsePeer(bad, testPort)
		assert.Error(t, err, "%q must be refused", bad)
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
		require.Error(t, err, target)
		assert.Contains(t, err.Error(), "refusing to send", target)
	}
	assert.Empty(t, ft.urls, "nothing may be dialled for a refused target")
}

// The URL is built from the configured peer, so the caller's spelling selects
// a peer but does not reach the request.
func Test_Push_usesTheConfiguredPeer(t *testing.T) {
	c, ft := testClient("192.0.2.1")

	err := c.Push(context.Background(), "192.0.2.1:43220", "zdap/databases", testBase, nil)
	require.Error(t, err) // the stub transport fails it

	require.Len(t, ft.urls, 1, "only the resume-token request should have gone out")
	assert.Equal(t, "https://192.0.2.1:43220/replication/bases/"+testBase+"/resume", ft.urls[0])
	// Errors name the peer as configured, not as asked for.
	assert.Contains(t, err.Error(), "could not ask 192.0.2.1 for a resume token")
}

// "host" and "host:<default port>" are one peer. Before they were two in-flight
// keys, so a push of the same base under each spelling raced into one zfs recv.
func Test_Push_spellingsOfOnePeerShareTheInFlightSlot(t *testing.T) {
	c, _ := testClient("192.0.2.1")
	addr, err := ParsePeer("192.0.2.1", testPort)
	require.NoError(t, err)
	require.True(t, c.begin(addr+"|"+testBase))

	err = c.Push(context.Background(), "192.0.2.1:43220", "zdap/databases", testBase, nil)
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), "already replicating"), err.Error())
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
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a configured replication peer")
	assert.Empty(t, ft.urls)

	peers = []string{"192.0.2.2"}
	_ = c.Push(context.Background(), "192.0.2.2", "zdap/databases", testBase, nil)
	assert.Len(t, ft.urls, 1, "a peer added since must be accepted without a restart")
}

func Test_ResolvePeer_returnsTheConfiguredName(t *testing.T) {
	c, _ := testClient("Node01", "192.0.2.2:9000")

	name, err := c.ResolvePeer("node01:43220")
	require.NoError(t, err)
	assert.Equal(t, "Node01", name)

	name, err = c.ResolvePeer("192.0.2.2:9000")
	require.NoError(t, err)
	assert.Equal(t, "192.0.2.2:9000", name)

	_, err = c.ResolvePeer("192.0.2.2")
	assert.Error(t, err, "the default port is not the configured one")
}
