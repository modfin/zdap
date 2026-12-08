package api

import (
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"net/http"
	"testing"
)

func Test_pickBase(t *testing.T) {
	bases := []string{
		"zdap-postgres-shop-base-2026-11-20T04.00.00",
		"zdap-postgres-shop-v2-base-2026-11-21T04.00.00",
		"zdap-postgres-shop-v2-base-2026-11-22T04.00.00",
		// newest, but its restore failed: no @snap
		"zdap-postgres-shop-v2-base-2026-11-23T04.00.00",
	}
	snaps := []string{
		"zdap-postgres-shop-base-2026-11-20T04.00.00@snap",
		"zdap-postgres-shop-v2-base-2026-11-21T04.00.00@snap",
		"zdap-postgres-shop-v2-base-2026-11-22T04.00.00@snap",
	}

	t.Run("newest finished base, not the newest base", func(t *testing.T) {
		got, err := pickBase(bases, snaps, "postgres-shop-v2", "")
		if err != nil {
			t.Fatal(err)
		}
		if want := "zdap-postgres-shop-v2-base-2026-11-22T04.00.00"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("a resource is matched exactly, not as a prefix", func(t *testing.T) {
		got, err := pickBase(bases, snaps, "postgres-shop", "")
		if err != nil {
			t.Fatal(err)
		}
		if want := "zdap-postgres-shop-base-2026-11-20T04.00.00"; got != want {
			t.Errorf("got %q, want %q: postgres-shop must not pick up postgres-shop-v2's bases", got, want)
		}
	})

	t.Run("a requested base is accepted when it is one of the resource's finished bases", func(t *testing.T) {
		want := "zdap-postgres-shop-v2-base-2026-11-21T04.00.00"
		got, err := pickBase(bases, snaps, "postgres-shop-v2", want)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	for name, req := range map[string]string{
		"another resource's base":    "zdap-postgres-shop-base-2026-11-20T04.00.00",
		"a base that never finished": "zdap-postgres-shop-v2-base-2026-11-23T04.00.00",
		"a base that does not exist": "zdap-postgres-shop-v2-base-2026-01-01T00.00.00",
		"not a base name at all":     "../../etc/passwd",
		"a nested path":              "zdap-postgres-shop-v2/x-base-2026-11-21T04.00.00",
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			_, err := pickBase(bases, snaps, "postgres-shop-v2", req)
			if !errors.Is(err, errNoBase) {
				t.Errorf("err = %v, want errNoBase so it maps to 404", err)
			}
		})
	}

	t.Run("nothing finished", func(t *testing.T) {
		_, err := pickBase(bases, nil, "postgres-shop-v2", "")
		if !errors.Is(err, errNoBase) {
			t.Errorf("err = %v, want errNoBase", err)
		}
	})
}

func Test_sender_namesTheCertificateAndAddress(t *testing.T) {
	r := &http.Request{RemoteAddr: "10.0.0.2:51234"}
	if got := sender(r); got != "10.0.0.2" {
		t.Errorf("without TLS: %q", got)
	}
	r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{Subject: pkix.Name{CommonName: "zdapd-2"}}}}
	if got := sender(r); got != "zdapd-2 (10.0.0.2)" {
		t.Errorf("with a certificate: %q", got)
	}
}
