package rar

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/unpack"
	"github.com/cplieger/go/unpack/internal/process"
	"github.com/cplieger/go/unpack/internal/seal"
	"github.com/nwaples/rardecode/v2"
)

func TestMain(m *testing.M) {
	Child()
	os.Exit(m.Run())
}

var limits = unpack.Limits{MaxBytes: 1 << 20, MaxEntries: 100, MaxEntryBytes: 1 << 20, MaxDict: 1 << 22}

func pick(t *testing.T, data []byte, choose func([]unpack.Entry) (int, error)) ([]byte, error) {
	t.Helper()
	files, err := unpack.Pick(t.Context(), bytes.NewReader(data), int64(len(data)), limits, func(es []unpack.Entry) ([]int, error) {
		i, err := choose(es)
		return []int{i}, err
	}, Reader())
	if err != nil {
		return nil, err
	}
	return files[0].Data, files[0].Err
}

func index(i int) func([]unpack.Entry) (int, error) {
	return func([]unpack.Entry) (int, error) { return i, nil }
}

func extract(t *testing.T, data []byte) (string, error) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	_, err = unpack.Extract(t.Context(), root, bytes.NewReader(data), unpack.Rar, limits, Reader())
	return dir, err
}

var three = []file{
	{name: "d", dir: true, mode: 0o755},
	{name: "d/a.srt", content: "subtitle", mode: 0o644},
	{name: "tool", content: "#!", mode: 0o4755},
	{name: "empty", mode: 0o600},
}

// both are the same archive in both forms, whole and behind a program that would unpack it.
func both(files ...file) map[string][]byte {
	five, four := rar5(0, files...), join(rar4(0, files...), end4)
	stub := bytes.Repeat([]byte("Rar! is not here "), 1000)
	return map[string][]byte{"RAR 5": five, "RAR 4": four, "RAR 4 without a closing block": rar4(0, files...), "RAR 5 behind a program": join(stub, five), "RAR 4 behind a program": join(stub, four)}
}

func TestReader_ListsAndReads(t *testing.T) {
	t.Parallel()
	want := []unpack.Entry{
		{Name: "d", Dir: true}, {Name: "d/a.srt", Size: 8, Packed: 8, Regular: true}, {Name: "tool", Size: 2, Packed: 2, Regular: true}, {Name: "empty", Regular: true},
	}
	for name, data := range both(three...) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got []unpack.Entry
			content, err := pick(t, data, func(es []unpack.Entry) (int, error) {
				got = es
				return 1, nil
			})
			if err != nil || string(content) != "subtitle" || !slices.Equal(got, want) {
				t.Errorf("Pick = %q, %v from %+v; want subtitle from %+v", content, err, got, want)
			}
			dir, err := extract(t, data)
			if err != nil {
				t.Fatalf("Extract = %v, want nil", err)
			}
			for name, want := range map[string]string{"d/a.srt": "subtitle", "tool": "#!", "empty": ""} {
				if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != want {
					t.Errorf("%s = %q, %v; want %q", name, b, err, want)
				}
			}
			if fi, err := os.Stat(filepath.Join(dir, "tool")); err != nil || fi.Mode() != 0o755 {
				t.Errorf("tool = %v, %v; want -rwxr-xr-x", fi.Mode(), err)
			}
		})
	}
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

