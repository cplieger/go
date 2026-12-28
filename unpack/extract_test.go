package unpack

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/unpack/internal/seal"
)

// ent is one archive entry for the fixtures; typ is a tar type flag, which zipOf maps onto zip modes.
type ent struct {
	mtime time.Time
	name  string
	link  string
	body  string
	mode  int64
	typ   byte
}

func reg(name, body string, mode int64) ent {
	return ent{typ: tar.TypeReg, name: name, body: body, mode: mode}
}
func dirEnt(name string) ent { return ent{typ: tar.TypeDir, name: name, mode: 0o755} }
func sym(name, target string) ent {
	return ent{typ: tar.TypeSymlink, name: name, link: target, mode: 0o777}
}
func hard(name, old string) ent { return ent{typ: tar.TypeLink, name: name, link: old} }

func tarOf(t testing.TB, ents ...ent) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range ents {
		h := &tar.Header{Typeflag: e.typ, Name: e.name, Linkname: e.link, Mode: e.mode, Size: int64(len(e.body)), ModTime: e.mtime, Format: tar.FormatPAX}
		if e.typ == tar.TypeChar || e.typ == tar.TypeBlock {
			h.Devmajor, h.Devminor = 1, 3
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// zipMode maps a tar entry's type and Unix mode onto the fs.FileMode zip records.
// The setuid and setgid bits of a tar header's mode.
const (
	modeSetuid = 0o4000
	modeSetgid = 0o2000
)

func zipMode(e ent) fs.FileMode {
	m := fs.FileMode(e.mode).Perm()
	for bit, mode := range map[int64]fs.FileMode{modeSetuid: fs.ModeSetuid, modeSetgid: fs.ModeSetgid, 0o1000: fs.ModeSticky} {
		if e.mode&bit != 0 {
			m |= mode
		}
	}
	switch e.typ {
	case tar.TypeDir:
		m |= fs.ModeDir
	case tar.TypeSymlink:
		m |= fs.ModeSymlink
	case tar.TypeChar:
		m |= fs.ModeDevice | fs.ModeCharDevice
	case tar.TypeFifo:
		m |= fs.ModeNamedPipe
	}
	return m
}

func zipOf(t testing.TB, ents ...ent) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range ents {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate, Modified: e.mtime}
		if e.typ == tar.TypeDir && !strings.HasSuffix(h.Name, "/") {
			h.Name += "/"
		}
		h.SetMode(zipMode(e))
		body := e.body
		if e.typ == tar.TypeSymlink {
			body = e.link
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// archiveOf encodes ents in f, one of Tar, TarGz and Zip.
func archiveOf(t testing.TB, f Format, ents ...ent) []byte {
	t.Helper()
	switch f {
	case Tar:
		return tarOf(t, ents...)
	case TarGz:
		return gzipOf(t, tarOf(t, ents...))
	case Zip:
		return zipOf(t, ents...)
	}
	t.Fatalf("archiveOf: format %v", f)
	return nil
}

// roomy fits every fixture here, the 1 MiB sparse files included.
var roomy = Limits{MaxBytes: 64 << 20, MaxEntries: 1000, MaxEntryBytes: 64 << 20, MaxDict: 1 << 20}

// openRoot opens dir as an os.Root closed at the test's end.
func openRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

// extract runs Extract over data into base/dst and returns dst. base also holds the sentinel outside.txt, so an
// escape has a real target to reach.
func extract(t *testing.T, f Format, data []byte, l Limits, opts ...Option) (string, error) {
	t.Helper()
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "outside.txt"), []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(base, "dst")
	if err := os.Mkdir(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := Extract(t.Context(), openRoot(t, dst), bytes.NewReader(data), f, l, opts...)
	return dst, err
}

func lstatMode(t *testing.T, path string) fs.FileMode {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode()
}

func assertAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Lstat(%s) = %v, want not-exist", path, err)
	}
}

func assertEmpty(t *testing.T, dst string) {
	t.Helper()
	if entries, err := os.ReadDir(dst); err != nil || len(entries) != 0 {
		t.Errorf("dst holds %v, %v; want nothing", entries, err)
	}
}

// assertOwnedByUs checks that no archived owner lands anywhere in the tree.
func assertOwnedByUs(t *testing.T, dst string) {
	t.Helper()
	err := filepath.WalkDir(dst, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if uid, ok := ownerUID(fi); ok && uid != os.Geteuid() {
			t.Errorf("%s: uid %d, want %d", p, uid, os.Geteuid())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

var (
	date2019 = time.Date(2019, 1, 1, 0, 0, 0, 0, time.UTC)
	allFmts  = []Format{Tar, TarGz, Zip}
	tarFmts  = []Format{Tar, TarGz}
)

func TestExtract_EntryRules(t *testing.T) {
	t.Parallel()
	escape := "a/missing/../a/../../outside.txt"
	cases := []struct {
		check   func(t *testing.T, dst string)
		name    string
		wantErr string
		ents    []ent
		formats []Format
	}{
		{
			name: "setuid bit dropped", formats: allFmts,
			ents: []ent{reg("tool", "x", 0o4755)},
			check: func(t *testing.T, dst string) {
				if got := lstatMode(t, filepath.Join(dst, "tool")); got != 0o755 {
					t.Errorf("mode %v, want -rwxr-xr-x", got)
				}
			},
		},
		{
			name: "setgid bit dropped", formats: allFmts,
			ents: []ent{reg("tool", "x", 0o2755)},
			check: func(t *testing.T, dst string) {
				if got := lstatMode(t, filepath.Join(dst, "tool")); got != 0o755 {
					t.Errorf("mode %v, want -rwxr-xr-x", got)
				}
			},
		},
		{
			name: "setgid bit of a directory dropped", formats: allFmts,
			ents: []ent{{typ: tar.TypeDir, name: "d/", mode: 0o2755}},
			check: func(t *testing.T, dst string) {
				if got := lstatMode(t, filepath.Join(dst, "d")); got != fs.ModeDir|0o755 {
					t.Errorf("mode %v, want drwxr-xr-x", got)
				}
			},
		},
		{
			name: "sticky bit dropped", formats: allFmts,
			ents: []ent{reg("tool", "x", 0o1755)},
			check: func(t *testing.T, dst string) {
				if got := lstatMode(t, filepath.Join(dst, "tool")); got != 0o755 {
					t.Errorf("mode %v, want -rwxr-xr-x", got)
				}
			},
		},
		{
			name: "modes are clamped and owner bits added", formats: allFmts,
			ents: []ent{reg("ro", "x", 0o444), reg("gx", "x", 0o010), reg("wide", "x", 0o666), reg("all", "x", 0o777), reg("ox", "x", 0o100)},
			check: func(t *testing.T, dst string) {
				for name, want := range map[string]fs.FileMode{"ro": 0o644, "gx": 0o710, "wide": 0o644, "all": 0o755, "ox": 0o700} {
					if got := lstatMode(t, filepath.Join(dst, name)); got != want {
						t.Errorf("%s: mode %v, want %v", name, got, want)
					}
				}
			},
		},
		{
			name: "directories are 0755", formats: allFmts,
			ents: []ent{{typ: tar.TypeDir, name: "d/", mode: 0o777}, reg("e/f", "x", 0o644)},
			check: func(t *testing.T, dst string) {
				for _, d := range []string{"d", "e"} {
					if got := lstatMode(t, filepath.Join(dst, d)); got != fs.ModeDir|0o755 {
						t.Errorf("%s: mode %v, want drwxr-xr-x", d, got)
					}
				}
			},
		},
		{
			name: "character device refused", formats: allFmts, wantErr: "device entries are refused",
			ents:  []ent{{typ: tar.TypeChar, name: "null", mode: 0o666}},
			check: func(t *testing.T, dst string) { assertAbsent(t, filepath.Join(dst, "null")) },
		},
		{
			name: "block device refused", formats: tarFmts, wantErr: "device entries are refused",
			ents:  []ent{{typ: tar.TypeBlock, name: "sda", mode: 0o666}},
			check: func(t *testing.T, dst string) { assertAbsent(t, filepath.Join(dst, "sda")) },
		},
		{
			name: "FIFO refused", formats: allFmts, wantErr: "FIFO entries are refused",
			ents:  []ent{{typ: tar.TypeFifo, name: "pipe", mode: 0o666}},
			check: func(t *testing.T, dst string) { assertAbsent(t, filepath.Join(dst, "pipe")) },
		},
		{
			name: "unknown type refused", formats: tarFmts, wantErr: "entries of an unsupported type are refused",
			ents: []ent{{typ: 'Z', name: "z", mode: 0o644}},
		},
		{
			name: "dangling in-tree link kept", formats: allFmts,
			ents: []ent{sym("dangling", "missing")},
			check: func(t *testing.T, dst string) {
				if got, err := os.Readlink(filepath.Join(dst, "dangling")); err != nil || got != "missing" {
					t.Errorf("Readlink = %q, %v; want missing", got, err)
				}
			},
		},
		{
			name: "node's npm link kept", formats: allFmts,
			ents: []ent{reg("lib/node_modules/npm/bin/npm-cli.js", "js", 0o755), sym("bin/npm", "../lib/node_modules/npm/bin/npm-cli.js")},
			check: func(t *testing.T, dst string) {
				if b, err := os.ReadFile(filepath.Join(dst, "bin", "npm")); err != nil || string(b) != "js" {
					t.Errorf("ReadFile(bin/npm) = %q, %v; want the script", b, err)
				}
			},
		},
		{
			name: "sibling link written with a leading dot kept", formats: allFmts,
			ents: []ent{reg("t/setup_file.bats", "bats", 0o644), sym("t/setup_file1.bats", "./setup_file.bats")},
			check: func(t *testing.T, dst string) {
				if b, err := os.ReadFile(filepath.Join(dst, "t", "setup_file1.bats")); err != nil || string(b) != "bats" {
					t.Errorf("ReadFile(t/setup_file1.bats) = %q, %v; want the sibling", b, err)
				}
			},
		},
		{
			name: "write through a link to the root refused", formats: allFmts, wantErr: "a parent is a symlink",
			ents:  []ent{sym("a", "."), reg("a/x", "x", 0o644)},
			check: func(t *testing.T, dst string) { assertAbsent(t, filepath.Join(dst, "x")) },
		},
		{
			name: "link climbing out through a link to the root refused", formats: allFmts, wantErr: "is not a canonical relative path",
			ents:  []ent{sym("a", "."), sym("e", "a/a/a/a/../../../../etc/cron.d/evil")},
			check: func(t *testing.T, dst string) { assertAbsent(t, filepath.Join(dst, "e")) },
		},
		{
			name: "dangling escape refused before its missing directory exists", formats: allFmts, wantErr: "is not a canonical relative path",
			ents:  []ent{sym("a", "."), sym("e", escape), dirEnt("missing/")},
			check: func(t *testing.T, dst string) { assertAbsent(t, filepath.Join(dst, "e")) },
		},
		{
			name: "dangling escape refused after its missing directory exists", formats: allFmts, wantErr: "is not a canonical relative path",
			ents:  []ent{sym("a", "."), dirEnt("missing/"), sym("e", escape)},
			check: func(t *testing.T, dst string) { assertAbsent(t, filepath.Join(dst, "e")) },
		},
		{
			// A loop resolves nowhere, so no path through it leaves the tree.
			name: "symlink loop kept", formats: allFmts,
			ents: []ent{sym("a", "b"), sym("b", "a")},
		},
		{
			name: "write through an in-tree link to a sibling refused", formats: allFmts, wantErr: "a parent is a symlink",
			ents:  []ent{dirEnt("sub/"), sym("lnk", "sub"), reg("lnk/file", "x", 0o644)},
			check: func(t *testing.T, dst string) { assertAbsent(t, filepath.Join(dst, "sub", "file")) },
		},
		{
			name: "file under a file refused", formats: allFmts, wantErr: "a parent is not a directory",
			ents: []ent{reg("f", "x", 0o644), reg("f/g", "y", 0o644)},
		},
		{
			name: "absolute name refused", formats: allFmts, wantErr: "the name leaves the destination",
			ents: []ent{reg("/outside.txt", "pwned", 0o644)},
		},
		{
			name: "dot-dot name refused", formats: allFmts, wantErr: "the name leaves the destination",
			ents: []ent{reg("../outside.txt", "pwned", 0o644)},
		},
		{
			name: "name climbing out past a directory refused", formats: allFmts, wantErr: "the name leaves the destination",
			ents: []ent{reg("a/../../outside.txt", "pwned", 0o644)},
		},
		{
			name: "file naming the destination refused", formats: allFmts, wantErr: "the name is the destination itself",
			ents: []ent{reg(".", "x", 0o644)},
		},
		{
			name: "second entry at a name refused", formats: allFmts, wantErr: "unpack: entry 2: file exists",
			ents: []ent{reg("x", "first", 0o644), reg("x", "second", 0o755)},
			check: func(t *testing.T, dst string) {
				if b, err := os.ReadFile(filepath.Join(dst, "x")); err != nil || string(b) != "first" {
					t.Errorf("ReadFile(x) = %q, %v; want the first entry's content", b, err)
				}
			},
		},
		{
			name: "file over a directory refused", formats: allFmts, wantErr: "file exists",
			ents: []ent{dirEnt("d/"), reg("d", "x", 0o644)},
		},
		{
			name: "link over a file refused", formats: allFmts, wantErr: "file exists",
			ents: []ent{reg("x", "first", 0o644), sym("x", "y")},
		},
		{
			name: "directory over a file refused", formats: allFmts, wantErr: "the name is already taken",
			ents: []ent{reg("d", "x", 0o644), dirEnt("d/")},
		},
		{
			name: "directory declared again accepted", formats: allFmts,
			ents: []ent{dirEnt("d/"), reg("d/f", "x", 0o644), dirEnt("d/")},
		},
		{
			name: "hard link to a symlink refused", formats: tarFmts, wantErr: "the hard link target is not a regular file",
			ents:  []ent{sym("a/b/l", "../../x"), reg("x", "x", 0o644), hard("l2", "a/b/l")},
			check: func(t *testing.T, dst string) { assertAbsent(t, filepath.Join(dst, "l2")) },
		},
		{
			name: "hard link to a directory refused", formats: tarFmts, wantErr: "the hard link target is not a regular file",
			ents: []ent{dirEnt("d/"), hard("h", "d")},
		},
		{
			name: "hard link to a missing name refused", formats: tarFmts, wantErr: "the hard link target is not a regular file",
			ents: []ent{hard("h", "nope")},
		},
		{
			name: "hard link to a climbing name refused", formats: tarFmts, wantErr: "the hard link target is not a regular file",
			ents: []ent{hard("h", "../outside.txt")},
		},
		{
			name: "hard link through a symlinked parent refused", formats: tarFmts, wantErr: "the hard link target is not a regular file",
			ents: []ent{reg("sub/f", "x", 0o644), sym("lnk", "sub"), hard("h", "lnk/f")},
		},
		{
			name: "hard link to a regular file kept", formats: tarFmts,
			ents: []ent{reg("d/f", "x", 0o755), hard("h", "d/f")},
			check: func(t *testing.T, dst string) {
				a, err := os.Lstat(filepath.Join(dst, "d", "f"))
				if err != nil {
					t.Fatal(err)
				}
				b, err := os.Lstat(filepath.Join(dst, "h"))
				if err != nil {
					t.Fatal(err)
				}
				if !os.SameFile(a, b) {
					t.Error("h is not the same inode as d/f")
				}
			},
		},
		{
			name: "archive times land on files only", formats: allFmts,
			ents: []ent{
				{typ: tar.TypeDir, name: "./", mode: 0o755, mtime: date2019},
				{typ: tar.TypeDir, name: "d/", mode: 0o755, mtime: date2019},
				{typ: tar.TypeReg, name: "d/f", body: "x", mode: 0o644, mtime: date2019},
			},
			check: func(t *testing.T, dst string) {
				for _, d := range []string{dst, filepath.Join(dst, "d")} {
					fi, err := os.Lstat(d)
					if err != nil {
						t.Fatal(err)
					}
					if age := time.Since(fi.ModTime()); age > time.Minute || age < -time.Minute {
						t.Errorf("%s: mtime %v, want the extraction time", d, fi.ModTime())
					}
				}
				fi, err := os.Lstat(filepath.Join(dst, "d", "f"))
				if err != nil {
					t.Fatal(err)
				}
				if !fi.ModTime().Equal(date2019) {
					t.Errorf("d/f: mtime %v, want the archived %v", fi.ModTime(), date2019)
				}
			},
		},
	}
	for _, tc := range cases {
		for _, f := range tc.formats {
			t.Run(tc.name+" "+f.name(), func(t *testing.T) {
				t.Parallel()
				dst, err := extract(t, f, archiveOf(t, f, tc.ents...), roomy)
				switch {
				case tc.wantErr == "" && err != nil:
					t.Fatalf("Extract = %v, want nil", err)
				case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
					t.Fatalf("Extract = %v, want an error containing %q", err, tc.wantErr)
				}
				if _, ok := errors.AsType[*LimitError](err); ok {
					t.Errorf("Extract = %v, a *LimitError for a refused entry", err)
				}
				if b, rerr := os.ReadFile(filepath.Join(filepath.Dir(dst), "outside.txt")); rerr != nil || string(b) != "sentinel" {
					t.Errorf("outside.txt = %q, %v; want it untouched", b, rerr)
				}
				assertOwnedByUs(t, dst)
				if tc.check != nil {
					tc.check(t, dst)
				}
			})
		}
	}
}

// TestExtract_ErrorsNameNoEntry pins the path-free rule: a refusal or destination failure names the entry by its
// ordinal, never by its name, its link target or the destination's path.
func TestExtract_ErrorsNameNoEntry(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		ents []ent
		want string
	}{
		"climbing":         {[]ent{reg("../SECRET", "x", 0o644)}, "unpack: entry 1: the name leaves the destination"},
		"long":             {[]ent{reg(strings.Repeat("SECRET/", 600)+"f", "x", 0o644)}, "unpack: entry 1: the name is over 4096 bytes"},
		"taken":            {[]ent{reg("SECRET", "x", 0o644), reg("SECRET", "y", 0o644)}, "unpack: entry 2: file exists"},
		"link target":      {[]ent{sym("SECRET", "../SECRET-TARGET")}, "unpack: entry 1: the symlink target"},
		"hard link":        {[]ent{hard("SECRET", "SECRET-TARGET")}, "unpack: entry 1: the hard link target"},
		"device":           {[]ent{{typ: tar.TypeChar, name: "SECRET\x1b[31m\n", mode: 0o666}}, "unpack: entry 1: device entries"},
		"parent link":      {[]ent{sym("SECRET", "."), reg("SECRET/x", "x", 0o644)}, "unpack: entry 2: a parent is a symlink"},
		"parent is a file": {[]ent{reg("SECRET", "x", 0o644), reg("SECRET/x", "x", 0o644)}, "unpack: entry 2: a parent is not a directory"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dst, err := extract(t, Tar, tarOf(t, c.ents...), roomy)
			if err == nil {
				t.Fatal("Extract = nil, want a refusal")
			}
			msg := err.Error()
			if !strings.HasPrefix(msg, c.want) {
				t.Errorf("Extract = %q, want it to start %q", msg, c.want)
			}
			if strings.Contains(msg, "SECRET") || strings.Contains(msg, filepath.Dir(dst)) {
				t.Errorf("Extract = %q, names an entry or the destination", msg)
			}
		})
	}
}

// TestExtract_DestErrorIsPathFree pins that a destination failure keeps only its errno: errors.Is still matches
// it, but no *fs.PathError or *os.LinkError, which name the entry, is reachable.
func TestExtract_DestErrorIsPathFree(t *testing.T) {
	t.Parallel()
	_, err := extract(t, Tar, tarOf(t, reg("x", "1", 0o644), reg("x", "2", 0o644)), roomy)
	if !errors.Is(err, fs.ErrExist) {
		t.Errorf("Extract = %v, want fs.ErrExist reachable", err)
	}
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		t.Errorf("Extract = %v, want no *fs.PathError reachable", err)
	}
	if _, ok := errors.AsType[*os.LinkError](err); ok {
		t.Errorf("Extract = %v, want no *os.LinkError reachable", err)
	}
	if got := destFailed(3, errors.New("no errno /secret/path")).Error(); got != "unpack: entry 3: the destination refused it" {
		t.Errorf("destFailed without an errno = %q", got)
	}
}

// TestExtract_Sparse covers both sparse encodings archive/tar reads, which expand to more bytes than the stream
// carries.
func TestExtract_Sparse(t *testing.T) {
	t.Parallel()
	want := append(make([]byte, 1<<20), "end\n"...)
	for _, fixture := range []string{"sparse-pax.tar", "sparse-gnu.tar"} {
		t.Run(fixture, func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(filepath.Join("testdata", fixture))
			if err != nil {
				t.Fatal(err)
			}
			dst, err := extract(t, Tar, data, roomy)
			if err != nil {
				t.Fatalf("Extract: %v", err)
			}
			got, err := os.ReadFile(filepath.Join(dst, "sparse"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("sparse holds %d bytes, want the 1 MiB hole and \"end\\n\"", len(got))
			}
			small := roomy
			small.MaxBytes = 64 << 10
			if _, err := extract(t, Tar, data, small); !isLimit(err, MaxBytes, 64<<10) {
				t.Errorf("Extract under a 64 KiB MaxBytes = %v, want *LimitError{MaxBytes}: the hole counts as written", err)
			}
			small = roomy
			small.MaxEntryBytes = 1 << 20
			if _, err := extract(t, Tar, data, small); !isLimit(err, MaxEntryBytes, 1<<20) {
				t.Errorf("Extract under a 1 MiB MaxEntryBytes = %v, want *LimitError{MaxEntryBytes} from the logical size", err)
			}
		})
	}
}

func TestExtract_TarBz2(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("testdata", "hello.tar.bz2"))
	if err != nil {
		t.Fatal(err)
	}
	dst, err := extract(t, TarBz2, data, roomy)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "hello")); err != nil || string(b) != "hello\n" {
		t.Errorf("hello = %q, %v", b, err)
	}
}

