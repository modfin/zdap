package replication

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modfin/zdap/internal/config"
)

// testCA issues node certificates the way a replication setup does: one CA,
// and a certificate per node that names the node's own address but not the
// loopback one.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "zdap-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &testCA{cert: cert, key: key, pool: pool}
}

// node issues the certificate and key of a node at ip, or of a node whose
// certificate names no address when ip is empty.
func (ca *testCA) node(t *testing.T, name, ip string) *config.TLSMaterial {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	if ip != "" {
		tmpl.IPAddresses = []net.IP{net.ParseIP(ip)}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return &config.TLSMaterial{Cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, CAs: ca.pool}
}

// listener is a replication listener on the loopback address, configured as
// zdapd configures its own, answering every request with status.
func listener(t *testing.T, m *config.TLSMaterial, status int) (addr string, got *http.Request) {
	t.Helper()
	got = &http.Request{}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*got = *r
		w.WriteHeader(status)
	}))
	srv.TLS = m.ServerTLS()
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "https://"), got
}

func TestRefreshClonePool(t *testing.T) {
	ca := newTestCA(t)
	self := ca.node(t, "node01", "192.0.2.1")

	for _, tc := range []struct {
		status  int
		pooled  bool
		wantErr bool
	}{
		{http.StatusAccepted, true, false},
		{http.StatusNoContent, false, false},
		{http.StatusNotFound, false, true},
	} {
		addr, got := listener(t, self, tc.status)
		pooled, err := RefreshClonePool(context.Background(), self, addr, "postgres-shop")
		if (err != nil) != tc.wantErr || pooled != tc.pooled {
			t.Errorf("status %d: RefreshClonePool = %v, %v; want pooled %v, error %v", tc.status, pooled, err, tc.pooled, tc.wantErr)
		}
		if got.Method != http.MethodPost || got.URL.Path != "/replication/resources/postgres-shop/clone-pool/refresh" {
			t.Errorf("request = %s %s", got.Method, got.URL.Path)
		}
	}
}

// Only the daemon holding this node's certificate is asked: not another node
// signed by the same CA, and not something unrelated on the port.
func TestRefreshClonePoolOnlyTrustsItsOwnDaemon(t *testing.T) {
	ca := newTestCA(t)
	self := ca.node(t, "node01", "192.0.2.1")

	for name, server := range map[string]*config.TLSMaterial{
		"another node":  ca.node(t, "node02", "192.0.2.2"),
		"another CA":    newTestCA(t).node(t, "node01", "192.0.2.1"),
		"same name too": ca.node(t, "node01", "192.0.2.1"),
	} {
		addr, got := listener(t, server, http.StatusAccepted)
		if _, err := RefreshClonePool(context.Background(), self, addr, "postgres-shop"); err == nil {
			t.Errorf("%s: the request was made", name)
		}
		if got.Method != "" {
			t.Errorf("%s: the listener saw a request", name)
		}
	}
}

// The listener demands a client certificate, so a command without the node's
// certificate is refused before any handler runs.
func TestReplicationListenerRefusesAClientWithoutACertificate(t *testing.T) {
	ca := newTestCA(t)
	self := ca.node(t, "node01", "192.0.2.1")
	addr, got := listener(t, self, http.StatusAccepted)

	noCert, err := self.SelfTLS()
	if err != nil {
		t.Fatal(err)
	}
	noCert.Certificates = nil
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: noCert}}
	resp, err := hc.Post("https://"+addr+"/replication/resources/postgres-shop/clone-pool/refresh", "", nil)
	if err == nil {
		resp.Body.Close()
		t.Fatal("a client without a certificate got an answer")
	}
	if got.Method != "" {
		t.Error("the listener saw a request from a client without a certificate")
	}
}

// The daemon is verified against a name in this node's own certificate, so a
// certificate that names nothing cannot be used, rather than skipping the check.
func TestRefreshClonePoolNeedsANameInTheCertificate(t *testing.T) {
	ca := newTestCA(t)
	self := ca.node(t, "node01", "")
	addr, got := listener(t, self, http.StatusAccepted)

	_, err := RefreshClonePool(context.Background(), self, addr, "postgres-shop")
	if err == nil || !strings.Contains(err.Error(), "names no address") {
		t.Errorf("err = %v, want it to say the certificate names no address", err)
	}
	if got.Method != "" {
		t.Error("the listener saw a request")
	}
}

// A node known by a host name rather than an address is verified by that name.
func TestRefreshClonePoolWithAHostName(t *testing.T) {
	ca := newTestCA(t)
	self := ca.node(t, "node01", "")
	leaf, err := x509.ParseCertificate(self.Cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	// Reissue with a DNS name only.
	tmpl := *leaf
	tmpl.DNSNames = []string{"node01.example.com"}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, ca.cert, leaf.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	self.Cert.Certificate = [][]byte{der}

	addr, _ := listener(t, self, http.StatusAccepted)
	if pooled, err := RefreshClonePool(context.Background(), self, addr, "postgres-shop"); err != nil || !pooled {
		t.Errorf("RefreshClonePool = %v, %v; want true, nil", pooled, err)
	}
}
