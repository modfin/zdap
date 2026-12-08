// Package auth checks who is using the controller. The controller has no
// login of its own: it runs behind epoxy, which signs in the user (through
// Cloudflare Access) and passes their identity on as a short-lived,
// ES256-signed JWT in the Epoxy-Token header. Every request has to carry
// one, so that reaching the controller's port some other way gets nothing.
package auth

import (
	"crypto/ecdsa"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Header carries epoxy's token. epoxy sets it, replacing any the client
// sent.
const Header = "Epoxy-Token"

// leeway allows for clocks a little apart; epoxy's tokens live a minute.
const leeway = 5 * time.Second

// Verifier checks epoxy's tokens.
type Verifier struct {
	key *ecdsa.PublicKey
	now func() time.Time
}

// NewVerifier makes a Verifier from epoxy's public key, in PEM: the value
// epoxy has as JWT_EC_256_PUB.
func NewVerifier(pem []byte) (*Verifier, error) {
	key, err := jwt.ParseECPublicKeyFromPEM(pem)
	if err != nil {
		return nil, fmt.Errorf("epoxy public key: %w", err)
	}
	if key.Curve.Params().BitSize != 256 {
		return nil, fmt.Errorf("epoxy public key: want a P-256 key for ES256, got %d bits", key.Curve.Params().BitSize)
	}
	return &Verifier{key: key, now: time.Now}, nil
}

// Verify checks a token and returns who it is for: its subject, the user's
// email or a service account's.
func (v *Verifier) Verify(token string) (string, error) {
	if token == "" {
		return "", errors.New("no " + Header)
	}
	claims := &jwt.RegisteredClaims{}
	_, err := jwt.ParseWithClaims(token, claims,
		func(*jwt.Token) (any, error) { return v.key, nil },
		// Only ES256: a token must not be able to choose how it is checked.
		jwt.WithValidMethods([]string{jwt.SigningMethodES256.Alg()}),
		jwt.WithIssuer("epoxy"),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithLeeway(leeway),
		jwt.WithTimeFunc(v.now),
	)
	if err != nil {
		return "", err
	}
	if claims.Subject == "" {
		return "", errors.New("token has no subject")
	}
	return claims.Subject, nil
}
