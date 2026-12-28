package unpack

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/unpack/internal/seal"
)

// zipLZMA is a method number that neither archive/zip nor this package reads.
const zipLZMA = 14

// zipMethod is a zip of one member stored under method's number.
func zipMethod(t testing.TB, name, content string, method uint16) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	zw.RegisterCompressor(method, func(w io.Writer) (io.WriteCloser, error) { return nopWriteCloser{w}, nil })
	w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: method})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, content); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// zipRaw is a zip of one member with fh's own words, content written raw.
func zipRaw(t testing.TB, fh zip.FileHeader, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fh.CompressedSize64, fh.CRC32 = uint64(len(content)), crc32.ChecksumIEEE([]byte(content))
	w, err := zw.CreateRaw(&fh)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, content); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// zipDeclaring is a zip of one stored member whose header declares unpacked as its size.
func zipDeclaring(t testing.TB, name string, unpacked uint64, content string) []byte {
	t.Helper()
	return zipRaw(t, zip.FileHeader{Name: name, Method: zip.Store, UncompressedSize64: unpacked}, content)
}

func assertNotLimit(t *testing.T, err error) {
	t.Helper()
	if _, ok := errors.AsType[*LimitError](err); ok {
		t.Errorf("err = %v, a *LimitError", err)
	}
}

func TestPick_NotArchive(t *testing.T) {
	t.Parallel()
	bz, err := os.ReadFile(filepath.Join("testdata", "hello.bz2"))
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"empty":           nil,
		"short":           []byte("PK"),
		"text":            []byte("1\n00:00:01,000 --> 00:00:02,000\nHello\n"),
		"long text":       bytes.Repeat([]byte("a line of a text\n"), 100),
		"an empty tar":    tarOf(t),
		"gzip of a text":  gzipOf(t, []byte("hello")),
		"gzip, long text": gzipOf(t, bytes.Repeat([]byte("a line of a text\n"), 100)),
		"bzip2 of a text": bz,
		"seven zip":       append([]byte{'7', 'z', 0xBC, 0xAF, 0x27, 0x1C}, bytes.Repeat([]byte{0xFF}, 1000)...),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := entries(t, data, generous); !errors.Is(err, ErrNotArchive) {
				t.Errorf("Pick = %v, want ErrNotArchive", err)
			}
		})
	}
	for name, data := range map[string][]byte{
		"zip magic with no end record": []byte("PK\x03\x04 truncated"),
		"gzip cut in its first block":  gzipOf(t, bytes.Repeat([]byte("abcdefgh"), 100))[:20],
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := entries(t, data, generous)
			if err == nil || errors.Is(err, ErrNotArchive) {
				t.Errorf("Pick = %v, want a broken archive", err)
			}
			assertNotLimit(t, err)
		})
	}
}

// TestPick_ListsAndReads pins, for every format the package reads by itself, what choose is given and what each choice
// reads, also behind something else for a zip.
func TestPick_ListsAndReads(t *testing.T) {
	t.Parallel()
	ents := []ent{dirEnt("d/"), reg("d/a", "x", 0o644), reg("b", strings.Repeat("y", 3000), 0o644), sym("l", "b"), reg("empty", "", 0o644)}
	want := []Entry{
		{Name: "d/", Dir: true},
		{Name: "d/a", Size: 1, Regular: true},
		{Name: "b", Size: 3000, Regular: true},
		{Name: "l"},
		{Name: "empty", Regular: true},
	}
	zipped := archiveOf(t, Zip, ents...)
	for name, data := range map[string][]byte{
		"tar": archiveOf(t, Tar, ents...), "tar.gz": archiveOf(t, TarGz, ents...), "zip": zipped,
		"zip behind junk": append(bytes.Repeat([]byte("junk"), 16<<10), zipped...),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			list, err := entries(t, data, generous)
			if err != nil || len(list) != len(want) {
				t.Fatalf("Pick listed %+v, %v; want %d entries", list, err, len(want))
			}
			for i, w := range want {
				got := list[i]
				if isZip := strings.HasPrefix(name, "zip"); isZip != (got.Packed >= 0) {
					t.Errorf("entry %d: Packed = %d", i, got.Packed)
				}
				got.Packed = 0
				if w.Name == "l" {
					got.Size = 0 // a zip keeps a link's target as its content
				}
				if got != w {
					t.Errorf("entry %d = %+v, want %+v", i, got, w)
				}
			}
			for i, content := range map[int]string{1: "x", 2: strings.Repeat("y", 3000), 4: ""} {
				if b, err := pick(t.Context(), data, generous, i); err != nil || string(b) != content {
					t.Errorf("Pick(%d) = %d bytes, %v; want %d", i, len(b), err, len(content))
				}
			}
			for _, i := range []int{0, 3} {
				if _, err := pick(t.Context(), data, generous, i); err == nil || !strings.Contains(err.Error(), "no regular file") {
					t.Errorf("Pick(%d) = %v, want it refused", i, err)
				}
			}
			for _, i := range []int{-1, len(want)} {
				if _, err := pick(t.Context(), data, generous, i); err == nil || !strings.Contains(err.Error(), "no entry has the chosen index") {
					t.Errorf("Pick(%d) = %v, want it refused", i, err)
				}
			}
		})
	}
}