// TestReader_Several pins that several files come out of one way through the archive, that MaxBytes is for their contents
// alone, and that a broken one costs no other.
func TestReader_Several(t *testing.T) {
	t.Parallel()
	for name, data := range both(three...) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := limits
			l.MaxBytes = int64(len("subtitle") + len("#!"))
			for _, tc := range []struct {
				data []byte
				bad  bool
			}{{data, false}, {bytes.Replace(data, []byte("subtitle"), []byte("subtitlE"), 1), true}} {
				src := &counted{ReaderAt: bytes.NewReader(tc.data)}
				files, err := unpack.Pick(t.Context(), src, int64(len(tc.data)), l, func([]unpack.Entry) ([]int, error) { return []int{3, 2, 1}, nil }, Reader())
				if err != nil || len(files) != 3 {
					t.Fatalf("Pick = %d files, %v; want 3", len(files), err)
				}
				ways := int64(2) // one for the list and one for all files
				if tc.bad {
					ways++ // for those behind the broken one
				}
				if most := (ways+2)*int64(len(tc.data)) + 1024; src.n > most { // and to find where it begins
					t.Errorf("%d bytes of %d were read, want at most %d", src.n, len(tc.data), most)
				}
				if files[0].Err != nil || len(files[0].Data) != 0 || files[1].Err != nil || string(files[1].Data) != "#!" {
					t.Errorf("the others = %+v, want an empty one and #!", files[:2])
				}
				f := files[2]
				if !tc.bad && (f.Err != nil || string(f.Data) != "subtitle") {
					t.Errorf("the first = %+v, want subtitle", f)
				}
				if tc.bad && (f.Data != nil || f.Err == nil || f.Err.Error() != "unpack: corrupt rar stream") {
					t.Errorf("the broken one = %+v, want a corrupt rar alone", f)
				}
			}
		})
	}
}

// TestReader_SeveralBroken pins which files a broken one costs: in a solid chain those behind it, and else none.
func TestReader_SeveralBroken(t *testing.T) {
	t.Parallel()
	const solid = 1 << 6
	whole := []file{{name: "a", content: "first"}, {name: "b", content: "second", packed: solid}, {name: "c", content: "third"}, {name: "e", packed: solid}}
	twice := bytes.Replace(bytes.Replace(rar5(0, whole...), []byte("first"), []byte("FIRST"), 1), []byte("third"), []byte("THIRD"), 1)
	short := slices.Clone(whole)
	short[0].size = 9
	short[1].packed = 0
	if _, err := pick(t, twice, index(2)); err == nil {
		t.Error("a broken file alone = nil, want an error")
	}
	for name, tc := range map[string]struct {
		data []byte
		want []string // "" for a broken one
	}{
		"whole":                {rar5(0, whole...), []string{"first", "second", "third"}},
		"broken, then solid":   {bytes.Replace(rar5(0, whole...), []byte("first"), []byte("FIRST"), 1), []string{"", "", "third"}},
		"shorter than it says": {rar5(0, short...), []string{"", "second", "third"}},
		"broken in the middle": {bytes.Replace(rar5(0, short[1:]...), []byte("third"), []byte("THIRD"), 1), []string{"second", "", ""}},
	} {
		files, err := unpack.Pick(t.Context(), bytes.NewReader(tc.data), int64(len(tc.data)), limits, func([]unpack.Entry) ([]int, error) { return []int{0, 1, 2}, nil }, Reader())
		if err != nil {
			t.Errorf("%s: Pick = %v, want nil", name, err)
			continue
		}
		for k, want := range tc.want {
			if f := files[k]; string(f.Data) != want || (f.Err == nil) != (want != "") || f.Err != nil && f.Err.Error() != "unpack: corrupt rar stream" {
				t.Errorf("%s: file %d = %+v, want %q", name, k, f, want)
			}
		}
	}
}

// TestReader_LongLink pins that a link's target, which the list has no use for, takes no room in it.
func TestReader_LongLink(t *testing.T) {
	t.Parallel()
	link := file{name: "l", link: 1, target: strings.Repeat("long/", 12_000)}
	data := rar5(0, link, link, file{name: "a", content: "x"})
	l := limits
	l.MaxBytes, l.MaxEntries = 1, 3
	files, err := unpack.Pick(t.Context(), bytes.NewReader(data), int64(len(data)), l, func([]unpack.Entry) ([]int, error) { return []int{2}, nil }, Reader())
	if err != nil || string(files[0].Data) != "x" {
		t.Errorf("Pick = %+v, %v; want x", files, err)
	}
}