// TestExtract_NamesTogether pins the bound on the names that a call keeps.
func TestExtract_NamesTogether(t *testing.T) {
	t.Parallel()
	name := strings.Repeat(strings.Repeat("d", 249)+"/", 16) // 4000 bytes, the same folder over and over
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for range maxNames/len(name) + 1 {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	l := roomy
	l.MaxEntries, l.MaxBytes = 1<<20, 1<<30
	if _, err := extract(t, Tar, b.Bytes(), l); err == nil || !strings.HasSuffix(err.Error(), "the names together are over 64 MiB") {
		t.Errorf("Extract = %v, want the names refused", err)
	}
}

func TestExtract_Report(t *testing.T) {
	t.Parallel()
	for _, f := range allFmts {
		t.Run(f.name(), func(t *testing.T) {
			t.Parallel()
			data := archiveOf(t, f, reg("a/b/f", "xyz", 0o644), reg("g", "12", 0o644))
			got, err := Extract(t.Context(), openRoot(t, t.TempDir()), bytes.NewReader(data), f, roomy)
			// Entries: a and a/b, created as parents, then f and g.
			if want := (Report{Entries: 4, Bytes: 5}); err != nil || got != want {
				t.Errorf("Extract = %+v, %v, want %+v", got, err, want)
			}
			got, err = Extract(t.Context(), openRoot(t, t.TempDir()), bytes.NewReader(data), f, Limits{MaxBytes: 1, MaxEntries: 10, MaxEntryBytes: 10, MaxDict: 1})
			if err == nil || got != (Report{}) {
				t.Errorf("Extract over a limit = %+v, %v, want a zero Report and an error", got, err)
			}
		})
	}
}

func TestExtract_Limits(t *testing.T) {
	t.Parallel()
	limits := func(maxBytes, maxEntries, maxEntryBytes int64) Limits {
		return Limits{MaxBytes: maxBytes, MaxEntries: maxEntries, MaxEntryBytes: maxEntryBytes, MaxDict: 1}
	}
	for _, f := range allFmts {
		t.Run("bytes "+f.name(), func(t *testing.T) {
			t.Parallel()
			data := archiveOf(t, f, reg("big", strings.Repeat("x", 2000), 0o644))
			if _, err := extract(t, f, data, limits(1999, 10, 1<<20)); !isLimit(err, MaxBytes, 1999) {
				t.Errorf("Extract = %v, want *LimitError{MaxBytes, 1999}", err)
			}
			if _, err := extract(t, f, data, limits(1<<20, 10, 1<<20)); err != nil {
				t.Errorf("Extract under a fitting limit = %v", err)
			}
		})
		t.Run("entry bytes "+f.name(), func(t *testing.T) {
			t.Parallel()
			data := archiveOf(t, f, reg("small", "x", 0o644), reg("big", strings.Repeat("x", 2000), 0o644))
			dst, err := extract(t, f, data, limits(1<<20, 10, 1999))
			if !isLimit(err, MaxEntryBytes, 1999) {
				t.Errorf("Extract = %v, want *LimitError{MaxEntryBytes, 1999}", err)
			}
			assertAbsent(t, filepath.Join(dst, "big"))
			if f == Zip {
				assertAbsent(t, filepath.Join(dst, "small")) // refused from the central directory, before any entry
			}
			if _, err := extract(t, f, data, limits(1<<20, 10, 2000)); err != nil {
				t.Errorf("Extract at exactly MaxEntryBytes = %v", err)
			}
		})
		t.Run("entries "+f.name(), func(t *testing.T) {
			t.Parallel()
			data := archiveOf(t, f, reg("a", "", 0o644), reg("b", "", 0o644), reg("c", "", 0o644))
			if _, err := extract(t, f, data, limits(1<<20, 2, 1<<20)); !isLimit(err, MaxEntries, 2) {
				t.Errorf("Extract = %v, want *LimitError{MaxEntries, 2}", err)
			}
			if _, err := extract(t, f, data, limits(1<<20, 3, 1<<20)); err != nil {
				t.Errorf("Extract under a fitting limit = %v", err)
			}
		})
	}
	t.Run("implied directories", func(t *testing.T) {
		t.Parallel()
		data := tarOf(t, reg("a/b/c/f", "", 0o644))
		if _, err := extract(t, Tar, data, limits(1<<20, 3, 1<<20)); !isLimit(err, MaxEntries, 3) {
			t.Errorf("Extract = %v, want *LimitError{MaxEntries, 3}: a, a/b and a/b/c count", err)
		}
		if _, err := extract(t, Tar, data, limits(1<<20, 4, 1<<20)); err != nil {
			t.Errorf("Extract under a fitting limit = %v", err)
		}
	})
	t.Run("one byte over", func(t *testing.T) {
		t.Parallel()
		// The last 512-byte read lands exactly one byte past the limit and fills io.ReadFull's buffer, which drops
		// an error sent with data.
		data := tarOf(t, reg("a", "", 0o644))
		if _, err := extract(t, Tar, data, limits(int64(len(data))-1, 10, 1)); !isLimit(err, MaxBytes, int64(len(data))-1) {
			t.Errorf("Extract = %v, want *LimitError{MaxBytes}", err)
		}
		if _, err := extract(t, Tar, data, limits(int64(len(data)), 10, 1)); err != nil {
			t.Errorf("Extract at exactly the limit = %v", err)
		}
	})
	t.Run("stream", func(t *testing.T) {
		t.Parallel()
		// Empty files write nothing, but their headers are decompressed stream.
		data := gzipOf(t, tarOf(t, reg("a", "", 0o644), reg("b", "", 0o644), reg("c", "", 0o644), reg("d", "", 0o644)))
		if _, err := extract(t, TarGz, data, limits(2048, 10, 1)); !isLimit(err, MaxBytes, 2048) {
			t.Errorf("Extract = %v, want *LimitError{MaxBytes} on the decompressed stream", err)
		}
	})
	t.Run("unbounded", func(t *testing.T) {
		t.Parallel()
		// The largest limits must not overflow the meters' read caps or the zip size sum.
		huge := Limits{MaxBytes: math.MaxInt64, MaxEntries: math.MaxInt64, MaxEntryBytes: math.MaxInt64, MaxDict: math.MaxUint32}
		for _, f := range allFmts {
			if _, err := extract(t, f, archiveOf(t, f, reg("a", "x", 0o644)), huge); err != nil {
				t.Errorf("Extract %s = %v, want nil", f.name(), err)
			}
		}
	})
}

// TestExtractor_FileMetersItsBody pins the per-entry meter behind the header checks, for a body longer than its
// header declares.
func TestExtractor_FileMetersItsBody(t *testing.T) {
	t.Parallel()
	b := &budget{ctxErr: func() error { return nil }, lim: Limits{MaxBytes: 1 << 20, MaxEntries: 10, MaxEntryBytes: 1000, MaxDict: 1}, f: Tar}
	x := &extractor{dst: openRoot(t, t.TempDir()), b: b, dirs: map[string]bool{}, files: map[string]bool{}}
	err := x.file("f", 0o644, time.Time{}, strings.NewReader(strings.Repeat("x", 1001)))
	if !isLimit(err, MaxEntryBytes, 1000) {
		t.Errorf("file = %v, want *LimitError{MaxEntryBytes, 1000}", err)
	}
}

func TestExtract_Refusals(t *testing.T) {
	t.Parallel()
	dec := sealed(seal.Xz, func(r io.Reader, _ uint32) (io.ReadCloser, error) { return io.NopCloser(r), nil })
	tarData := tarOf(t, reg("a", "x", 0o644))
	cases := map[string]struct {
		f    Format
		l    Limits
		opts []Option
		want string
	}{
		"gz":                     {Gz, roomy, nil, "use Decompress"},
		"raw":                    {Raw, roomy, nil, "use Decompress"},
		"zero format":            {0, roomy, nil, "use Decompress"},
		"zero limit":             {Tar, Limits{MaxBytes: 1, MaxEntries: 1, MaxEntryBytes: 1}, nil, "MaxDict must be positive"},
		"tar.xz without decoder": {TarXz, roomy, nil, "no xz decoder"},
		"tar.zst no decoder":     {TarZstd, roomy, []Option{dec}, "no zstd decoder"},
		"zip from a stream":      {Zip, roomy, nil, "Zip needs an *os.File or a source with ReadAt and Size"},
		"zip with no end":        {Zip, roomy, nil, "the zip has no end of central directory record"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dst := t.TempDir()
			var src io.Reader = bytes.NewReader(tarData)
			if name == "zip from a stream" {
				src = io.MultiReader(bytes.NewReader(zipOf(t, reg("a", "x", 0o644))))
			}
			_, err := Extract(t.Context(), openRoot(t, dst), src, c.f, c.l, c.opts...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Extract = %v, want %q", err, c.want)
			}
			assertEmpty(t, dst)
		})
	}
	cancelled, stop := context.WithCancel(t.Context())
	stop()
	if _, err := Extract(cancelled, openRoot(t, t.TempDir()), bytes.NewReader(tarData), Tar, roomy); !errors.Is(err, context.Canceled) {
		t.Errorf("Extract(cancelled ctx) = %v, want context.Canceled", err)
	}
}

