// Package controller holds the zdap-controller: the central config, queue and
// trigger service for a fleet of zdapd instances. See zdap-controller.md.
package controller

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/modfin/zdap/internal/controller/auth"
)

// Config is read from the environment.
type Config struct {
	// Listen is where the web UI is served. Localhost by default: the
	// controller has no login of its own and sits behind epoxy, which it
	// trusts to say who the user is (see Auth).
	Listen string `env:"CONTROLLER_LISTEN" envDefault:"127.0.0.1:43200"`

	// Auth is how a request proves who sent it: "epoxy", the Epoxy-Token
	// header that epoxy signs, checked with EpoxyPubKey; or "off", which
	// lets anyone who reaches Listen in, for local development only.
	Auth string `env:"CONTROLLER_AUTH" envDefault:"epoxy"`
	// EpoxyPubKey is epoxy's public key in PEM, the value epoxy has as
	// JWT_EC_256_PUB. EpoxyPubKeyFile names a file holding it instead; set
	// one of them.
	EpoxyPubKey     string `env:"CONTROLLER_EPOXY_PUBKEY"`
	EpoxyPubKeyFile string `env:"CONTROLLER_EPOXY_PUBKEY_FILE"`

	// DB is the SQLite file holding instances, config versions and history.
	DB string `env:"CONTROLLER_DB" envDefault:"zdap-controller.db"`

	// PollInterval is how often each instance is asked for its status.
	PollInterval time.Duration `env:"CONTROLLER_POLL_INTERVAL" envDefault:"10s"`

	// ConfigInterval is how often each instance's resource configuration is
	// read. It changes far less often than status, and each read is every
	// resource's files.
	ConfigInterval time.Duration `env:"CONTROLLER_CONFIG_INTERVAL" envDefault:"1m"`

	// LogRetentionDays is how long a finished job's log is kept, and
	// JobRetentionDays how long the job itself: its stages, size and state,
	// which the timing history is made of. 0 keeps them for good.
	LogRetentionDays int `env:"CONTROLLER_LOG_RETENTION_DAYS" envDefault:"90"`
	JobRetentionDays int `env:"CONTROLLER_JOB_RETENTION_DAYS" envDefault:"730"`

	// User is sent as the auth header to zdapd's developer API, which only
	// uses it to tell owners apart.
	User string `env:"CONTROLLER_USER" envDefault:"zdap-controller"`

	// The controller's client certificate from the fleet CA, used for zdapd's
	// mTLS server. All three or none: without them the controller still shows
	// status from the developer API, but cannot see jobs.
	TLSCa   string `env:"CONTROLLER_TLS_CA"`
	TLSCert string `env:"CONTROLLER_TLS_CERT"`
	TLSKey  string `env:"CONTROLLER_TLS_KEY"`
}

// LoadConfig reads the configuration from the environment.
func LoadConfig() (Config, error) {
	var c Config
	if err := env.Parse(&c); err != nil {
		return c, err
	}
	if c.PollInterval < time.Second {
		return c, fmt.Errorf("CONTROLLER_POLL_INTERVAL must be at least 1s, got %s", c.PollInterval)
	}
	if c.LogRetentionDays < 0 || c.JobRetentionDays < 0 {
		return c, fmt.Errorf("CONTROLLER_LOG_RETENTION_DAYS and CONTROLLER_JOB_RETENTION_DAYS must be 0 (keep for good) or more")
	}
	if c.JobRetentionDays > 0 && (c.LogRetentionDays == 0 || c.LogRetentionDays > c.JobRetentionDays) {
		return c, fmt.Errorf("CONTROLLER_LOG_RETENTION_DAYS (%d) must not outlast CONTROLLER_JOB_RETENTION_DAYS (%d): a job's log goes with it", c.LogRetentionDays, c.JobRetentionDays)
	}
	if c.ConfigInterval < c.PollInterval {
		return c, fmt.Errorf("CONTROLLER_CONFIG_INTERVAL (%s) must be at least CONTROLLER_POLL_INTERVAL (%s)", c.ConfigInterval, c.PollInterval)
	}
	return c, nil
}

// Verifier returns the checker for epoxy's tokens, or nil when auth is off.
func (c Config) Verifier() (*auth.Verifier, error) {
	switch c.Auth {
	case "off":
		if c.EpoxyPubKey != "" || c.EpoxyPubKeyFile != "" {
			return nil, fmt.Errorf("CONTROLLER_AUTH is off but an epoxy public key is set: turn auth on, or unset the key")
		}
		return nil, nil
	case "epoxy":
	default:
		return nil, fmt.Errorf("CONTROLLER_AUTH must be epoxy or off, got %q", c.Auth)
	}
	pem := []byte(c.EpoxyPubKey)
	switch {
	case c.EpoxyPubKey != "" && c.EpoxyPubKeyFile != "":
		return nil, fmt.Errorf("set CONTROLLER_EPOXY_PUBKEY or CONTROLLER_EPOXY_PUBKEY_FILE, not both")
	case c.EpoxyPubKeyFile != "":
		b, err := os.ReadFile(c.EpoxyPubKeyFile)
		if err != nil {
			return nil, fmt.Errorf("could not read epoxy public key: %w", err)
		}
		pem = b
	case c.EpoxyPubKey == "":
		return nil, fmt.Errorf("CONTROLLER_AUTH is epoxy, so set CONTROLLER_EPOXY_PUBKEY or CONTROLLER_EPOXY_PUBKEY_FILE to epoxy's public key (or CONTROLLER_AUTH=off for local development)")
	}
	return auth.NewVerifier(pem)
}

// ClientTLS returns the TLS config for dialling zdapd's mTLS server, or nil
// when no certificate is configured. Like zdapd, it refuses a partial setup
// rather than quietly running without it.
func (c Config) ClientTLS() (*tls.Config, error) {
	set := 0
	for _, v := range []string{c.TLSCa, c.TLSCert, c.TLSKey} {
		if v != "" {
			set++
		}
	}
	switch set {
	case 0:
		return nil, nil
	case 3:
	default:
		return nil, fmt.Errorf("controller TLS is partially configured: set all of CONTROLLER_TLS_CA, CONTROLLER_TLS_CERT and CONTROLLER_TLS_KEY, or none")
	}

	cert, err := tls.LoadX509KeyPair(c.TLSCert, c.TLSKey)
	if err != nil {
		return nil, fmt.Errorf("could not load controller certificate %s / key %s: %w", c.TLSCert, c.TLSKey, err)
	}
	pem, err := os.ReadFile(c.TLSCa)
	if err != nil {
		return nil, fmt.Errorf("could not read fleet CA %s: %w", c.TLSCa, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("fleet CA %s contains no usable certificate", c.TLSCa)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		RootCAs:      pool,
		MinVersion:   tls.VersionTLS13,
		NextProtos:   []string{"http/1.1"},
	}, nil
}