// TestReader_CutOff pins that an archive cut at any byte is not whole, but for the one place nobody can see: between two
// files of the older form.
func TestReader_CutOff(t *testing.T) {
	t.Parallel()
	five, four := rar5(0, three...), rar4(0, three...)
	unseen := map[int]bool{}
	for i := range three {
		unseen[len(rar4(0, three[:i]...))] = true
	}
	for name, data := range map[string][]byte{"RAR 5": five, "RAR 4": four} {
		for n := len(sig5); n < len(data); n += 1 + rand.IntN(6) {
			err := convert(bytes.NewReader(data[:n]), io.Discard, seal.Call{MaxDict: 1 << 22})
			if whole := name == "RAR 4" && unseen[n]; whole != (err == nil) {
				t.Errorf("%s cut to %d of %d bytes = %v, want it taken for whole: %t", name, n, len(data), err, whole)
			}
		}
		if _, err := extract(t, data[:len(data)-3]); err == nil {
			t.Errorf("Extract of %s without its last bytes = nil, want an error", name)
		}
	}
}

func TestReader_Links(t *testing.T) {
	t.Parallel()
	four := join(rar4(0, file{name: "a", content: "x", mode: 0o644}, file{name: "l", content: "a", mode: 0o120777}), end4)
	five := rar5(0, file{name: "a", content: "x", mode: 0o644}, file{name: "l", link: 1, target: "a"}, file{name: "h", link: 4, target: "a"})
	for name, data := range map[string][]byte{"RAR 4": four, "RAR 5": five} {
		dir, err := extract(t, data)
		if err != nil {
			t.Fatalf("%s: Extract = %v, want nil", name, err)
		}
		if target, err := os.Readlink(filepath.Join(dir, "l")); err != nil || target != "a" {
			t.Errorf("%s: l points to %q, %v; want a", name, target, err)
		}
	}
	for name, data := range map[string][]byte{
		"a link that leaves the folder":    rar5(0, file{name: "l", link: 1, target: "../../etc/passwd"}),
		"one of the older form":            join(rar4(0, file{name: "l", content: "../x", mode: 0o120777}), end4),
		"a hard link to what is not there": rar5(0, file{name: "h", link: 4, target: "a"}),
		"a junction of Windows":            rar5(0, file{name: "j", link: 3, target: "a"}),
		"a name that leaves the folder":    rar5(0, file{name: "../x", content: "x"}),
	} {
		dir, err := extract(t, data)
		if err == nil || strings.Contains(err.Error(), "etc") {
			t.Errorf("%s: Extract = %v, want it refused without its name", name, err)
		}
		if es, _ := os.ReadDir(dir); len(es) != 0 {
			t.Errorf("%s left %v", name, es)
		}
	}
}