// TestExtract_Corrupt pins that an unreadable archive is an error that is not a *LimitError, its text naming the
// format only.
func TestExtract_Corrupt(t *testing.T) {
	t.Parallel()
	for _, f := range []Format{TarGz, TarBz2, Zip} {
		t.Run(f.name(), func(t *testing.T) {
			t.Parallel()
			data := []byte("not an archive at all")
			if f == Zip {
				data = zipOf(t, reg("a", "x", 0o644))
				data[bytes.Index(data, []byte("PK\x01\x02"))+42] ^= 0xff // the first record's local header offset
			}
			dst, err := extract(t, f, data, roomy)
			if err == nil {
				t.Fatal("Extract = nil, want an error")
			}
			if _, ok := errors.AsType[*LimitError](err); ok {
				t.Errorf("Extract = %v, a *LimitError for corrupt input", err)
			}
			if want := "unpack: corrupt " + f.name() + " stream"; err.Error() != want {
				t.Errorf("Extract = %q, want %q", err, want)
			}
			assertEmpty(t, dst)
		})
	}
}

// TestExtract_ChecksTheGzipTrailer pins that a tar.gz whose content was corrupted after compression is refused by
// gzip's CRC, which sits after tar's end-of-archive blocks.
func TestExtract_ChecksTheGzipTrailer(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(tarOf(t, reg("tool", "echo genuine\n", 0o755))); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	i := bytes.Index(data, []byte("echo genuine"))
	if i < 0 {
		t.Fatal("INVALID: stored gzip does not hold the content verbatim")
	}
	data[i+5] = 'G'
	if _, err := extract(t, TarGz, data, roomy); err == nil || err.Error() != "unpack: corrupt tar.gz stream" {
		t.Errorf("Extract = %v, want a corrupt tar.gz stream", err)
	}
}

