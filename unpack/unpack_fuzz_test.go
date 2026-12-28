package unpack

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// fuzzLimits is small enough that a fuzzed input reaches every limit.
var fuzzLimits = Limits{MaxBytes: 1 << 14, MaxEntries: 64, MaxEntryBytes: 1 << 12, MaxDict: 1 << 20}

// assertLimitNamed fails unless a *LimitError in err names one of fields and carries its configured bound.
func assertLimitNamed(t *testing.T, err error, l Limits, fields ...Limit) {
	t.Helper()
	le, ok := errors.AsType[*LimitError](err)
	if !ok {
		return
	}
	bounds := map[Limit]int64{MaxBytes: l.MaxBytes, MaxEntries: l.MaxEntries, MaxEntryBytes: l.MaxEntryBytes}
	if !slices.Contains(fields, le.Limit) || bounds[le.Limit] != le.At {
		t.Fatalf("LimitError{%v, %d}, want one of %v at its bound", le.Limit, le.At, fields)
	}
}

// FuzzExtractTar checks the tree every tar Extract leaves, read afresh. Whatever the outcome, nothing lands beside
// dst, no node keeps a mode bit outside 0755, every symlink stays inside dst by an oracle written apart from
// linkInside and resolves inside dst or dangles there, and the tree holds no more than MaxBytes and MaxEntries. On
// success the bytes written also match the Report and the node count stays within it.
func FuzzExtractTar(f *testing.F) {
	for _, ents := range [][]ent{
		{sym("a", "."), reg("a/x", "x", 0o644)},
		{sym("a", "."), sym("e", "a/a/a/a/../../../../etc/cron.d/evil")},
		{sym("a", "."), sym("e", "a/missing/../a/../../outside.txt"), dirEnt("missing/")},
		{dirEnt("sub/"), sym("lnk", "sub"), reg("lnk/file", "x", 0o644)},
		{sym("a/b/l", "../../x"), reg("x", "x", 0o644), hard("l2", "a/b/l")},
		{reg("../outside.txt", "pwned", 0o644)},
		{reg("lib/npm-cli.js", "js", 0o755), sym("bin/npm", "../lib/npm-cli.js"), hard("bin/npm2", "lib/npm-cli.js")},
		{reg("sticky", "x", 0o1777), reg("open", "x", 0o666), reg("suid", "x", 0o4755)},
		{reg("sgid", "x", 0o2755)},
		{ent{typ: tar.TypeChar, name: "null"}, ent{typ: tar.TypeFifo, name: "fifo"}},
		{reg("big", strings.Repeat("x", 1<<12+1), 0o644)},
		{reg("\xff/x", "x", 0o644)},
	} {
		f.Add(tarOf(f, ents...))
	}
	for _, fixture := range []string{"sparse-pax.tar", "sparse-gnu.tar"} {
		b, err := os.ReadFile(filepath.Join("testdata", fixture))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		base := t.TempDir()
		dst := filepath.Join(base, "dst")
		if err := os.Mkdir(dst, 0o755); err != nil {
			t.Fatal(err)
		}
		root := openRoot(t, dst)
		rep, err := Extract(t.Context(), root, bytes.NewReader(data), Tar, fuzzLimits)
		assertLimitNamed(t, err, fuzzLimits, MaxBytes, MaxEntries, MaxEntryBytes)
		if beside, rerr := os.ReadDir(base); rerr != nil || len(beside) != 1 {
			t.Fatalf("base holds %v, %v; want dst alone", beside, rerr)
		}
		// A hard-linked file's bytes are counted once.
		var written int64
		var nodes int64
		var files []fs.FileInfo
		// filepath's walk and not fs's, which refuses a name that is not UTF-8.
		werr := filepath.WalkDir(dst, func(path string, d fs.DirEntry, err error) error {
			if err != nil || path == dst {
				return err
			}
			name := strings.TrimPrefix(path, dst+"/")
			nodes++
			fi, err := d.Info()
			if err != nil {
				return err
			}
			if d.Type()&fs.ModeSymlink == 0 {
				if m := fi.Mode(); m.Perm()&^0o755 != 0 || m&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
					t.Errorf("%s has mode %v", name, m)
				}
			}
			if d.Type().IsRegular() {
				if !slices.ContainsFunc(files, func(seen fs.FileInfo) bool { return os.SameFile(seen, fi) }) {
					files = append(files, fi)
					written += fi.Size()
				}
			}
			if d.Type()&fs.ModeSymlink == 0 {
				return nil
			}
			target, err := os.Readlink(filepath.Join(dst, name))
			if err != nil {
				return err
			}
			if !staysInside(name, target) {
				t.Errorf("kept %s -> %s, which climbs out of dst", name, target)
			}
			if _, err := root.Stat(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("kept %s -> %s, which leaves dst: %v", name, target, err)
			}
			return nil
		})
		if werr != nil {
			t.Fatal(werr)
		}
		if written > fuzzLimits.MaxBytes || nodes > fuzzLimits.MaxEntries {
			t.Errorf("tree holds %d bytes in %d nodes, limits %+v (Extract = %v)", written, nodes, fuzzLimits, err)
		}
		if err != nil {
			return
		}
		if written != rep.Bytes || nodes > rep.Entries || rep.Entries > fuzzLimits.MaxEntries || rep.Bytes > fuzzLimits.MaxBytes {
			t.Errorf("tree holds %d bytes in %d nodes, Report %+v, limits %+v", written, nodes, rep, fuzzLimits)
		}
	})
}

