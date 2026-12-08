// Package sharing decides which instances produce the same base for a
// resource, and so share its configuration: bases flow between them whatever
// mode they are in (zdap-controller.md, instance modes).
package sharing

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/modfin/zdap/internal"
	"github.com/modfin/zdap/internal/fileset"
	"gopkg.in/yaml.v3"
)

// Parse reads a set's resource definition. ok is false when the set has no
// yml that parses.
func Parse(s fileset.Set) (r internal.Resource, ok bool) {
	if len(s.Files) == 0 || s.Files[0].Error != "" {
		return r, false
	}
	if err := yaml.Unmarshal(s.Files[0].Content, &r); err != nil {
		return r, false
	}
	return r, true
}

// DefinitionKey identifies a set's whole definition: everything but cron and
// replicate_to, which differ between the instances that build a resource and
// the ones that only receive it, and which the controller generates in managed
// mode. Two sets with the same base key and different definition keys build
// the same base but differ in how it is cloned, such as clone_pool or
// clone_params.
func DefinitionKey(s fileset.Set) string {
	r, ok := Parse(s)
	if !ok || s.Error != "" {
		return ""
	}
	r.Cron, r.ReplicateTo = "", nil
	return key(s, r, r)
}

// BaseKey identifies what a set's base is built from: the parts that shape a
// base -- retrieval, creation, docker and restore_params -- and nothing else.
// Two instances whose sets have the same key for a resource produce the same
// base. Clone settings, alias, cron and replicate_to can differ under one key.
//
// The scripts count by content, not by path: the same script under another
// name builds the same base, and an edited script under the same name does
// not. The key is empty when it cannot be known, because the set is
// incomplete.
func BaseKey(s fileset.Set) string {
	r, ok := Parse(s)
	if !ok || s.Error != "" {
		return ""
	}
	return key(s, r, struct {
		Docker        internal.Docker
		RestoreParams internal.ContainerParams
	}{r.Docker, r.RestoreParams})
}

// key hashes parts of a resource with the content of its scripts.
func key(s fileset.Set, r internal.Resource, parts any) string {
	b, err := json.Marshal(struct {
		Retrieval, Creation string
		Parts               any
	}{scriptHash(s, r.Retrieval), scriptHash(s, r.Creation), parts})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// scriptHash is a referenced script's content hash; scripts count by content,
// not by path.
func scriptHash(s fileset.Set, ref string) string {
	if ref == "" {
		return ""
	}
	f, ok := s.File(fileset.RefPath(ref))
	if !ok {
		return "missing"
	}
	return f.SHA256
}

// Roles returns a set's files by what they are -- "resource.yml",
// "retrieval", "creation" -- so sets that name their scripts differently can
// be compared file by file.
func Roles(s fileset.Set) map[string]fileset.File {
	out := map[string]fileset.File{}
	if len(s.Files) > 0 {
		out["resource.yml"] = s.Files[0]
	}
	r, ok := Parse(s)
	if !ok {
		return out
	}
	for role, ref := range map[string]string{"retrieval": r.Retrieval, "creation": r.Creation} {
		if ref == "" {
			continue
		}
		if f, ok := s.File(fileset.RefPath(ref)); ok {
			out[role] = f
		}
	}
	return out
}

// RoleOrder is the order Roles' files are shown in.
var RoleOrder = []string{"resource.yml", "retrieval", "creation"}