// TestPick_AnswersTheErrorOfChoose pins that choose is called once and that its error comes back as it is.
func TestPick_AnswersTheErrorOfChoose(t *testing.T) {
	t.Parallel()
	none := errors.New("no subtitle in it")
	for _, f := range []Format{Tar, Zip} {
		calls := 0
		data := archiveOf(t, f, reg("a", "x", 0o644))
		_, err := Pick(t.Context(), bytes.NewReader(data), int64(len(data)), generous, func([]Entry) ([]int, error) {
			calls++
			return nil, none
		})
		if err != none || calls != 1 { //nolint:errorlint // the error itself is the contract
			t.Errorf("%s: Pick = %v after %d calls, want choose's own error after 1", f.name(), err, calls)
		}
	}
}

func TestPick_Limits(t *testing.T) {
	t.Parallel()
	for _, f := range []Format{Tar, TarGz, Zip} {
		t.Run(f.name(), func(t *testing.T) {
			t.Parallel()
			three := archiveOf(t, f, reg("a", "x", 0o644), reg("film", strings.Repeat("y", 4000), 0o644), reg("c", "z", 0o644))
			l := generous
			l.MaxEntries = 2
			if _, err := pick(t.Context(), three, l, 0); !isLimit(err, MaxEntries, 2) {
				t.Errorf("3 entries, MaxEntries 2: %v, want *LimitError{MaxEntries, 2}", err)
			}
			l.MaxEntries, l.MaxEntryBytes = 3, 10
			if b, err := pick(t.Context(), three, l, 2); err != nil || string(b) != "z" {
				t.Errorf("a small file beside a large one = %q, %v; want z", b, err)
			}
			if b, err := pick(t.Context(), three, l, 1); !isLimit(err, MaxEntryBytes, 10) || b != nil {
				t.Errorf("the large file itself: %d bytes, %v, want none and *LimitError{MaxEntryBytes, 10}", len(b), err)
			}
			l.MaxBytes, l.MaxEntryBytes = 1000, 4000
			if b, err := pick(t.Context(), three, l, 1); !isLimit(err, MaxBytes, 1000) || b != nil {
				t.Errorf("the large file under a small MaxBytes: %d bytes, %v, want none and *LimitError{MaxBytes, 1000}", len(b), err)
			}
		})
	}
	data := archiveOf(t, Tar, reg("a", strings.Repeat("x", 2000), 0o644))
	l := generous
	l.MaxBytes = int64(len(data)) + 1000
	if _, err := pick(t.Context(), data, l, 0); !isLimit(err, MaxBytes, l.MaxBytes) {
		t.Errorf("a tar walked twice with room for one walk: %v, want *LimitError{MaxBytes, %d}", err, l.MaxBytes)
	}
	l.MaxBytes = 2 * int64(len(data))
	if _, err := pick(t.Context(), data, l, 0); err != nil {
		t.Errorf("a tar walked twice with room for both = %v, want nil", err)
	}
	if _, err := pick(t.Context(), data, Limits{MaxBytes: 1, MaxEntries: 1, MaxEntryBytes: 1}, 0); err == nil || !strings.Contains(err.Error(), "MaxDict must be positive") {
		t.Errorf("a zero MaxDict = %v, want it refused", err)
	}
	if _, err := Pick(t.Context(), bytes.NewReader(nil), -1, generous, nil); err == nil {
		t.Error("size -1 = nil, want an error")
	}
	_, err := Pick(t.Context(), failingReaderAt{size: 1 << 10}, 1<<10, generous, nil)
	if !errors.Is(err, ErrSource) || strings.Contains(err.Error(), "secret") {
		t.Errorf("a failing source = %v, want ErrSource without the source's own text", err)
	}
}

