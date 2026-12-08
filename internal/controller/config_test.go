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
