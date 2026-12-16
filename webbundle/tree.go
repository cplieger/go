package webbundle

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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

const gitignore = ".gitignore"

// tree is Out, opened for the build.
type tree struct {
	root *os.Root
	dir  string
	keep string // the name of Out's entry that is Out/.gitignore; "" is none
}

// newTree clears Out but its .gitignore, making Out when it is missing, and
// opens it. checkClearable runs before anything is removed: an Out it
// refuses is not a tree of its own.
// bundle.json goes first, so a clear that fails part way leaves none
// listing removed files.
func newTree(out string) (*tree, error) {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, fmt.Errorf("webbundle: Config.Out: %w", osErr(err))
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		return nil, fmt.Errorf("webbundle: Config.Out: %w", osErr(err))
	}
	keep, err := keepFile(out, entries)
	if err != nil {
		return nil, err
	}
	if cerr := checkClearable(out); cerr != nil {
		return nil, cerr
	}
	if rerr := os.RemoveAll(filepath.Join(out, httpserver.BundlePath)); rerr != nil {
		return nil, fmt.Errorf("webbundle: clear Config.Out %s: %w", httpserver.BundlePath, osErr(rerr))
	}
	for _, e := range entries {
		if e.Name() == keep {
			continue
		}
		if rerr := os.RemoveAll(filepath.Join(out, e.Name())); rerr != nil {
			return nil, fmt.Errorf("webbundle: clear Config.Out %s: %w", e.Name(), osErr(rerr))
		}
	}
	root, err := os.OpenRoot(out)
	if err != nil {
		return nil, fmt.Errorf("webbundle: Config.Out: %w", osErr(err))
	}
	return &tree{root: root, dir: out, keep: keep}, nil
}

// keepFile returns the name of the entry of Out that Out/.gitignore opens,
// refusing one that is not a regular file: the exact name, else, on a
// case-insensitive volume, the entry of another case that is the same file,
// so the clear and bundle.json skip the file the check passed.
func keepFile(out string, entries []fs.DirEntry) (string, error) {
	p := filepath.Join(out, gitignore)
	info, err := os.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("webbundle: Config.Out %s: %w", gitignore, osErr(err))
	case !info.Mode().IsRegular():
		return "", fmt.Errorf("webbundle: Config.Out %s is not a regular file", gitignore)
	case slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == gitignore }):
		return gitignore, nil
	}
	for _, e := range entries {
		if !strings.EqualFold(e.Name(), gitignore) {
			continue
		}
		alias, lerr := os.Lstat(filepath.Join(out, e.Name()))
		if lerr != nil {
			return "", fmt.Errorf("webbundle: Config.Out %s: %w", e.Name(), osErr(lerr))
		}
		if os.SameFile(info, alias) {
			return e.Name(), nil
		}
	}
	return gitignore, nil
}

// checkClearable refuses an Out holding, at any depth, a .go file, a .git
// directory or gitfile, or a directory on another device than Out's.
func checkClearable(out string) error {
	top, err := os.Stat(out)
	if err != nil {
		return fmt.Errorf("webbundle: Config.Out: %w", osErr(err))
	}
	return filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		rel := fromDir(out, p)
		if err != nil {
			return fmt.Errorf("webbundle: Config.Out %s: %w", rel, osErr(err))
		}
		var info fs.FileInfo
		switch {
		case p != out && strings.EqualFold(d.Name(), ".git"):
			return fmt.Errorf("webbundle: Config.Out holds %s, a Git checkout; Build clears Out, so it is a directory of its own", rel)
		case !d.IsDir():
			if strings.EqualFold(filepath.Ext(p), ".go") {
				return fmt.Errorf("webbundle: Config.Out holds %s, a .go file; Build clears Out, so it is a directory of its own", rel)
			}
		default:
			if info, err = d.Info(); err != nil {
				return fmt.Errorf("webbundle: Config.Out %s: %w", rel, osErr(err))
			}
			if !sameDevice(top, info) {
				return fmt.Errorf("webbundle: Config.Out holds %s, a mount point; Build clears Out, so it holds none", rel)
			}
		}
		return nil
	})
}

// write writes one file at name, a slash path, under the tree.
func (t *tree) write(name string, body []byte) error {
	if dir := path.Dir(name); dir != "." {
		if err := t.root.MkdirAll(dir, 0o755); err != nil {
			return treeErr(dir, err)
		}
	}
	if err := t.root.WriteFile(name, body, 0o644); err != nil {
		return treeErr(name, err)
	}
	return nil
}

// treeErr names the file of err, a call's error about name in the tree,
// reduced by osErr; a nil err stays nil.
func treeErr(name string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("webbundle: Config.Out %s: %w", name, osErr(err))
}

// writeHashed writes body as assets/<stem>-<hash><ext>, the hash being the
// first 8 bytes of its SHA-256 in hex, and returns that path. The same
// bytes written twice under one stem and extension are one file; other
// bytes whose name and 8-byte hash prefix match are refused, never written
// over.
func (t *tree) writeHashed(stem, ext string, body []byte) (string, error) {
	sum := sha256.Sum256(body)
	name := "assets/" + stem + "-" + hex.EncodeToString(sum[:8]) + ext
	if have, err := t.root.ReadFile(name); err == nil {
		if bytes.Equal(have, body) {
			return name, nil
		}
		return "", fmt.Errorf("webbundle: two files are %s", name)
	}
	return name, t.write(name, body)
}

// manifest writes bundle.json, listing every file in the tree but itself and
// .gitignore with its SHA-256, and returns every file's path, sorted. It
// refuses a tree over maxOutput, a file outside licenses/ whose extension
// httpserver does not serve (SPA serves every notice as text), and a tree
// httpserver.ReadBundle refuses.
func (t *tree) manifest(entries []httpserver.BundleEntry) ([]string, error) {
	files := map[string]string{}
	var total int64
	types := httpserver.ContentTypes()
	err := fs.WalkDir(t.root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || name == t.keep {
			return treeErr(name, err)
		}
		if !strings.HasPrefix(name, licensesDir) && types[path.Ext(name)] == "" {
			return fmt.Errorf("webbundle: the build wrote %s, whose extension httpserver does not serve", name)
		}
		body, err := fs.ReadFile(t.root.FS(), name)
		if err != nil {
			return treeErr(name, err)
		}
		if total += int64(len(body)); total > maxOutput {
			return fmt.Errorf("webbundle: the build writes more than %d MiB", maxOutput>>20)
		}
		sum := sha256.Sum256(body)
		files[name] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(httpserver.Bundle{Files: files, Entries: entries}); err != nil {
		return nil, fmt.Errorf("webbundle: %s: %w", httpserver.BundlePath, err)
	}
	if err := t.write(httpserver.BundlePath, b.Bytes()); err != nil {
		return nil, err
	}
	if _, _, err := httpserver.ReadBundle(t.root.FS()); err != nil {
		return nil, fmt.Errorf("webbundle: httpserver.SPA would refuse the built tree: %w", err)
	}
	names := append(slices.Collect(maps.Keys(files)), httpserver.BundlePath)
	slices.Sort(names)
	return names, nil
}