func TestPick_ZipEndRecords(t *testing.T) {
	t.Parallel()
	two := zipOf(t, reg("a", "x", 0o644), reg("b", "y", 0o644))
	if list, err := entries(t, toZip64(two, 2, -1), generous); err != nil || len(list) != 2 {
		t.Errorf("ZIP64: %+v, %v; want 2 entries", list, err)
	}
	_, err := entries(t, setRecords(two, 3), generous)
	if err == nil || !strings.Contains(err.Error(), "holds a different number of records") {
		t.Errorf("a lying count = %v, want it refused", err)
	}
	assertNotLimit(t, err)
}

func TestPick_ZipReadRefusals(t *testing.T) {
	t.Parallel()
	l := generous
	l.MaxEntryBytes = 10
	t.Run("declared above MaxInt64", func(t *testing.T) {
		t.Parallel()
		data := zipDeclaring(t, "a", math.MaxUint64, "x")
		if list, err := entries(t, data, l); err != nil || list[0].Size != -1 {
			t.Errorf("listed %+v, %v; want size -1", list, err)
		}
		if _, err := pick(t.Context(), data, l, 0); !isLimit(err, MaxEntryBytes, 10) {
			t.Errorf("Pick = %v, want *LimitError{MaxEntryBytes, 10}", err)
		}
	})
	t.Run("content longer than declared", func(t *testing.T) {
		t.Parallel()
		_, err := pick(t.Context(), zipDeclaring(t, "a", 2, strings.Repeat("x", 8)), l, 0)
		if err == nil {
			t.Fatal("Pick = nil, want an error")
		}
		assertNotLimit(t, err)
	})
	t.Run("unsupported method", func(t *testing.T) {
		t.Parallel()
		_, err := pick(t.Context(), zipMethod(t, "SECRET\n.srt", "x", zipLZMA), l, 0)
		if !errors.Is(err, zip.ErrAlgorithm) || !strings.HasPrefix(err.Error(), "unpack: the entry uses an unsupported compression method") || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("Pick = %v, want it refused with zip.ErrAlgorithm", err)
		}
		assertNotLimit(t, err)
	})
	t.Run("encrypted", func(t *testing.T) {
		t.Parallel()
		data := zipRaw(t, zip.FileHeader{Name: "a", Method: zip.Store, UncompressedSize64: 1, Flags: zipEncrypted}, "x")
		if _, err := pick(t.Context(), data, l, 0); err == nil || !strings.Contains(err.Error(), "the entry is encrypted") {
			t.Errorf("Pick = %v, want it refused as encrypted", err)
		}
		if _, err := extract(t, Zip, data, roomy); err == nil || !strings.Contains(err.Error(), "entry 1: the entry is encrypted") {
			t.Errorf("Extract = %v, want entry 1 refused as encrypted", err)
		}
	})
}

func TestPick_StopsWhenCancelled(t *testing.T) {
	t.Parallel()
	for _, f := range []Format{Tar, TarGz, Zip} {
		data := archiveOf(t, f, reg("a", "x", 0o644), reg("b", "y", 0o644))
		if _, err := pick(cancelledContext(t), data, generous, 0); !errors.Is(err, context.Canceled) {
			t.Errorf("%s, cancelled before = %v, want context.Canceled", f.name(), err)
		}
		for after := 1; after < 8; after++ {
			_, err := pick(&cancelAfter{Context: t.Context(), n: after}, data, generous, 1)
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("%s, cancelled after %d checks = %v, want context.Canceled", f.name(), after, err)
			}
		}
	}
}