func TestReader_Refusals(t *testing.T) {
	t.Parallel()
	secret := []file{{name: "a", content: "x"}, {name: "SECRET", content: "sixteen bytes ..", encrypted: true}}
	for name, tc := range map[string]struct {
		data []byte
		want string
	}{
		"RAR 5, goes on elsewhere": {rar5(1, three...), "goes on in another file"},
		"RAR 5, the second part":   {join(sig5, block5(vint(1), vint(0), vint(3), vint(1))), "goes on in another file"},
		"RAR 4, the second part":   {join(rar4(1, file{name: "SECRET", content: "x", second: true}), end4), "goes on in another file"},
		"RAR 5, a dictionary of 32 MiB": {
			rar5(0, file{name: "SECRET", content: "x", packed: 8<<10 | 3<<7 | 1<<6}), "exceeds max_dict",
		},
		"RAR 5, encrypted list": {join(sig5, block5(vint(4), vint(0), vint(0), vint(0), []byte{15}, make([]byte, 16))), "the archive is encrypted"},
		"RAR 4, encrypted list": {rar4(0x80, three...), "the archive is encrypted"},
		"RAR 5, encrypted file": {rar5(0, secret...), "the entry is encrypted"},
		"RAR 4, encrypted file": {join(rar4(0, secret...), end4), "the entry is encrypted"},
		"no size":               {rar5(0, file{name: "SECRET", content: "x", unknown: true}), "unsupported type"},
		"another sum":           {bytes.Replace(rar5(0, three...), []byte("subtitle"), []byte("subtitlE"), 1), "corrupt rar stream"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := extract(t, tc.data)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "SECRET") {
				t.Errorf("Extract = %v, want %q", err, tc.want)
			}
		})
	}
	for name, data := range map[string][]byte{"RAR 5": rar5(0, secret...), "RAR 4": join(rar4(0, secret...), end4)} {
		if _, err := pick(t, data, func(es []unpack.Entry) (int, error) {
			if e := es[1]; !e.Encrypted || e.Size != 16 {
				t.Errorf("%s: the encrypted one is listed as %+v, want its size of 16", name, e)
			}
			return 0, nil
		}); err != nil {
			t.Error(err)
		}
		if b, err := pick(t, data, index(0)); err != nil || string(b) != "x" {
			t.Errorf("%s: a file beside an encrypted one = %q, %v; want x", name, b, err)
		}
		if _, err := pick(t, data, index(1)); err == nil || !strings.Contains(err.Error(), "the entry is encrypted") {
			t.Errorf("%s: the encrypted one = %v, want it refused", name, err)
		}
	}
	if _, err := pick(t, bytes.Replace(rar5(0, three...), []byte("subtitle"), []byte("subtitlE"), 1), index(1)); err == nil {
		t.Error("Pick of a file with another sum = nil, want an error")
	}
}

// TestEntry_Sizes pins that a size no archive can have is refused before anything is read by it.
func TestEntry_Sizes(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]*rardecode.FileHeader{"packed": {PackedSize: -1}, "unpacked": {UnPackedSize: -1}} {
		if err := entry(nil, nil, h, false); !errors.Is(err, errSize) {
			t.Errorf("%s size below 0 = %v, want errSize", name, err)
		}
	}
}

// TestReader_Samples reads archives that RAR itself wrote.
func TestReader_Samples(t *testing.T) {
	t.Parallel()
	names, err := filepath.Glob(filepath.Join("testdata", "*.rar"))
	if err != nil || len(names) == 0 {
		t.Fatalf("no samples: %v", err)
	}
	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		dir, err := extract(t, data)
		if err != nil {
			t.Errorf("%s: Extract = %v, want nil", name, err)
			continue
		}
		var list []unpack.Entry
		if _, err := pick(t, data, func(es []unpack.Entry) (int, error) {
			list = es
			return 0, fs.ErrNotExist
		}); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s: Pick = %v", name, err)
		}
		for i, e := range list {
			if !e.Regular {
				continue
			}
			want, err := os.ReadFile(filepath.Join(dir, e.Name))
			got, perr := pick(t, data, index(i))
			if err != nil || perr != nil || !bytes.Equal(got, want) || int64(len(got)) != e.Size {
				t.Errorf("%s: entry %d = %d bytes, %v; Extract wrote %d, %v; listed %d", name, i, len(got), perr, len(want), err, e.Size)
			}
		}
	}
}

func TestReader_StopsWhenCancelled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	data := rar5(0, three...)
	if _, err := unpack.Pick(ctx, bytes.NewReader(data), int64(len(data)), limits, func([]unpack.Entry) ([]int, error) { return []int{1}, nil }, Reader()); !errors.Is(err, context.Canceled) {
		t.Errorf("Pick = %v, want context.Canceled", err)
	}
}

// asked is a RAR whose first Read looks at the child that is about to get it.
type asked struct {
	io.Reader
	look func()
}

func (a *asked) Read(p []byte) (int, error) {
	if a.look != nil {
		a.look()
		a.look = nil
	}
	return a.Reader.Read(p)
}

