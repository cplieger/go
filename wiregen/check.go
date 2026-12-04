package wiregen

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// DriftKind says how a file on disk differs from what Generate writes.
type DriftKind uint8

const (
	// DriftStale is a file Generate writes whose content differs.
	DriftStale DriftKind = iota + 1
	// DriftMissing is a file Generate writes that does not exist.
	DriftMissing
	// DriftExtra is a file in the TS directory that opens with the run's
	// header comment and that Generate does not write.
	DriftExtra
)

func (k DriftKind) String() string {
	switch k {
	case DriftStale:
		return "stale"
	case DriftMissing:
		return "missing"
	case DriftExtra:
		return "extra"
	}
	return fmt.Sprintf("DriftKind(%d)", uint8(k))
}

// Drift is one file that a Generate with the same registry and options
// would write, rewrite or leave behind.
type Drift struct {
	// File is a TS file's path under the WithTSDir directory as given, and
	// any other file's path with its symlinks resolved.
	File string
	Kind DriftKind
}

func (d Drift) String() string { return d.File + ": " + d.Kind.String() }

// Check renders what Generate would write with the same options, in memory,
// and lists each file on disk that differs, sorted by file then kind; no
// drift is an empty list. It writes nothing. A TS or OpenAPI file is compared
// byte for byte. The deadset edges file is compared by its edges under
// wiregen/ alone, so its description, its hand-written edges and its layout
// may differ, and a copy of it in another tree checks as the original. Check
// refuses what Generate refuses, and an output path holding something other
// than a regular file.
func (r *Registry) Check(ctx context.Context, opts ...Option) ([]Drift, error) {
	if r == nil || ctx == nil {
		return nil, errors.New("wiregen: Check needs a non-nil Registry and context")
	}
	g, files, err := r.render(ctx, opts)
	if err != nil {
		return nil, err
	}
	return g.drift(ctx, files)
}

// drift compares the rendered files with the files on disk.
func (g *generator) drift(ctx context.Context, files []genFile) ([]Drift, error) {
	root, err := os.OpenRoot(g.o.tsDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		root = nil
	case err != nil:
		return nil, fmt.Errorf("wiregen: open %s: %w", g.o.tsDir, err)
	default:
		defer root.Close()
	}
	var drift []Drift
	for _, f := range files {
		d, err := g.compare(root, f)
		if err != nil {
			return nil, err
		}
		if d.Kind != 0 {
			drift = append(drift, d)
		}
	}
	if root != nil {
		extra, err := g.extras(ctx, root, files)
		if err != nil {
			return nil, err
		}
		drift = append(drift, extra...)
	}
	slices.SortFunc(drift, func(a, b Drift) int { return cmp.Or(strings.Compare(a.File, b.File), cmp.Compare(a.Kind, b.Kind)) })
	return drift, nil
}

// compare reads f's file on disk, through root for a TS file, and answers
// its drift, Kind zero when there is none.
func (g *generator) compare(root *os.Root, f genFile) (Drift, error) {
	d := Drift{File: f.name}
	stat := func() (fs.FileInfo, error) { return os.Stat(f.name) }
	open := func() (*os.File, error) { return os.Open(f.name) }
	if f.ts {
		d.File = filepath.Join(g.o.tsDir, f.name)
		if root == nil {
			d.Kind = DriftMissing
			return d, nil
		}
		stat = func() (fs.FileInfo, error) { return root.Stat(f.name) }
		open = func() (*os.File, error) { return root.Open(f.name) }
	}
	// One byte past the expected content is enough to call a file stale.
	limit := int64(len(f.content)) + 1
	if f.role == roleDeadsetEdges {
		limit = edgesMaxBytes + 1
	}
	data, ok, err := readRegular(stat, open, limit)
	switch {
	case err != nil:
		return Drift{}, fmt.Errorf("wiregen: check the %s file %s: %w", f.role, d.File, err)
	case !ok:
		d.Kind = DriftMissing
	case f.role == roleDeadsetEdges && int64(len(data)) == limit:
		return Drift{}, overEdgesCap(d.File)
	case f.role == roleDeadsetEdges && !sameEdges(data, g.edges):
		d.Kind = DriftStale
	case f.role != roleDeadsetEdges && string(data) != f.content:
		d.Kind = DriftStale
	}
	return d, nil
}

