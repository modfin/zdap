package web

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/modfin/zdap/internal/controller/auth"
	"github.com/modfin/zdap/internal/controller/fleet"
	"github.com/modfin/zdap/internal/controller/store"
)

type authFixture struct {
	srv  *httptest.Server
	st   *store.Store
	priv *ecdsa.PrivateKey
}

// newAuthFixture serves the whole UI, on a real store, with auth on unless
// off is set.
func newAuthFixture(t *testing.T, off bool) *authFixture {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var v *auth.Verifier
	if !off {
		der, _ := x509.MarshalPKIXPublicKey(&priv.PublicKey)
		if v, err = auth.NewVerifier(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, err := New(st, fleet.New(st, time.Minute, time.Minute, "test", nil), v)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return &authFixture{srv: srv, st: st, priv: priv}
}

func (f *authFixture) token(t *testing.T, sub string) string {
	t.Helper()
	now := time.Now()
	s, err := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.RegisteredClaims{
		Issuer: "epoxy", Subject: sub, IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute)),
	}).SignedString(f.priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// do sends a request with token in Epoxy-Token, if not empty, and returns the
// status and body. Redirects are not followed.
func (f *authFixture) do(t *testing.T, method, path, token string, form url.Values) (int, string) {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(method, f.srv.URL+path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if token != "" {
		req.Header.Set(auth.Header, token)
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func Test_auth_refusesEveryRouteWithoutAValidToken(t *testing.T) {
	f := newAuthFixture(t, false)
	other := newAuthFixture(t, false) // signs with a key this server does not trust
	for _, path := range []string{"/", "/instances", "/audit", "/static/app.css", "/partials/instances", "/nowhere"} {
		for name, tok := range map[string]string{"none": "", "garbage": "x.y.z", "other key": other.token(t, "eve@example.com")} {
			if code, _ := f.do(t, http.MethodGet, path, tok, nil); code != http.StatusUnauthorized {
				t.Errorf("GET %s with %s token: %d, want 401", path, name, code)
			}
		}
	}
	code, _ := f.do(t, http.MethodPost, "/instances", "", url.Values{"name": {"x"}, "api_addr": {"127.0.0.1:1"}, "replication_port": {"2"}})
	if code != http.StatusUnauthorized {
		t.Errorf("POST without a token: %d, want 401", code)
	}
	if is, _ := f.st.Instances(t.Context()); len(is) != 0 {
		t.Errorf("a refused POST added %d instances", len(is))
	}
}

func Test_auth_letsInAndRecordsTheUser(t *testing.T) {
	f := newAuthFixture(t, false)
	tok := f.token(t, "dev@example.com")
	if code, body := f.do(t, http.MethodGet, "/static/app.css", tok, nil); code != http.StatusOK || !strings.Contains(body, ".bar") {
		t.Fatalf("static with a token: %d", code)
	}
	code, _ := f.do(t, http.MethodPost, "/instances", tok, url.Values{"name": {"zdapd-1"}, "api_addr": {"127.0.0.1:43211"}, "replication_port": {"43220"}})
	if code != http.StatusSeeOther {
		t.Fatalf("add instance: %d", code)
	}
	is, err := f.st.Instances(t.Context())
	if err != nil || len(is) != 1 || is[0].AddedBy != "dev@example.com" {
		t.Fatalf("instances %+v, %v: want zdapd-1 added by dev@example.com", is, err)
	}
	if code, _ := f.do(t, http.MethodPost, "/instances/"+itoa(is[0].ID)+"/delete", f.token(t, "ops@example.com"), nil); code != http.StatusSeeOther {
		t.Fatalf("delete instance: %d", code)
	}
	code, body := f.do(t, http.MethodGet, "/audit", tok, nil)
	if code != http.StatusOK {
		t.Fatalf("audit: %d", code)
	}
	wantIn(t, body, `<span class="user">dev@example.com</span>`, "ops@example.com", "remove instance", "add instance",
		"zdapd-1 (API 127.0.0.1:43211, replication port 43220)")
	if strings.Index(body, "remove instance") > strings.Index(body, "add instance") {
		t.Error("audit is not newest first")
	}
	// A partial does not carry the header, and does not need the user.
	if code, body := f.do(t, http.MethodGet, "/partials/instances", tok, nil); code != http.StatusOK || strings.Contains(body, `class="user"`) {
		t.Errorf("partial: %d", code)
	}
}

func Test_auth_offLetsAnyoneInAndSaysSo(t *testing.T) {
	f := newAuthFixture(t, true)
	code, body := f.do(t, http.MethodGet, "/", "", nil)
	if code != http.StatusOK {
		t.Fatalf("GET / with auth off: %d", code)
	}
	wantIn(t, body, `<span class="user authoff">(auth off)</span>`)
	f.do(t, http.MethodPost, "/instances", "", url.Values{"name": {"zdapd-1"}, "api_addr": {"127.0.0.1:43211"}, "replication_port": {"43220"}})
	if is, _ := f.st.Instances(t.Context()); len(is) != 1 || is[0].AddedBy != AuthOff {
		t.Errorf("instances %+v: want one added by %q", is, AuthOff)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