// childOf is the folder in /proc of the one child that runs. No test beside it may start another.
func childOf(t *testing.T) string {
	t.Helper()
	names, err := filepath.Glob("/proc/[0-9]*/cmdline")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		b, _ := os.ReadFile(name)
		status, _ := os.ReadFile(filepath.Join(filepath.Dir(name), "status"))
		if string(b) == childName+"\x00" &&
			bytes.Contains(status, fmt.Appendf(nil, "\nPPid:\t%d\n", os.Getpid())) {
			return filepath.Dir(name)
		}
	}
	t.Error("no child is there")
	return "/nonexistent"
}

// read reads a small RAR in a child of its own, which look sees before it gets the first byte of it. Of the 20 seconds
// that the call has, 5 are used.
func read(t *testing.T, dict uint32, look func(proc string)) error {
	t.Helper()
	src := &asked{bytes.NewReader(rar5(0, three...)), func() { look(childOf(t)) }}
	const before = 5 * time.Second
	used := before
	r, err := start(t.Context(), src, seal.Call{MaxBytes: 40 << 20, MaxDict: dict, What: seal.List, Used: &used})
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(io.Discard, r)
	if used <= before {
		t.Error("the child's time was not counted")
	}
	return err
}

// TestReader_SharesItsTime pins that the children of one call have one bound on their time together.
func TestReader_SharesItsTime(t *testing.T) {
	t.Parallel()
	used := 20 * time.Second                                                                                                              // all there is for 40 MiB
	if _, err := start(t.Context(), strings.NewReader(""), seal.Call{MaxBytes: 40 << 20, MaxDict: 1, Used: &used}); err != seal.ErrTime { //nolint:errorlint // the value itself, by contract
		t.Errorf("start = %v, want ErrTime", err)
	}
}

// TestReader_SourceFails pins that a source which fails inside a chosen file says nothing about the archive.
func TestReader_SourceFails(t *testing.T) {
	t.Parallel()
	data := rar5(0, file{name: "a", content: strings.Repeat("large", 50_000)}, file{name: "b", content: "x"})
	l := limits
	src := &failing{ReaderAt: bytes.NewReader(data)}
	files, err := unpack.Pick(t.Context(), src, int64(len(data)), l, func([]unpack.Entry) ([]int, error) {
		src.from = 100_000
		return []int{0, 1}, nil
	}, Reader())
	if !errors.Is(err, unpack.ErrSource) || files != nil {
		t.Errorf("Pick = %d files, %v; want ErrSource alone", len(files), err)
	}
}

// TestReader_SourceFailsBehindABrokenFile pins that the call then names the source, for which another try can help.
func TestReader_SourceFailsBehindABrokenFile(t *testing.T) {
	t.Parallel()
	data := bytes.Replace(rar5(0, file{name: "a", content: "first"}, file{name: "b", content: strings.Repeat("large", 180_000)}), []byte("first"), []byte("FIRST"), 1)
	src := &spent{ReaderAt: bytes.NewReader(data), left: 1 << 40}
	files, err := unpack.Pick(t.Context(), src, int64(len(data)), limits, func([]unpack.Entry) ([]int, error) {
		src.left = 500_000 // enough to meet the broken one, and not for the other behind it
		return []int{0, 1}, nil
	}, Reader())
	if !errors.Is(err, unpack.ErrSource) || files != nil {
		t.Errorf("Pick = %d files, %v; want ErrSource alone", len(files), err)
	}
}

// spent is a source that fails once left bytes were read.
type spent struct {
	io.ReaderAt
	left int64
}

func (s *spent) ReadAt(p []byte, off int64) (int, error) {
	if s.left -= int64(len(p)); s.left < 0 {
		return 0, errors.New("the share is gone")
	}
	return s.ReaderAt.ReadAt(p, off)
}

// failing is a source that fails from a place on, once that is set.
type failing struct {
	io.ReaderAt
	from int64
}