// readRegular reads at most limit bytes of a file, ok false when it does not
// exist. Opening a FIFO blocks until a writer appears (fifo(7)), so the mode
// is checked before the open and again on the opened file.
func readRegular(stat func() (fs.FileInfo, error), open func() (*os.File, error), limit int64) (data []byte, ok bool, err error) {
	fi, err := stat()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !fi.Mode().IsRegular() {
		return nil, false, errors.New("not a regular file")
	}
	f, err := open()
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	if opened, statErr := f.Stat(); statErr != nil || !opened.Mode().IsRegular() {
		return nil, false, errors.New("not a regular file")
	}
	data, err = io.ReadAll(io.LimitReader(f, limit))
	return data, err == nil, err
}

// sameEdges reports whether the edges document data holds exactly want
// under edgePrefix, each with no member besides edge's.
func sameEdges(data []byte, want map[string]edge) bool {
	var doc edgesDocument
	if json.Unmarshal(data, &doc) != nil {
		return false
	}
	n := 0
	for id, raw := range doc.Edges {
		if !strings.HasPrefix(id, edgePrefix) {
			continue
		}
		n++
		var e edge
		if w, ok := want[id]; !ok || json.Unmarshal(raw, &e, json.RejectUnknownMembers(true)) != nil || e != w {
			return false
		}
	}
	return n == len(want)
}

// extras lists each regular file below root that this run does not write
// and that opens with its header comment, which every generated TS file
// opens with. An output is matched by its directory entry, the same name in
// the same directory, as an output named through a directory symlink is
// walked under its target's name; a second name for its file, a hard link,
// is extra, as the next atomic generation replaces only the output's name.
func (g *generator) extras(ctx context.Context, root *os.Root, files []genFile) ([]Drift, error) {
	written, err := g.writtenTS(root, files)
	if err != nil {
		return nil, err
	}
	header := []byte(g.o.headerComment)
	var out []Drift
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		generated, err := stray(root, written, p, d, header)
		if err != nil {
			return err
		}
		if generated {
			out = append(out, Drift{File: filepath.Join(g.o.tsDir, filepath.FromSlash(p)), Kind: DriftExtra})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("wiregen: check %s for stray generated files: %w", g.o.tsDir, err)
	}
	return out, nil
}

// dirEntry is an output's directory entry: its name in the directory dir.
type dirEntry struct {
	dir  fs.FileInfo
	name string
}

// writtenTS answers the directory entry of each TS output whose directory
// exists below root.
func (g *generator) writtenTS(root *os.Root, files []genFile) ([]dirEntry, error) {
	var written []dirEntry
	for _, f := range files {
		if !f.ts {
			continue
		}
		dir, err := root.Stat(filepath.Dir(f.name))
		switch {
		case err == nil:
			written = append(written, dirEntry{dir: dir, name: filepath.Base(f.name)})
		case !errors.Is(err, fs.ErrNotExist):
			return nil, fmt.Errorf("wiregen: check the %s file %s: %w", f.role, filepath.Join(g.o.tsDir, f.name), err)
		}
	}
	return written, nil
}

// stray reports whether the walked entry d at p is a regular file that is
// none of the written outputs and opens with header.
func stray(root *os.Root, written []dirEntry, p string, d fs.DirEntry, header []byte) (bool, error) {
	if !d.Type().IsRegular() {
		return false, nil
	}
	if slices.ContainsFunc(written, func(w dirEntry) bool { return w.name == d.Name() }) {
		dir, err := root.Stat(filepath.FromSlash(path.Dir(p)))
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(written, func(w dirEntry) bool { return w.name == d.Name() && os.SameFile(w.dir, dir) }) {
			return false, nil
		}
	}
	return opensWith(root, filepath.FromSlash(p), header)
}

func opensWith(root *os.Root, name string, prefix []byte) (bool, error) {
	f, err := root.Open(name)
	if err != nil {
		return false, err
	}
	defer f.Close()
	buf := make([]byte, len(prefix))
	if _, err := io.ReadFull(f, buf); errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return bytes.Equal(buf, prefix), nil
}
