// Package fileset reads a zdapd config directory as resource file sets: each
// *.resource.yml with the files it references. zdapd serves them on its mTLS
// server so that the controller can see, compare and later manage a node's
// resource configuration.
package fileset

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/modfin/zdap/internal"
	"gopkg.in/yaml.v3"
)

// Suffix marks the files that define a resource.
const Suffix = ".resource.yml"

// MaxFileSize bounds a file in a set. Resource files and their scripts are a
// few kilobytes; anything near this is not a script.
const MaxFileSize = 1 << 20

// File is one file of a set.
type File struct {
	// Path is relative to the config directory, with forward slashes.
	Path    string `json:"path"`
	Mode    uint32 `json:"mode"`
	Content []byte `json:"content,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	// Error is why the file could not be read, such as it missing.
	Error string `json:"error,omitempty"`
}

// Set is one resource's files: its *.resource.yml first, then the files it
// references, in a fixed order.
type Set struct {
	// Path is the *.resource.yml's path; it identifies the set, since the
	// resource's name is only known when the file parses.
	Path string `json:"path"`
	// Resource is the name the file gives, empty if it does not parse.
	Resource string `json:"resource,omitempty"`
	Files    []File `json:"files"`
	// Error is why the set is incomplete: the yml does not parse, or a file
	// it references cannot be read.
	Error string `json:"error,omitempty"`
}

// Hash identifies the set's exact content, for telling whether it changed.
func (s Set) Hash() string {
	h := sha256.New()
	for _, f := range s.Files {
		fmt.Fprintf(h, "%s\x00%o\x00%s\x00%s\n", f.Path, f.Mode, f.SHA256, f.Error)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// File returns the file at path, if the set has it.
func (s Set) File(path string) (File, bool) {
	for _, f := range s.Files {
		if f.Path == path {
			return f, true
		}
	}
	return File{}, false
}

// Referenced lists the files a resource's yml names, as written there. These
// are what make up its set besides the yml itself. A new kind of companion
// file, such as pre- and post-restore SQL, is added here when the resource
// format gains a field for it.
//
// Only referenced files are included, rather than everything beside the yml:
// a config directory can hold other things, such as a key a retrieval script
// uses, and those must not leave the node.
func Referenced(r internal.Resource) []string {
	var out []string
	for _, p := range []string{r.Retrieval, r.Creation} {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// RefPath is where a referenced file is in its set: the path as written in
// the yml, relative to the config directory, the way bases resolves it when
// it runs the script.
func RefPath(ref string) string {
	return filepath.ToSlash(filepath.Join(".", ref))
}

// Read reads every resource file set under dir, sorted by path. A set that is
// incomplete carries its error rather than failing the whole read, so one bad
// file does not hide the rest of the node's configuration.
func Read(dir string) ([]Set, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	var ymls []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, Suffix) {
			ymls = append(ymls, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("could not read %s: %w", dir, err)
	}
	sort.Strings(ymls)

	sets := make([]Set, 0, len(ymls))
	for _, y := range ymls {
		sets = append(sets, readSet(root, y))
	}
	return sets, nil
}

func readSet(root, yml string) Set {
	rel, _ := filepath.Rel(root, yml)
	s := Set{Path: filepath.ToSlash(rel)}
	f := readFile(root, rel)
	s.Files = append(s.Files, f)
	if f.Error != "" {
		s.Error = f.Error
		return s
	}

	var r internal.Resource
	if err := yaml.Unmarshal(f.Content, &r); err != nil {
		s.Error = fmt.Sprintf("%s does not parse: %v", s.Path, err)
		return s
	}
	s.Resource = r.Name

	// Resolved as bases resolves them when it runs a script: relative to
	// the config directory, not to the yml's own directory.
	var errs []string
	seen := map[string]bool{s.Path: true}
	for _, ref := range Referenced(r) {
		p := RefPath(ref)
		if seen[p] {
			continue
		}
		seen[p] = true
		f := readFile(root, p)
		s.Files = append(s.Files, f)
		if f.Error != "" {
			errs = append(errs, f.Error)
		}
	}
	if s.Resource == "" {
		errs = append([]string{s.Path + " has no name"}, errs...)
	}
	s.Error = strings.Join(errs, "; ")
	return s
}

// readFile reads rel under root, refusing anything that resolves outside it.
func readFile(root, rel string) File {
	f := File{Path: filepath.ToSlash(rel)}
	if !filepath.IsLocal(rel) {
		f.Error = fmt.Sprintf("%s is outside the config directory", f.Path)
		return f
	}
	abs, err := filepath.EvalSymlinks(filepath.Join(root, rel))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			f.Error = fmt.Sprintf("%s does not exist", f.Path)
		} else {
			f.Error = err.Error()
		}
		return f
	}
	if inside, err := filepath.Rel(root, abs); err != nil || !filepath.IsLocal(inside) {
		f.Error = fmt.Sprintf("%s links outside the config directory", f.Path)
		return f
	}
	info, err := os.Stat(abs)
	if err != nil {
		f.Error = err.Error()
		return f
	}
	if !info.Mode().IsRegular() {
		f.Error = fmt.Sprintf("%s is not a regular file", f.Path)
		return f
	}
	if info.Size() > MaxFileSize {
		f.Error = fmt.Sprintf("%s is %d bytes, more than the %d a resource file may have", f.Path, info.Size(), MaxFileSize)
		return f
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		f.Error = err.Error()
		return f
	}
	sum := sha256.Sum256(b)
	f.Mode, f.Content, f.SHA256 = uint32(info.Mode().Perm()), b, hex.EncodeToString(sum[:])
	return f
}