func (f *failing) ReadAt(p []byte, off int64) (int, error) {
	if f.from > 0 && off+int64(len(p)) > f.from {
		return 0, errors.New("the share is gone")
	}
	return f.ReaderAt.ReadAt(p, off)
}

// TestReader_BoundsItsChild pins that the child is bounded before it gets the first byte, and that a machine without
// memory ends it before the app.
func TestReader_BoundsItsChild(t *testing.T) {
	const dict = 1<<22 + 7
	var seconds, memory, first string
	if err := read(t, dict, func(proc string) {
		b, _ := os.ReadFile(filepath.Join(proc, "limits"))
		for line := range strings.Lines(string(b)) {
			if rest, ok := strings.CutPrefix(line, "Max cpu time"); ok {
				seconds = strings.Fields(rest)[0]
			}
			if rest, ok := strings.CutPrefix(line, "Max data size"); ok {
				memory = strings.Fields(rest)[1]
			}
		}
		b, _ = os.ReadFile(filepath.Join(proc, "oom_score_adj"))
		first = strings.TrimSpace(string(b))
	}); err != nil {
		t.Error(err)
	}
	wantMemory := strconv.Itoa(256<<20 + 3*dict)
	if process.Raced {
		wantMemory = "unlimited"
	}
	if seconds != "15" || memory != wantMemory || first != "1000" {
		t.Errorf("the child has %q seconds, %q bytes and %q, want 15, %s and 1000", seconds, memory, first, wantMemory)
	}
}

// TestReader_KilledChild pins that a child which somebody ends says nothing about the archive.
func TestReader_KilledChild(t *testing.T) {
	err := read(t, 1<<22, func(proc string) {
		if pid, _ := strconv.Atoi(filepath.Base(proc)); pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	if want := (seal.ProgramError{Ended: true}); err != want { //nolint:errorlint // the value itself, by contract
		t.Errorf("a killed child = %v, want %v", err, want)
	}
}

// TestConvert_StopsBehindTheChosen pins that what stands behind the chosen file is not looked at.
func TestConvert_StopsBehindTheChosen(t *testing.T) {
	t.Parallel()
	cut := rar5(0, three[1])
	cut = append(cut[:len(cut)-8], "no block"...) // in place of the closing one
	c := seal.Call{What: seal.Chosen, Files: []int{0}, MaxDict: 1 << 22}
	if err := convert(bytes.NewReader(cut), io.Discard, c); err != nil {
		t.Errorf("the first file = %v, want nil", err)
	}
	c.What = seal.All
	if err := convert(bytes.NewReader(cut), io.Discard, c); err == nil {
		t.Error("the whole archive = nil, want an error")
	}
}

// TestReader_NeedsTheChild pins that an app whose main does not call Child is told so, and not run a second time.
func TestReader_NeedsTheChild(t *testing.T) {
	called.Store(false)
	defer called.Store(true)
	if _, err := pick(t, rar5(0, three...), index(1)); !errors.Is(err, unpack.ErrProgram) || !strings.Contains(err.Error(), "rar.Child is not called at the start of main") {
		t.Errorf("Pick = %v, want the missing call named", err)
	}
}

// FuzzBlocks holds the walk over the older form to what it says of the same bytes in one piece, however they are cut
// into reads, and to an end that is one only where a block ends.
func FuzzBlocks(f *testing.F) {
	for _, data := range both(three...) {
		f.Add(data, uint8(3))
	}
	f.Add(rar4(0), uint8(1))
	f.Fuzz(func(t *testing.T, data []byte, step uint8) {
		var whole, pieces blocks
		whole.read(data)
		for p := range slices.Chunk(data, int(step)+1) {
			pieces.read(p)
		}
		if whole.between() != pieces.between() {
			t.Fatalf("in one piece %t, in pieces of %d %t", whole.between(), int(step)+1, pieces.between())
		}
		if whole.between() && !bytes.Contains(data, sig4) {
			t.Fatal("an end without a signature")
		}
	})
}