// TestExtract_SkipsAGlobalHeader pins that git archive's pax global header (its commit id) is metadata, not a file.
func TestExtract_SkipsAGlobalHeader(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": "0123abcd"}}); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "a", Mode: 0o644}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	dst, err := extract(t, Tar, buf.Bytes(), roomy)
	if err != nil {
		t.Fatalf("Extract = %v, want nil", err)
	}
	entries, err := os.ReadDir(dst)
	if err != nil || len(entries) != 1 || entries[0].Name() != "a" {
		t.Errorf("dst holds %v, %v; want a alone", entries, err)
	}
}

func TestExtract_RefusesAnOverlongZipSymlinkTarget(t *testing.T) {
	t.Parallel()
	_, err := extract(t, Zip, zipOf(t, sym("l", strings.Repeat("a", maxLinkTarget+1))), roomy)
	if err == nil || !strings.Contains(err.Error(), "the symlink target is over 4096 bytes") {
		t.Errorf("Extract = %.120v, want the target length refused", err)
	}
}

// TestExtract_TrailingBytes pins what follows the compressed stream: zero padding after a tar.gz is ignored, as
// gzip -d ignores it, while the CRC is still checked; any byte after a tar.bz2 is refused, since Go's bzip2 reader
// reads every continuation.
func TestExtract_TrailingBytes(t *testing.T) {
	t.Parallel()
	pad := make([]byte, 1024)
	gz := append(gzipOf(t, tarOf(t, reg("a", "x", 0o644))), pad...)
	if _, err := extract(t, TarGz, gz, roomy); err != nil {
		t.Errorf("Extract(tar.gz + 1024 zero bytes) = %v, want nil", err)
	}
	garbage := append(bytes.Clone(gz), "garbage"...)
	if _, err := extract(t, TarGz, garbage, roomy); err == nil || err.Error() != "unpack: corrupt tar.gz stream" {
		t.Errorf("Extract(tar.gz + zeros + garbage) = %v, want the trailing data refused", err)
	}
	bz, err := os.ReadFile(filepath.Join("testdata", "hello.tar.bz2"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := extract(t, TarBz2, append(bz, pad...), roomy); err == nil || err.Error() != "unpack: corrupt tar.bz2 stream" {
		t.Errorf("Extract(tar.bz2 + 1024 zero bytes) = %v, want the bzip2 refusal", err)
	}
}

// cancelAfter reports no error for its first n Err calls, then Canceled.
type cancelAfter struct {
	context.Context
	n int
}

func (c *cancelAfter) Err() error {
	if c.n == 0 {
		return context.Canceled
	}
	c.n--
	return nil
}

// TestExtract_ZipStopsWhenCancelled uses directory entries, which read nothing through a meter, so only the
// per-entry check sees the cancel.
func TestExtract_ZipStopsWhenCancelled(t *testing.T) {
	t.Parallel()
	data := zipOf(t, dirEnt("a/"), dirEnt("b/"), dirEnt("c/"))
	root := openRoot(t, t.TempDir())
	ctx := &cancelAfter{Context: t.Context(), n: 3}
	if _, err := Extract(ctx, root, bytes.NewReader(data), Zip, roomy); !errors.Is(err, context.Canceled) {
		t.Errorf("Extract = %v, want context.Canceled", err)
	}
	if _, serr := root.Lstat("c"); !errors.Is(serr, fs.ErrNotExist) {
		t.Errorf("c was extracted after the cancellation: %v", serr)
	}
}

// TestExtract_Sources pins the sources Extract reads: a tar from an *os.File's current position, a zip from an
// *os.File, and a zip behind a prefix (a self-extracting archive).
func TestExtract_Sources(t *testing.T) {
	t.Parallel()
	ents := []ent{reg("a", "x", 0o644)}
	cases := map[string]struct {
		f      Format
		prefix []byte
		data   []byte
	}{
		"tar after a skipped prefix": {Tar, []byte("skip me"), tarOf(t, ents...)},
		"zip":                        {Zip, nil, zipOf(t, ents...)},
		"prefixed zip":               {Zip, bytes.Repeat([]byte("junk"), 16<<10), zipOf(t, ents...)},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "archive")
			if err := os.WriteFile(path, append(bytes.Clone(c.prefix), c.data...), 0o600); err != nil {
				t.Fatal(err)
			}
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if c.f == Tar {
				if _, err := file.Seek(int64(len(c.prefix)), io.SeekStart); err != nil {
					t.Fatal(err)
				}
			}
			dst := t.TempDir()
			if _, err := Extract(t.Context(), openRoot(t, dst), file, c.f, roomy); err != nil {
				t.Fatalf("Extract = %v, want nil", err)
			}
			if b, err := os.ReadFile(filepath.Join(dst, "a")); err != nil || string(b) != "x" {
				t.Errorf("a = %q, %v; want x", b, err)
			}
		})
	}
}

