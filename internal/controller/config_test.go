package controller

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
)

func Test_Verifier_needsExactlyOneKeyUnlessOff(t *testing.T) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(&k.PublicKey)
	pub := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	file := filepath.Join(t.TempDir(), "epoxy.pub")
	if err := os.WriteFile(file, []byte(pub), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		cfg     Config
		wantErr bool
		wantNil bool
	}{
		{"key", Config{Auth: "epoxy", EpoxyPubKey: pub}, false, false},
		{"file", Config{Auth: "epoxy", EpoxyPubKeyFile: file}, false, false},
		{"neither", Config{Auth: "epoxy"}, true, false},
		{"both", Config{Auth: "epoxy", EpoxyPubKey: pub, EpoxyPubKeyFile: file}, true, false},
		{"missing file", Config{Auth: "epoxy", EpoxyPubKeyFile: file + ".no"}, true, false},
		{"not a key", Config{Auth: "epoxy", EpoxyPubKey: "hello"}, true, false},
		{"off", Config{Auth: "off"}, false, true},
		{"off with a key", Config{Auth: "off", EpoxyPubKey: pub}, true, false},
		{"unknown", Config{Auth: "none"}, true, false},
	} {
		v, err := c.cfg.Verifier()
		if (err != nil) != c.wantErr {
			t.Errorf("%s: err %v, want error %v", c.name, err, c.wantErr)
		}
		if err == nil && (v == nil) != c.wantNil {
			t.Errorf("%s: verifier %v, want nil %v", c.name, v, c.wantNil)
		}
	}
}

func Test_LoadConfig_retention(t *testing.T) {
	for _, c := range []struct {
		logDays, jobDays string
		ok               bool
	}{
		{"", "", true}, {"30", "365", true}, {"0", "0", true}, {"30", "0", true}, {"30", "30", true},
		{"400", "365", false}, {"0", "365", false}, {"-1", "365", false},
	} {
		t.Setenv("CONTROLLER_LOG_RETENTION_DAYS", c.logDays)
		t.Setenv("CONTROLLER_JOB_RETENTION_DAYS", c.jobDays)
		if c.logDays == "" {
			os.Unsetenv("CONTROLLER_LOG_RETENTION_DAYS")
			os.Unsetenv("CONTROLLER_JOB_RETENTION_DAYS")
		}
		cfg, err := LoadConfig()
		if (err == nil) != c.ok {
			t.Errorf("log %q, job %q: err %v, want ok %v", c.logDays, c.jobDays, err, c.ok)
		}
		if c.logDays == "" && (cfg.LogRetentionDays != 90 || cfg.JobRetentionDays != 730) {
			t.Errorf("defaults %d/%d, want 90/730", cfg.LogRetentionDays, cfg.JobRetentionDays)
		}
	}
}
