package httpserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
)

// BundlePath is the manifest's path at the root of a bundle tree.
const BundlePath = "bundle.json"

// BundleKind is how a bundle entry was built.
type BundleKind string

// The kinds a bundler writes.
const (
	BundleModule  BundleKind = "module"  // ESM with shared chunks
	BundleClassic BundleKind = "classic" // a self-contained script: the prepaint, a worker host
	BundleStyle   BundleKind = "style"   // CSS
)

// Bundle is the manifest a bundler writes at BundlePath: every file it wrote,
// by its path in the tree, with its SHA-256 in lowercase hex, and every entry
// it built. SPA serves only the files it lists. Pages is the page table of an
// app whose bundler knows its pages; SPA takes it in place of SPAConfig.Pages.
type Bundle struct {
	Files   map[string]string `json:"files"`
	Entries []BundleEntry     `json:"entries"`
	Pages   []Page            `json:"pages,omitempty"`
}

// BundleEntry is one built entry: its logical name ("app" for "/app.js" or
// "/app.css" in a shell), its kind and its hashed path in the tree. A Stable
// entry keeps one URL across builds, such as a service worker's: its Path is
// an unhashed .js file at the tree root, which SPA serves no-cache.
type BundleEntry struct {
	Name   string     `json:"name"`
	Kind   BundleKind `json:"kind"`
	Path   string     `json:"path"`
	Stable bool       `json:"stable,omitempty"`
}

// ReadBundle reads fsys's manifest; found is false with a nil error when fsys
// is nil or holds no BundlePath (unbuilt). A manifest that does not read,
// decode or check is an error. Each listed path is a regular file in fsys with
// no dot segment: a root .html shell, a stable entry's root .js file, or a
// file under assets/ or licenses/. Each entry's logical
// path is unique and its Path is a listed file, under assets/ unless Stable.
// The error names a listed file by its place among all files keys in sorted
// order and an entry by its place in Entries, both from 1, never a path, a
// name or a hash.
func ReadBundle(fsys fs.FS) (Bundle, bool, error) {
	if fsys == nil {
		return Bundle{}, false, nil
	}
	raw, err := fs.ReadFile(fsys, BundlePath)
	if errors.Is(err, fs.ErrNotExist) {
		return Bundle{}, false, nil
	}
	if err != nil {
		return Bundle{}, false, fsError("httpserver: "+BundlePath+" does not read", err)
	}
	var b Bundle
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		return Bundle{}, false, fmt.Errorf("httpserver: %s does not decode as a manifest", BundlePath)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Bundle{}, false, fmt.Errorf("httpserver: %s holds data after its object", BundlePath)
	}
	if b.Files == nil {
		b.Files = map[string]string{}
	}
	if err := checkBundleFiles(fsys, b.Files, stablePaths(b.Entries)); err != nil {
		return Bundle{}, false, err
	}
	if err := checkBundleEntries(b); err != nil {
		return Bundle{}, false, err
	}
	return b, true, nil
}

func stablePaths(entries []BundleEntry) map[string]bool {
	stable := make(map[string]bool)
	for _, e := range entries {
		if e.Stable {
			stable[e.Path] = true
		}
	}
	return stable
}

// stablePath reports whether p is where a stable entry may sit: one .js file
// at the tree root.
func stablePath(p string) bool {
	return !strings.Contains(p, "/") && path.Ext(p) == jsExt
}

func checkBundleFiles(fsys fs.FS, files map[string]string, stable map[string]bool) error {
	for i, p := range slices.Sorted(maps.Keys(files)) {
		file := bundleFile(i)
		if err := checkBundlePath(p, stable[p]); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		if !sha256Hex(files[p]) {
			return errors.New(file + ": its hash is not a lowercase hex SHA-256")
		}
		info, err := fs.Stat(fsys, p)
		if err != nil {
			return fsError(file+" does not stat", err)
		}
		if !info.Mode().IsRegular() {
			return errors.New(file + " is not a regular file")
		}
	}
	return nil
}

// bundleFile names the file at index i of all the manifest's files keys in
// sorted order, counted from 1.
func bundleFile(i int) string {
	return fmt.Sprintf("httpserver: %s file %d in path order", BundlePath, i+1)
}

func checkBundlePath(p string, stable bool) error {
	if !fs.ValidPath(p) || p == "." {
		return errors.New("not a path in the tree")
	}
	if hasDotSegment(p) {
		return errors.New("a segment starts with a dot")
	}
	top, _, nested := strings.Cut(p, "/")
	switch {
	case !nested:
		if path.Ext(p) != htmlExt && (!stable || !stablePath(p)) {
			return errors.New("a file at the root must be an .html shell or a stable entry's .js file")
		}
	case top != "assets" && top != "licenses":
		return errors.New("a nested file is under assets/ or licenses/")
	}
	return nil
}

func checkBundleEntries(b Bundle) error {
	seen := make(map[string]int, len(b.Entries)) // logical path to its entry's place
	for i, e := range b.Entries {
		entry := fmt.Sprintf("httpserver: %s entry %d", BundlePath, i+1)
		var logical string
		switch e.Kind {
		case BundleModule, BundleClassic:
			logical = "/" + e.Name + ".js"
		case BundleStyle:
			logical = "/" + e.Name + ".css"
		default:
			return errors.New(entry + ": its kind is not module, classic or style")
		}
		switch {
		case e.Name == "":
			return errors.New(entry + " has no name")
		case seen[logical] != 0:
			return fmt.Errorf("%s builds the same logical path as entry %d", entry, seen[logical])
		case e.Stable && !stablePath(e.Path):
			return errors.New(entry + " is stable, so its path must be one .js file at the root")
		case !e.Stable && !strings.HasPrefix(e.Path, "assets/"):
			return errors.New(entry + " is not stable, so its path must be under assets/")
		}
		if _, ok := b.Files[e.Path]; !ok {
			return errors.New(entry + "'s path is not a file the manifest lists")
		}
		seen[logical] = i + 1
	}
	return nil
}

func sha256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// hasDotSegment reports whether a slash-separated path has a segment starting
// with ".", which SPA never serves.
func hasDotSegment(p string) bool {
	for seg := range strings.SplitSeq(p, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}
