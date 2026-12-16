package webbundle

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cplieger/go/httpserver/v3"
)

const licensesDir = "licenses/"

// noticeFamilies are the names cplieger/ci configs/collect-licenses.sh
// copies for a Go module (copy_files, and the main module's
// THIRD_PARTY_NOTICES.md). A notice-named file of a source type is code,
// not a notice: the script's .go exclusion, widened to every extension
// esbuild loads here (notice.ts, NOTICE.css). A .go file under licenses/
// would also make the next build refuse Out.
var (
	noticeFamilies = []string{"LICENSE", "LICENCE", "COPYING", "NOTICE", "THIRD_PARTY_NOTICES"}
	codeExts       = codeExtensions()
)

func codeExtensions() map[string]bool {
	exts := map[string]bool{}
	for _, e := range []string{".go", ".js", ".mjs", ".cjs", ".jsx", ".ts", ".mts", ".cts", ".tsx", ".css", ".json", ".map"} {
		exts[strings.ToUpper(e)] = true
	}
	for e := range fileLoaders() {
		exts[strings.ToUpper(e)] = true
	}
	return exts
}

func isNotice(name string) bool {
	upper := strings.ToUpper(name)
	hasPrefix := func(p string) bool { return strings.HasPrefix(upper, p) }
	return slices.ContainsFunc(noticeFamilies, hasPrefix) && !codeExts[path.Ext(upper)]
}

// notice is one notice file of a package.
type notice struct {
	name string // its slash path inside the package
	body []byte
}

// fontExts are the font types the bundle can hold (httpserver's font/
// types), each of which must ship with a notice: a font licence such as the
// OFL requires its text with every copy.
var fontExts = fontExtensions()

func fontExtensions() map[string]bool {
	exts := map[string]bool{}
	for ext, ct := range httpserver.ContentTypes() {
		if strings.HasPrefix(ct, "font/") {
			exts[strings.ToUpper(ext)] = true
		}
	}
	return exts
}

// writeNotices copies each bundled package version's notice files to
// licenses/<package>@<version>/ and those of the app's own bundled files to
// licenses/<path under Src>, then writes licenses/index.txt, one sorted line
// per directory ("<package> <version>" or "./<path under Src>"). A notice
// beside bundled files keeps its path inside the package (fonts/LICENSE-x),
// since it covers those files only. A package root with no notice file, or
// an own font with none on its path, fails the build.
func writeNotices(t *tree, src string, pkgs packageRoots, own map[string]bool) error {
	owned, err := ownNotices(src, own)
	if err != nil || len(pkgs) == 0 && len(owned) == 0 {
		return err
	}
	written := map[string][]byte{}
	index, err := writePackageNotices(t, src, pkgs, written)
	if err != nil {
		return err
	}
	for _, n := range owned {
		p := licensesDir + n.name
		if _, ok := written[p]; ok {
			return fmt.Errorf("webbundle: notice %s under Src and a bundled package's notice are both %s", n.name, p)
		}
		if err := t.write(p, n.body); err != nil {
			return err
		}
		index = append(index, "./"+n.name)
	}
	slices.Sort(index)
	index = slices.Compact(index)
	return t.write(licensesDir+"index.txt", []byte(strings.Join(index, "\n")+"\n"))
}

// writePackageNotices writes every package version's notices and returns
// their index lines.
func writePackageNotices(t *tree, src string, pkgs packageRoots, written map[string][]byte) ([]string, error) {
	var index []string
	for _, name := range slices.Sorted(maps.Keys(pkgs)) {
		for _, root := range slices.Sorted(maps.Keys(pkgs[name])) {
			version, notices, err := readNotices(name, src, root, pkgs[name][root])
			if err != nil {
				return nil, err
			}
			index = append(index, name+" "+version)
			if err := writeVersionNotices(t, name+"@"+version, notices, written); err != nil {
				return nil, err
			}
		}
	}
	return index, nil
}

// ownNotices reads the notice files in the folder of each file in own, a
// slash path under src, and in each folder above it up to src, sorted by
// path. A font with none on its path is refused.
func ownNotices(src string, own map[string]bool) ([]notice, error) {
	if len(own) == 0 {
		return nil, nil
	}
	root, err := os.OpenRoot(src)
	if err != nil {
		return nil, fmt.Errorf("webbundle: notices under Src: %w", osErr(err))
	}
	defer root.Close()
	dirs := noticeDirs{root: root, read: map[string][]notice{}}
	for _, f := range slices.Sorted(maps.Keys(own)) {
		covered, err := dirs.onPath(f)
		if err != nil {
			return nil, fmt.Errorf("webbundle: notices under Src: %w", err)
		}
		if !covered && fontExts[strings.ToUpper(path.Ext(f))] {
			return nil, fmt.Errorf("webbundle: bundled font %s has no LICENSE, LICENCE, COPYING, NOTICE or THIRD_PARTY_NOTICES file in its folder or a folder above it under Src", f)
		}
	}
	slices.SortFunc(dirs.all, func(a, b notice) int { return strings.Compare(a.name, b.name) })
	return dirs.all, nil
}