func TestLinkInside(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, target string
		ok           bool
	}{
		{"bin/npm", "../lib/x", true},
		{"bin/x", "../../x", false},
		{"a/b/l", "../../x", true},
		{"a/b/l", "../../../x", false},
		{"x", "y", true},
		{"x", ".", true},
		{"x", "..", false},
		{"bin/x", "a/../b", false},
		{"bin/x", "../a/../b", false},
		{"x", "./x", true},
		{"x", "x/", true},
		{"x", "x//y", true},
		{"x", "x/./y", true},
		{"a/l", "./../x", true},
		{"a/l", "./../../x", false},
		{"a/l", ".//../../x", false},
		{"bin/x", "a/./../b", false},
		{"x", "/etc/x", false},
		{"x", "", false},
		{"e", "a/a/a/a/../../../../etc/cron.d/evil", false},
	} {
		if got := linkInside(tc.name, tc.target); got != tc.ok {
			t.Errorf("linkInside(%q, %q) = %v, want %v", tc.name, tc.target, got, tc.ok)
		}
	}
}

// TestCheckTree drives the post-pass on trees built directly with os.Root, because no archive reaches its refusals
// while the entry rules hold.
func TestCheckTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		build   func(r *os.Root) error
		name    string
		wantErr string
	}{
		{
			name:    "hard link to a symlink at another depth",
			wantErr: "unpack: a symlink already in the destination has a target that is not a canonical relative path inside it",
			build: func(r *os.Root) error {
				return errors.Join(r.MkdirAll("a/b", 0o755), r.Symlink("../../x", "a/b/l"), r.Link("a/b/l", "l2"))
			},
		},
		{
			name:    "escape through a link to the root",
			wantErr: "is not a canonical relative path",
			build: func(r *os.Root) error {
				return errors.Join(r.Symlink(".", "a"), r.Symlink("a/a/a/a/../../../../etc/cron.d/evil", "e"))
			},
		},
		{
			name:  "link that never resolves",
			build: func(r *os.Root) error { return r.Symlink("loop", "loop") },
		},
		{
			name: "node's dangling npm link",
			build: func(r *os.Root) error {
				return errors.Join(r.Mkdir("bin", 0o755), r.Symlink("../lib/node_modules/npm/bin/npm-cli.js", "bin/npm"))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := openRoot(t, t.TempDir())
			if err := tc.build(root); err != nil {
				t.Fatal(err)
			}
			err := checkTree(t.Context(), root)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Errorf("checkTree = %v, want nil", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Errorf("checkTree = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

// TestExtract_RefusesAnUnsupportedZipMethod pins that a method this package does not read is refused as itself.
func TestExtract_RefusesAnUnsupportedZipMethod(t *testing.T) {
	t.Parallel()
	dst, err := extract(t, Zip, zipMethod(t, "SECRET", "x", zipLZMA), roomy)
	if !errors.Is(err, zip.ErrAlgorithm) || !strings.HasPrefix(err.Error(), "unpack: entry 1: the entry uses an unsupported compression method") || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("Extract = %v, want entry 1 refused with zip.ErrAlgorithm", err)
	}
	assertNotLimit(t, err)
	assertEmpty(t, dst)
}
