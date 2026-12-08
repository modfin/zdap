package sharing

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/modfin/zdap/internal/fileset"
)

func file(path, content string) fileset.File {
	sum := sha256.Sum256([]byte(content))
	return fileset.File{Path: path, Content: []byte(content), SHA256: hex.EncodeToString(sum[:])}
}

func set(yml, retrievalPath, retrieval string) fileset.Set {
	return fileset.Set{Path: "t.resource.yml", Resource: "t", Files: []fileset.File{
		file("t.resource.yml", yml), file(retrievalPath, retrieval),
	}}
}

const base = "name: t\nretrieval: ./r.sh\ndocker:\n  image: postgres:18\nrestore_params:\n  cmd: [-cwal_level=minimal]\n"

func Test_BaseKey(t *testing.T) {
	a := BaseKey(set(base, "r.sh", "echo /dump"))
	if a == "" {
		t.Fatal("no key for a complete set")
	}
	same := map[string]fileset.Set{
		"clone settings": set(base+"clone_pool:\n  min_clones: 2\nclone_params:\n  cmd: [-F]\nalias: x\n", "r.sh", "echo /dump"),
		"cron":           set(base+"cron: 00 1 * * *\nreplicate_to: [10.0.0.2]\n", "r.sh", "echo /dump"),
		"script name":    set("name: t\nretrieval: other.sh\ndocker:\n  image: postgres:18\nrestore_params:\n  cmd: [-cwal_level=minimal]\n", "other.sh", "echo /dump"),
	}
	for what, s := range same {
		if BaseKey(s) != a {
			t.Errorf("a different %s changed the base key", what)
		}
	}
	differ := map[string]fileset.Set{
		"script content": set(base, "r.sh", "echo /other"),
		"image":          set("name: t\nretrieval: ./r.sh\ndocker:\n  image: postgres:17\nrestore_params:\n  cmd: [-cwal_level=minimal]\n", "r.sh", "echo /dump"),
		"restore_params": set("name: t\nretrieval: ./r.sh\ndocker:\n  image: postgres:18\n", "r.sh", "echo /dump"),
	}
	for what, s := range differ {
		if BaseKey(s) == a {
			t.Errorf("a different %s kept the base key", what)
		}
	}
	broken := set(base, "r.sh", "echo /dump")
	broken.Error = "r.sh does not exist"
	if BaseKey(broken) != "" {
		t.Error("an incomplete set has a key")
	}
}

func Test_DefinitionKey(t *testing.T) {
	a := DefinitionKey(set(base, "r.sh", "echo /dump"))
	if DefinitionKey(set(base+"cron: 00 1 * * *\nreplicate_to: [10.0.0.2]\n", "r.sh", "echo /dump")) != a {
		t.Error("cron or replicate_to changed the definition key")
	}
	clone := set(base+"clone_pool:\n  min_clones: 2\n", "r.sh", "echo /dump")
	if DefinitionKey(clone) == a {
		t.Error("a clone pool did not change the definition key")
	}
	if BaseKey(clone) != BaseKey(set(base, "r.sh", "echo /dump")) {
		t.Error("a clone pool changed the base key")
	}
}

func Test_Roles(t *testing.T) {
	r := Roles(set(base, "r.sh", "echo /dump"))
	if r["resource.yml"].Path != "t.resource.yml" || r["retrieval"].Path != "r.sh" {
		t.Errorf("roles = %+v", r)
	}
	if _, ok := r["creation"]; ok {
		t.Error("a creation role without a creation script")
	}
}