// noticeDirs reads each folder's notices once.
type noticeDirs struct {
	root *os.Root
	read map[string][]notice // by folder
	all  []notice
}

// onPath reads the notices of file f's folder and of each folder above it
// up to the root, and reports whether any of them holds one.
func (n *noticeDirs) onPath(f string) (bool, error) {
	covered := false
	for d := path.Dir(f); ; d = path.Dir(d) {
		found, ok := n.read[d]
		if !ok {
			var err error
			if found, err = dirNotices(n.root, ".", d); err != nil {
				return false, err
			}
			n.read[d] = found
			n.all = append(n.all, found...)
		}
		covered = covered || len(found) > 0
		if d == "." {
			return covered, nil
		}
	}
}

// writeVersionNotices writes notices under licenses/<dir>/. written holds
// every notice already written by its path: pnpm installs one version once
// per set of peers, and those copies carry the same files, so a second copy
// is skipped and one whose bytes differ (a patched package) is refused.
func writeVersionNotices(t *tree, dir string, notices []notice, written map[string][]byte) error {
	for _, n := range notices {
		p := licensesDir + dir + "/" + n.name
		prev, ok := written[p]
		switch {
		case ok && !bytes.Equal(prev, n.body):
			return fmt.Errorf("webbundle: two copies of %s carry different %s files", dir, n.name)
		case ok:
			continue
		}
		written[p] = n.body
		if err := t.write(p, n.body); err != nil {
			return err
		}
	}
	return nil
}

// readNotices reads the version of the package name rooted at at, a slash
// path under src, and the notice files in each of dirs, refusing a package
// whose root has none.
func readNotices(name, src, at string, dirs map[string]bool) (string, []notice, error) {
	root, err := os.OpenRoot(filepath.Join(src, filepath.FromSlash(at)))
	if err != nil {
		return "", nil, fmt.Errorf("webbundle: notices of %s: %s: %w", name, at, osErr(err))
	}
	defer root.Close()
	version, err := packageVersion(root, name, at)
	if err != nil {
		return "", nil, err
	}
	var notices []notice
	for _, d := range slices.Sorted(maps.Keys(dirs)) {
		found, err := dirNotices(root, at, d)
		if err != nil {
			return "", nil, fmt.Errorf("webbundle: notices of %s: %w", name, err)
		}
		if d == "." && len(found) == 0 {
			return "", nil, fmt.Errorf("webbundle: bundled package %s %s ships no LICENSE, LICENCE, COPYING, NOTICE or THIRD_PARTY_NOTICES file at its root", name, version)
		}
		notices = append(notices, found...)
	}
	return version, notices, nil
}

// dirNotices reads the notice files in dir, a slash path inside root, whose
// own path under Src is at; an error names its file by its path under Src.
func dirNotices(root *os.Root, at, dir string) ([]notice, error) {
	entries, err := fs.ReadDir(root.FS(), dir)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path.Join(at, dir), osErr(err))
	}
	var notices []notice
	for _, e := range entries {
		if !isNotice(e.Name()) {
			continue
		}
		p := path.Join(dir, e.Name())
		// Stat follows a symlink, as the script's [ -f ] does; the root keeps
		// it inside the package.
		info, err := root.Stat(p)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path.Join(at, p), osErr(err))
		}
		if !info.Mode().IsRegular() {
			continue
		}
		body, err := root.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path.Join(at, p), osErr(err))
		}
		notices = append(notices, notice{name: p, body: body})
	}
	return notices, nil
}

func packageVersion(root *os.Root, name, at string) (string, error) {
	raw, err := root.ReadFile("package.json")
	if err != nil {
		return "", fmt.Errorf("webbundle: bundled package %s: %s: %w", name, path.Join(at, "package.json"), osErr(err))
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		return "", fmt.Errorf("webbundle: bundled package %s: package.json: %w", name, err)
	}
	switch {
	case pkg.Version == "":
		return "", fmt.Errorf("webbundle: bundled package %s: package.json has no version", name)
	case !versionSegment(pkg.Version):
		return "", fmt.Errorf("webbundle: bundled package %s: package.json's version %q is not a semver version", name, pkg.Version)
	}
	return pkg.Version, nil
}

// versionSegment reports whether v holds only semver's characters (digits,
// letters, '.', '-' and '+') and starts with a digit, so it names one
// licenses/ directory and one index line.
func versionSegment(v string) bool {
	if v == "" || v[0] < '0' || v[0] > '9' {
		return false
	}
	for _, r := range v {
		if (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && r != '.' && r != '-' && r != '+' {
			return false
		}
	}
	return true
}
