package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func key(t *testing.T) (*ecdsa.PrivateKey, []byte) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return k, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

func sign(t *testing.T, k any, m jwt.SigningMethod, c jwt.RegisteredClaims) string {
	t.Helper()
	s, err := jwt.NewWithClaims(m, c).SignedString(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func Test_Verify(t *testing.T) {
	priv, pub := key(t)
	other, _ := key(t)
	v, err := NewVerifier(pub)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	good := jwt.RegisteredClaims{Issuer: "epoxy", Subject: "dev@example.com",
		IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute))}

	if who, err := v.Verify(sign(t, priv, jwt.SigningMethodES256, good)); err != nil || who != "dev@example.com" {
		t.Fatalf("good token: %q, %v", who, err)
	}

	bad := map[string]string{
		"empty":         "",
		"garbage":       "not.a.jwt",
		"other key":     sign(t, other, jwt.SigningMethodES256, good),
		"alg none":      sign(t, jwt.UnsafeAllowNoneSignatureType, jwt.SigningMethodNone, good),
		"hmac with pub": sign(t, pub, jwt.SigningMethodHS256, good),
		"wrong issuer":  sign(t, priv, jwt.SigningMethodES256, func() jwt.RegisteredClaims { c := good; c.Issuer = "someone"; return c }()),
		"no subject":    sign(t, priv, jwt.SigningMethodES256, func() jwt.RegisteredClaims { c := good; c.Subject = ""; return c }()),
		"no expiry":     sign(t, priv, jwt.SigningMethodES256, func() jwt.RegisteredClaims { c := good; c.ExpiresAt = nil; return c }()),
		"expired": sign(t, priv, jwt.SigningMethodES256, func() jwt.RegisteredClaims {
			c := good
			c.ExpiresAt = jwt.NewNumericDate(now.Add(-time.Minute))
			return c
		}()),
		"issued later": sign(t, priv, jwt.SigningMethodES256, func() jwt.RegisteredClaims {
			c := good
			c.IssuedAt = jwt.NewNumericDate(now.Add(time.Hour))
			c.ExpiresAt = jwt.NewNumericDate(now.Add(2 * time.Hour))
			return c
		}()),
	}
	for name, tok := range bad {
		if who, err := v.Verify(tok); err == nil {
			t.Errorf("%s: accepted as %q", name, who)
		}
	}
	if _, err := NewVerifier([]byte("-----BEGIN PUBLIC KEY-----\nnope\n-----END PUBLIC KEY-----\n")); err == nil || !strings.Contains(err.Error(), "epoxy public key") {
		t.Errorf("bad key: %v", err)
	}
}