// staysInside reports whether target, read from the directory of name, a slash path inside dst, never climbs above
// dst at any step. It is the fuzz oracle for links, kept apart from linkInside.
func staysInside(name, target string) bool {
	if target == "" || strings.HasPrefix(target, "/") || strings.ContainsRune(target, '\\') {
		return false
	}
	depth := strings.Count(name, "/")
	for e := range strings.SplitSeq(target, "/") {
		switch e {
		case "", ".":
		case "..":
			if depth--; depth < 0 {
				return false
			}
		default:
			depth++
		}
	}
	return true
}

// FuzzPick holds Pick to the standard library over the same bytes: a zip it lists, archive/zip opens with the same
// names, a listed tar holds the names archive/tar reads, and what an entry reads is its declared size, within
// MaxEntryBytes. ErrNotArchive is never the answer for input that starts as a zip.
func FuzzPick(f *testing.F) {
	ents := []ent{reg("a.srt", "subtitle", 0o644), dirEnt("d/"), reg("d/b.srt", strings.Repeat("y", 300), 0o644), sym("l", "a.srt")}
	plain := zipOf(f, ents...)
	f.Add(plain)
	f.Add(append(bytes.Repeat([]byte{0x90}, 512), plain...))
	f.Add(plain[:len(plain)-10])
	f.Add(zipMethod(f, "lzma", "content", zipLZMA))
	f.Add(zipDeclaring(f, "lies", 3, "longer than declared"))
	f.Add([]byte("1\n00:00:01,000 --> 00:00:02,000\nplain text\n"))
	f.Add(tarOf(f, ents...))
	f.Add(gzipOf(f, tarOf(f, ents...)))
	f.Add(tarOf(f, ents...)[:1536])
	f.Fuzz(func(t *testing.T, data []byte) {
		list, err := entries(t, data, fuzzLimits)
		assertLimitNamed(t, err, fuzzLimits, MaxEntries, MaxBytes)
		isZip := bytes.HasPrefix(data, []byte("PK\x03\x04"))
		if errors.Is(err, ErrNotArchive) && isZip {
			t.Fatal("ErrNotArchive for input starting with a zip local header")
		}
		if err != nil {
			return
		}
		if int64(len(list)) > fuzzLimits.MaxEntries {
			t.Fatalf("listed %d entries, MaxEntries %d", len(list), fuzzLimits.MaxEntries)
		}
		if want, ok := namesOf(data, isZip); ok && !slices.EqualFunc(list, want, func(e Entry, name string) bool { return e.Name == name }) {
			t.Fatalf("listed %+v, the standard library %q", list, want)
		}
		var whole []int
		for i, e := range list {
			b, err := pick(t.Context(), data, fuzzLimits, i)
			if err == nil {
				whole = append(whole, i)
			}
			assertLimitNamed(t, err, fuzzLimits, MaxEntryBytes, MaxBytes)
			if err == nil && (!e.Regular || int64(len(b)) != e.Size || int64(len(b)) > fuzzLimits.MaxEntryBytes) {
				t.Fatalf("entry %d read %d bytes, listed %+v", i, len(b), e)
			}
		}
		// What one call for each file reads, one call for all of them reads as well, unless they are too large together.
		slices.Reverse(whole)
		files, err := several(t, data, fuzzLimits, whole...)
		if assertLimitNamed(t, err, fuzzLimits, MaxBytes); err != nil {
			if !isLimit(err, MaxBytes, fuzzLimits.MaxBytes) {
				t.Fatalf("all files together = %v", err)
			}
			return
		}
		for k, i := range whole {
			b, _ := pick(t.Context(), data, fuzzLimits, i)
			if files[k].Err != nil && !isLimit(files[k].Err, MaxBytes, fuzzLimits.MaxBytes) || files[k].Err == nil && !bytes.Equal(files[k].Data, b) {
				t.Fatalf("entry %d = %d bytes, %v in one call with others; %d alone", i, len(files[k].Data), files[k].Err, len(b))
			}
		}
	})
}

