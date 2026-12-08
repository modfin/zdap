package fileset

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func Test_Read(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	write(t, filepath.Join(dir, "trade.resource.yml"), "name: postgres-trade\nretrieval: ./trade.retrieval.sh\ncreation: scripts/trade.creation.sh\n", 0o644)
	write(t, filepath.Join(dir, "trade.retrieval.sh"), "#!/bin/sh\necho /dump\n", 0o755)
	write(t, filepath.Join(dir, "scripts", "trade.creation.sh"), "#!/bin/sh\n", 0o755)
	// Not referenced by anything: must not be served.
	write(t, filepath.Join(dir, "backup_service_account_ed25519.txt"), "SECRET", 0o600)
	write(t, filepath.Join(dir, "trade.notes"), "beside the yml, but not referenced", 0o644)

	write(t, filepath.Join(dir, "broken.resource.yml"), "name: [unclosed\n", 0o644)
	write(t, filepath.Join(dir, "escape.resource.yml"), "name: escape\nretrieval: ../etc/passwd\ncreation: ./link.sh\n", 0o644)
	write(t, filepath.Join(outside, "target.sh"), "outside", 0o755)
	if err := os.Symlink(filepath.Join(outside, "target.sh"), filepath.Join(dir, "link.sh")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "missing.resource.yml"), "name: missing\nretrieval: ./gone.sh\n", 0o644)

	sets, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]Set{}
	var all []string
	for _, s := range sets {
		byPath[s.Path] = s
		for _, f := range s.Files {
			all = append(all, string(f.Content))
		}
	}
	if len(sets) != 4 {
		t.Fatalf("%d sets, want 4", len(sets))
	}
	for _, c := range all {
		if strings.Contains(c, "SECRET") || strings.Contains(c, "not referenced") || c == "outside" {
			t.Errorf("served a file nothing references or one outside the directory: %q", c)
		}
	}

	trade := byPath["trade.resource.yml"]
	if trade.Error != "" || trade.Resource != "postgres-trade" {
		t.Fatalf("trade = %+v", trade)
	}
	var paths []string
	for _, f := range trade.Files {
		paths = append(paths, f.Path)
	}
	if got := strings.Join(paths, ","); got != "trade.resource.yml,trade.retrieval.sh,scripts/trade.creation.sh" {
		t.Errorf("trade files = %s", got)
	}
	if f, _ := trade.File("trade.retrieval.sh"); f.Mode != 0o755 || f.SHA256 == "" {
		t.Errorf("retrieval = %+v", f)
	}

	if s := byPath["broken.resource.yml"]; !strings.Contains(s.Error, "does not parse") || len(s.Files) != 1 {
		t.Errorf("broken = %+v", s)
	}
	if s := byPath["escape.resource.yml"]; !strings.Contains(s.Error, "outside the config directory") || !strings.Contains(s.Error, "links outside") {
		t.Errorf("escape = %q", s.Error)
	}
	if s := byPath["missing.resource.yml"]; !strings.Contains(s.Error, "gone.sh does not exist") {
		t.Errorf("missing = %q", s.Error)
	}

	// The hash follows content.
	h := trade.Hash()
	write(t, filepath.Join(dir, "trade.retrieval.sh"), "#!/bin/sh\necho /other\n", 0o755)
	again, _ := Read(dir)
	for _, s := range again {
		if s.Path == trade.Path && s.Hash() == h {
			t.Error("the set's hash did not change with a script")
		}
	}
}
