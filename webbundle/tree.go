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

	"github.com/cplieger/go/httpserver/v2"
)

const gitignore = ".gitignore"

// tree is Out, opened for the build.
type tree struct {
	root *os.Root
	dir  string
}

// newTree clears Out but its .gitignore, making Out when it is missing, and
// opens it. An Out holding a .go file is refused before anything is removed:
// it is a package's source directory, not a tree of its own. bundle.json goes
// first, so a clear that fails part way leaves none listing removed files.
func newTree(out string) (*tree, error) {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, fmt.Errorf("webbundle: %w", err)
	}
	if err := checkClearable(out); err != nil {
		return nil, err
	}
	if err := os.Remove(filepath.Join(out, httpserver.BundlePath)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("webbundle: clear Config.Out: %w", err)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		return nil, fmt.Errorf("webbundle: %w", err)
	}
	for _, e := range entries {
		if e.Name() == gitignore {
			continue
		}
		if rerr := os.RemoveAll(filepath.Join(out, e.Name())); rerr != nil {
			return nil, fmt.Errorf("webbundle: clear Config.Out: %w", rerr)
		}
	}
	root, err := os.OpenRoot(out)
	if err != nil {
		return nil, fmt.Errorf("webbundle: %w", err)
	}
	return &tree{root: root, dir: out}, nil
}

// checkClearable refuses an Out holding a .go file at any depth, or a
// .gitignore that is not a regular file.
func checkClearable(out string) error {
	if info, err := os.Lstat(filepath.Join(out, gitignore)); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("webbundle: %s is not a regular file", filepath.Join(out, gitignore))
	}
	return filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("webbundle: %w", err)
		}
		if !d.IsDir() && strings.EqualFold(filepath.Ext(p), ".go") {
			rel, _ := filepath.Rel(out, p)
			return fmt.Errorf("webbundle: Config.Out %s holds %s, a .go file; Build clears Out, so it is a directory of its own", out, filepath.ToSlash(rel))
		}
		return nil
	})
}

// write writes one file at name, a slash path, under the tree.
func (t *tree) write(name string, body []byte) error {
	if dir := path.Dir(name); dir != "." {
		if err := t.root.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("webbundle: %w", err)
		}
	}
	if err := t.root.WriteFile(name, body, 0o644); err != nil {
		return fmt.Errorf("webbundle: %w", err)
	}
	return nil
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
		if err != nil || d.IsDir() || name == gitignore {
			return err
		}
		if !strings.HasPrefix(name, licensesDir) && types[path.Ext(name)] == "" {
			return fmt.Errorf("webbundle: the build wrote %s, whose extension httpserver does not serve", name)
		}
		body, err := fs.ReadFile(t.root.FS(), name)
		if err != nil {
			return err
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