func cancelledContext(t *testing.T) context.Context {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

// swapped answers first for the first walk and second from then on, as a file that somebody replaces.
type swapped struct {
	first, second []byte
	now           bool
}

func (s *swapped) ReadAt(p []byte, off int64) (int, error) {
	data := s.first
	if s.now {
		data = s.second
	}
	return bytes.NewReader(data).ReadAt(p, off)
}

// TestPick_RefusesAnotherArchive pins that the content is that of the entry choose saw.
func TestPick_RefusesAnotherArchive(t *testing.T) {
	t.Parallel()
	first := tarOf(t, reg("a", "1", 0o644), reg("b", "", 0o644))
	for name, second := range map[string][]byte{
		"another name": tarOf(t, reg("a", "1", 0o644), reg("c", "", 0o644)),
		"another size": tarOf(t, reg("a", "1", 0o644), reg("b", "22", 0o644)),
		"another kind": tarOf(t, reg("a", "1", 0o644), ent{typ: tar.TypeFifo, name: "b", mode: 0o644}),
		"fewer":        append(tarOf(t, reg("a", "1", 0o644)), make([]byte, 1024)...),
	} {
		src := &swapped{first: first, second: second}
		_, err := Pick(t.Context(), src, int64(len(first)), generous, func([]Entry) ([]int, error) {
			src.now = true
			return []int{1}, nil
		})
		if err == nil || !strings.Contains(err.Error(), "changed while it was read") {
			t.Errorf("%s: Pick = %v, want it refused", name, err)
		}
	}
}

// TestPick_NamesKeepNoHeader pins that a name keeps nothing else of its header in memory: what the bound on all names
// counts is what they take.
func TestPick_NamesKeepNoHeader(t *testing.T) { // not in parallel: it measures the memory of the whole program
	var ents bytes.Buffer
	tw := tar.NewWriter(&ents)
	for i := range 60 {
		hdr := &tar.Header{Name: "\u00e9" + strconv.Itoa(i), Format: tar.FormatPAX, PAXRecords: map[string]string{"comment": strings.Repeat("x", 900_000)}}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	l := generous
	l.MaxEntries, l.MaxBytes = 100, 1<<30
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	if _, err := Pick(t.Context(), bytes.NewReader(ents.Bytes()), int64(ents.Len()), l, func(es []Entry) ([]int, error) {
		runtime.GC()
		runtime.ReadMemStats(&after)
		runtime.KeepAlive(es)
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if held := int64(after.HeapAlloc) - int64(before.HeapAlloc); held > 5<<20 {
		t.Errorf("60 short names hold %d MiB, want next to nothing", held>>20)
	}
}

// several reads the entries at the indexes of data.
func several(t *testing.T, data []byte, l Limits, indexes ...int) ([]File, error) {
	t.Helper()
	return Pick(t.Context(), bytes.NewReader(data), int64(len(data)), l, func([]Entry) ([]int, error) { return indexes, nil })
}

// counted counts the bytes that are read of a source.
type counted struct {
	io.ReaderAt
	n int64
}

func (c *counted) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.ReaderAt.ReadAt(p, off)
	c.n += int64(n)
	return n, err
}

// TestPick_Several pins that several files come in the order they were chosen, in one way through the archive, and that
// MaxBytes bounds them together before the first is read.
func TestPick_Several(t *testing.T) {
	t.Parallel()
	ents := []ent{reg("a", "first", 0o644), dirEnt("d/"), reg("b", strings.Repeat("y", 3000), 0o644), reg("c", "", 0o644), reg("e", "last", 0o644)}
	for _, f := range []Format{Tar, TarGz, Zip} {
		t.Run(f.name(), func(t *testing.T) {
			t.Parallel()
			data := archiveOf(t, f, ents...)
			src := &counted{ReaderAt: bytes.NewReader(data)}
			files, err := Pick(t.Context(), src, int64(len(data)), generous, func([]Entry) ([]int, error) { return []int{4, 0, 3, 2}, nil })
			if err != nil || len(files) != 4 {
				t.Fatalf("Pick = %d files, %v, want 4", len(files), err)
			}
			for k, want := range []string{"last", "first", "", strings.Repeat("y", 3000)} {
				if files[k].Err != nil || files[k].Data == nil || string(files[k].Data) != want {
					t.Errorf("file %d = %d bytes, %v; want %d", k, len(files[k].Data), files[k].Err, len(want))
				}
			}
			if most := 2*int64(len(data)) + 1024; f != Zip && src.n > most {
				t.Errorf("%d bytes of %d were read, want at most %d", src.n, len(data), most)
			}
			if _, err := several(t, data, generous, 0, 2, 0); err == nil || !strings.Contains(err.Error(), "chosen twice") {
				t.Errorf("the same file twice = %v, want it refused", err)
			}
			l := generous
			l.MaxBytes = 2*int64(len(data)) + 3000 + 20_000 // room for both walks of a tar
			l.MaxEntryBytes = l.MaxBytes
			large := archiveOf(t, f, reg("a", strings.Repeat("x", 9000), 0o644), reg("b", strings.Repeat("x", int(l.MaxBytes)-8999), 0o644))
			if f != Tar { // of which the list alone is over it
				if _, err := several(t, large, l, 0, 1); !isLimit(err, MaxBytes, l.MaxBytes) {
					t.Errorf("two files with one byte too many = %v, want *LimitError{MaxBytes, %d}", err, l.MaxBytes)
				}
			}
		})
	}
}

// TestPick_BrokenFile pins that a broken file has its own error and costs no other, and that a call without one good
// file fails.
func TestPick_BrokenFile(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range []struct {
		name, content string
		size          uint64
		method        uint16
	}{
		{"good", "whole", 5, zip.Store},
		{"lies", "longer than it says", 3, zip.Store},
		{"packed", "\xff no deflate", 7, zip.Deflate},
		{"broken", "damaged", 7, zip.Store},
		{"fine", "as well", 7, zip.Store},
	} {
		w, err := zw.CreateRaw(&zip.FileHeader{
			Name: f.name, Method: f.method, UncompressedSize64: f.size, CompressedSize64: uint64(len(f.content)), CRC32: crc32.ChecksumIEEE([]byte(f.content)),
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, f.content)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	data := bytes.Replace(buf.Bytes(), []byte("damaged"), []byte("DAMAGED"), 1)
	l := generous
	l.MaxEntryBytes, l.MaxBytes = 10, 5+3+7+7+7 // no room for more than they say
	files, err := several(t, data, l, 0, 1, 2, 3, 4)
	if err != nil {
		t.Fatal(err)
	}
	if string(files[0].Data) != "whole" || files[0].Err != nil || string(files[4].Data) != "as well" || files[4].Err != nil {
		t.Errorf("the good files = %+v and %+v, want their contents", files[0], files[4])
	}
	for k, f := range files[1:4] {
		if f.Err == nil || f.Err.Error() != "unpack: corrupt zip stream" || f.Data != nil {
			t.Errorf("bad file %d = %+v, want a corrupt zip alone", k, f)
		}
	}
	l.MaxEntryBytes, l.MaxBytes = 7, 1000
	lying := zipDeclaring(t, "lies", 7, "longer than it says")
	if _, err := several(t, lying, l, 0); !isLimit(err, MaxEntryBytes, 7) {
		t.Errorf("a file over the limit that says it is not = %v, want *LimitError{MaxEntryBytes, 7}", err)
	}
	if files, err := several(t, data, l, 2, 1); err == nil || err.Error() != "unpack: corrupt zip stream" || files != nil {
		t.Errorf("two bad ones = %+v, %v; want the first one's error alone", files, err)
	}
}

// TestPick_StreamEnds pins that the files read before a stream breaks are kept, and that all behind it have its error.
func TestPick_StreamEnds(t *testing.T) {
	t.Parallel()
	first := tarOf(t, reg("a", "1", 0o644), reg("b", "", 0o644), reg("c", "3", 0o644))
	src := &swapped{first: first, second: tarOf(t, reg("a", "1", 0o644), reg("x", "", 0o644), reg("c", "3", 0o644))}
	files, err := Pick(t.Context(), src, int64(len(first)), generous, func([]Entry) ([]int, error) {
		src.now = true
		return []int{2, 1, 0}, nil
	})
	if err != nil || string(files[2].Data) != "1" || files[2].Err != nil {
		t.Fatalf("Pick = %+v, %v; want the file before the change", files, err)
	}
	for _, f := range files[:2] {
		if f.Data != nil || f.Err == nil || !strings.Contains(f.Err.Error(), "changed while it was read") {
			t.Errorf("a file from the change on = %+v, want it refused", f)
		}
	}
}

// TestPick_Names pins the bounds on what the list holds in memory.
func TestPick_Names(t *testing.T) {
	t.Parallel()
	if _, err := entries(t, tarOf(t, reg(strings.Repeat("n", maxName), "", 0o644)), generous); err != nil {
		t.Errorf("a name of 4096 bytes = %v, want nil", err)
	}
	if _, err := entries(t, tarOf(t, reg(strings.Repeat("n", maxName+1), "", 0o644)), generous); err == nil || !strings.Contains(err.Error(), "the name is over 4096 bytes") {
		t.Errorf("a name of 4097 bytes = %v, want it refused", err)
	}
	b := &budget{ctxErr: noContext, lim: generous, names: maxNames - 3}
	if err := b.name(1, "abc"); err != nil {
		t.Errorf("names that fill 64 MiB = %v, want nil", err)
	}
	if err := b.name(1, "a"); err == nil || !strings.Contains(err.Error(), "over 64 MiB") {
		t.Errorf("one byte more = %v, want it refused", err)
	}
}

// TestTar_NeedsItsClosingBlocks pins the end of a tar, which archive/tar does not tell: an archive cut right behind an
// entry, or behind content that ends in zeros, is not whole.
func TestTar_NeedsItsClosingBlocks(t *testing.T) {
	t.Parallel()
	whole := tarOf(t, reg("a", "x", 0o644), reg("z", "y"+strings.Repeat("\x00", 4095), 0o644))
	body := bytes.TrimRight(whole, "\x00")
	entriesEnd := (len(body)/512)*512 + 512 + 4095/512*512 // the last block of z's content
	for name, tc := range map[string]struct {
		data []byte
		ok   bool
	}{
		"whole":                     {whole, true},
		"more zeros":                {append(bytes.Clone(whole), make([]byte, 9*1024)...), true},
		"no closing block":          {whole[:entriesEnd], false},
		"one closing block":         {whole[:entriesEnd+512], false},
		"cut behind the first file": {whole[:1024], false},
		"cut in a header":           {whole[:1024+100], false},
		"cut in the content":        {whole[:entriesEnd-700], false},
	} {
		for _, f := range []Format{Tar, TarGz} {
			data := tc.data
			if f == TarGz {
				data = gzipOf(t, data)
			}
			_, eerr := extract(t, f, data, roomy)
			_, perr := pick(t.Context(), data, generous, 0)
			for api, err := range map[string]error{"Extract": eerr, "Pick": perr} {
				if tc.ok != (err == nil) {
					t.Errorf("%s, %s, %s = %v, want whole: %t", name, f.name(), api, err, tc.ok)
				}
				assertNotLimit(t, err)
			}
		}
	}
}

// TestTar_HolesAreBounded pins that a sparse file, whose holes cost no input, is held to MaxBytes when it is stepped
// over.
func TestTar_HolesAreBounded(t *testing.T) {
	t.Parallel()
	b := &budget{ctxErr: noContext, lim: Limits{MaxBytes: 100}}
	ts := &tarStream{b: b, tr: tar.NewReader(strings.NewReader("")), left: 60}
	if err := ts.step(); err != nil {
		t.Errorf("the first 60 of 100 = %v, want nil", err)
	}
	ts = &tarStream{b: b, tr: ts.tr, left: 41} // the second walk of the same call
	if err := ts.step(); !isLimit(err, MaxBytes, 100) {
		t.Errorf("41 more = %v, want *LimitError{MaxBytes, 100}", err)
	}
}

// TestPick_KnowsTheFormat pins the first bytes that no other test reads: a zstd file that begins with a frame to skip,
// as pzstd writes it, and a RAR without its reader.
func TestPick_KnowsTheFormat(t *testing.T) {
	t.Parallel()
	whole := tarOf(t, reg("a", "x", 0o644))
	opt := sealed(seal.Zstd, func(r io.Reader, _ uint32) (io.ReadCloser, error) {
		_, err := io.Copy(io.Discard, r)
		return io.NopCloser(bytes.NewReader(whole)), err
	})
	for _, magic := range []string{"\x28\xb5\x2f\xfd", "\x50\x2a\x4d\x18", "\x5f\x2a\x4d\x18"} {
		if b, err := pick(t.Context(), []byte(magic+"...."), generous, 0, opt); err != nil || string(b) != "x" {
			t.Errorf("%x = %q, %v; want x", magic, b, err)
		}
	}
	if _, err := pick(t.Context(), []byte("Rar!\x1a\x07\x00"), generous, 0); err == nil || !strings.Contains(err.Error(), "pass rar.Reader()") {
		t.Errorf("a RAR without its reader = %v, want it named", err)
	}
	if _, err := pick(t.Context(), []byte("a text Rar!\x1a\x07\x00"), generous, 0); !errors.Is(err, ErrNotArchive) {
		t.Errorf("a text that holds the signature = %v, want ErrNotArchive", err)
	}
}

func TestTarBlock(t *testing.T) {
	t.Parallel()
	b := tarOf(t, reg("a", "x", 0o644))[:512]
	if !tarBlock(b) {
		t.Error("a header = false, want true")
	}
	for i := range b {
		c := bytes.Clone(b)
		if inSum := i >= 148 && i < 156; inSum {
			continue
		}
		if c[i] ^= 0x41; tarBlock(c) {
			t.Errorf("a header with byte %d changed = true, want false", i)
		}
	}
	if tarBlock(make([]byte, 512)) || tarBlock(b[:511]) {
		t.Error("zeros or a short block = true, want false")
	}
	b[0] = 0xe9 // a letter outside ASCII, summed with its sign as the first tars did
	sum := int64(0)
	for i, c := range b {
		if i >= 148 && i < 156 {
			c = ' '
		}
		sum += int64(int8(c)) //nolint:gosec // the sign is the point
	}
	copy(b[148:], strconv.FormatInt(1<<18|sum, 8)[1:]+"\x00 ")
	if !tarBlock(b) {
		t.Error("a header with a signed sum = false, want true as archive/tar reads it")
	}
}

// manyEntries is a zip of n empty entries that exists only as it is read: each record of its list is the same.
type manyEntries struct {
	record, end []byte
	n           int64
}

func (m manyEntries) size() int64 { return m.n*int64(len(m.record)) + int64(len(m.end)) }

func (m manyEntries) ReadAt(p []byte, off int64) (int, error) {
	list, n := m.n*int64(len(m.record)), 0
	for n < len(p) && off < m.size() {
		from := m.end
		at := off - list
		if at < 0 {
			from, at = m.record, off%int64(len(m.record))
		}
		c := copy(p[n:], from[at:])
		n, off = n+c, off+int64(c)
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// TestPick_ManyEntriesCostNoMemory pins that a zip which lists four million entries is refused before its list is in
// memory.
func TestPick_ManyEntriesCostNoMemory(t *testing.T) {
	data := zipOf(t, reg("a", "", 0o644))
	at, size := zipDirectory(data)
	m := manyEntries{record: data[at : at+size], n: 4_000_000}
	m.end = toZip64(data, uint64(m.n), -1)[at+size:]
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := Pick(t.Context(), m, m.size(), generous, nil)
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Error("Pick = nil, want it refused")
	}
	if took := after.TotalAlloc - before.TotalAlloc; took > 10<<20 {
		t.Errorf("Pick = %v after %d bytes of memory, want less than 10 MiB", err, took)
	}
}