// namesOf is what the standard library lists in data, a zip or a plain tar; ok is false for anything else.
func namesOf(data []byte, isZip bool) (names []string, ok bool) {
	if isZip {
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, true
		}
		for _, f := range zr.File {
			names = append(names, f.Name)
		}
		return names, true
	}
	if !tarBlock(data) {
		return nil, false
	}
	for tr := tar.NewReader(bytes.NewReader(data)); ; {
		hdr, err := tr.Next()
		if err != nil {
			return names, true
		}
		if hdr.Typeflag != tar.TypeXGlobalHeader {
			names = append(names, hdr.Name)
		}
	}
}

// FuzzFormatOf checks that the stem and the format's own ending make up the name, that the answer depends only on the
// name's tail and not on ASCII case, and that Raw leaves the name whole.
func FuzzFormatOf(f *testing.F) {
	for _, e := range extensions {
		f.Add("dir/", "tool"+e.ext)
	}
	f.Add("", "z\u0130p")
	f.Add("a.tar", ".GZ")
	f.Add("x", "")
	f.Fuzz(func(t *testing.T, prefix, name string) {
		stem, got := FormatOf(name)
		if got < Raw || got > Zstd || !strings.HasPrefix(name, stem) || (stem == name) != (got == Raw) {
			t.Fatalf("FormatOf(%q) = %q, %v", name, stem, got)
		}
		upper := strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' {
				return r - 'a' + 'A'
			}
			return r
		}, name)
		if _, g := FormatOf(upper); utf8.ValidString(name) && g != got {
			t.Fatalf("FormatOf(%q) = %v; FormatOf(%q) = %v", name, got, upper, g)
		}
		// A prefix that ends with a dot can lengthen the extension (x.tar + .gz), so only a prefix ending in a slash
		// keeps the tail.
		prefix = strings.TrimRight(prefix, "/") + "/"
		if s, g := FormatOf(prefix + name); got != Raw && (g != got || s != prefix+stem) {
			t.Fatalf("FormatOf(%q) = %q, %v; FormatOf(%q) = %q, %v", name, stem, got, prefix+name, s, g)
		}
	})
}

// FuzzDecompressGz holds Decompress to compress/gzip over the same bytes: what Decompress returns in full is what
// gzip's multistream reader decodes before it stops, and a MaxBytes refusal means that reader decodes past maxOut.
func FuzzDecompressGz(f *testing.F) {
	const maxOut = 4096
	one := gzipOf(f, []byte("hello, world\n"))
	f.Add(one)
	f.Add(append(bytes.Clone(one), one...))
	f.Add(append(bytes.Clone(one), 0, 0, 0, 0))
	f.Add(append(append(bytes.Clone(one), 0, 0), 'x'))
	f.Add(one[:len(one)-3])
	f.Add(gzipOf(f, bytes.Repeat([]byte("z"), maxOut+1)))
	f.Fuzz(func(t *testing.T, data []byte) {
		got, err := decompressFuzzed(t, data, maxOut)
		assertLimitNamed(t, err, Limits{MaxBytes: maxOut}, MaxBytes)
		var ref []byte
		if zr, rerr := gzip.NewReader(bytes.NewReader(data)); rerr == nil {
			ref, _ = io.ReadAll(io.LimitReader(zr, maxOut+1))
		}
		if _, ok := errors.AsType[*LimitError](err); ok && len(ref) <= maxOut {
			t.Fatalf("refused past maxOut; compress/gzip decodes %d bytes", len(ref))
		}
		if err == nil && !bytes.Equal(got, ref) {
			t.Fatalf("decoded %d bytes; compress/gzip decodes %d others", len(got), len(ref))
		}
	})
}

func decompressFuzzed(t *testing.T, data []byte, maxOut int64) ([]byte, error) {
	r, err := Decompress(t.Context(), bytes.NewReader(data), Gz, maxOut, 1)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(r)
	if cerr := r.Close(); err == nil {
		err = cerr
	}
	return b, err
}
