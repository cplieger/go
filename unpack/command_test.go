package unpack

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/cplieger/go/unpack/internal/seal"
)

// programEnv makes the test binary, run by [Command], act as a decompressor instead of running the tests.
const programEnv = "UNPACK_TEST_PROGRAM"

func TestMain(m *testing.M) {
	switch os.Getenv(programEnv) {
	case "":
		os.Exit(m.Run())
	case "gunzip":
		z, err := gzip.NewReader(os.Stdin)
		if err != nil {
			os.Exit(1)
		}
		if _, err := io.Copy(os.Stdout, z); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	case "fail":
		_, _ = os.Stdout.WriteString("partial")
		_, _ = os.Stderr.WriteString("what it says")
		os.Exit(3)
	case "early":
		_, _ = os.Stdout.WriteString("all it gives")
		os.Exit(0)
	case "hang":
		time.Sleep(time.Hour)
		os.Exit(0)
	case "killed":
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		time.Sleep(time.Hour)
	case "tell":
		_, _ = io.Copy(io.Discard, os.Stdin)
		var l syscall.Rlimit
		_ = syscall.Getrlimit(syscall.RLIMIT_DATA, &l)
		said := append(append(os.Args[1:], os.Environ()...), "memory "+strconv.FormatUint(l.Max, 10))
		_, _ = os.Stdout.WriteString(strings.Join(said, "\n"))
		os.Exit(0)
	}
	os.Exit(2)
}

// ample is more than a Go program takes, also with the race detector. A real program gets programMemory.
const ample = 1 << 60

// program is Command running this test binary in mode.
func program(f Format, mode string, env ...string) Option {
	return command(f, os.Args[0], append(env, programEnv+"="+mode), ample)
}

func TestCommand_Completes(t *testing.T) {
	t.Parallel()
	want := bytes.Repeat([]byte("hello child\n"), 100_000) // more than a pipe holds, both ways
	got, err := decompress(t, gzipOf(t, want), Xz, 1<<30, program(Xz, "gunzip"))
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("Decompress = %d bytes, %v, want %d bytes", len(got), err, len(want))
	}
	dst, err := extract(t, TarZstd, gzipOf(t, tarOf(t, reg("a", "x", 0o644))), roomy, program(Zstd, "gunzip"))
	if err != nil {
		t.Fatalf("Extract = %v, want nil", err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "a")); err != nil || string(b) != "x" {
		t.Errorf("a = %q, %v; want x", b, err)
	}
}

// TestCommand_GetsItsLimitAndNothingElse pins the arguments, the environment and the memory of the program.
func TestCommand_GetsItsLimitAndNothingElse(t *testing.T) {
	t.Setenv("UNPACK_TEST_SECRET", "of the app")
	for _, tc := range []struct {
		want []string
		dict uint32
		f    Format
	}{
		{f: Xz, dict: 64 << 20, want: []string{"XZ_DEFAULTS=--threads=1 --memlimit-decompress=" + strconv.Itoa(68<<20), "XZ_OPT="}},
		{f: Zstd, dict: 64 << 20, want: []string{"--memory=" + strconv.Itoa(64<<20)}},
		{f: Zstd, dict: 1<<32 - 1, want: []string{"--memory=2147483648"}}, // zstd takes no larger one
	} {
		f := tc.f
		want := append(tc.want, "-dc", "PATH=/bin", programEnv+"=tell", "memory "+strconv.FormatUint(given(t, uint64(tc.dict)+ample), 10))
		rc, err := Decompress(t.Context(), strings.NewReader("x"), f, 1<<20, tc.dict, program(f, "tell", "PATH=/bin"))
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Split(string(b), "\n")
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: arguments and environment = %q, want %q", f.name(), got, want)
		}
	}
}

// given is the data limit a program gets that is to have limit: no program can have more than this process may.
func given(t *testing.T, limit uint64) uint64 {
	t.Helper()
	var own syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_DATA, &own); err != nil {
		t.Fatal(err)
	}
	return min(limit, own.Max)
}

// TestCommand_NotStarted pins that a program that cannot be started says nothing about the input.
func TestCommand_NotStarted(t *testing.T) {
	t.Parallel()
	const want = "unpack: the program could not be started: no such file or directory"
	opt := Command(Xz, "/nonexistent/xz", nil)
	if _, err := decompress(t, []byte("input"), Xz, 1<<20, opt); !errors.Is(err, ErrProgram) || !errors.Is(err, fs.ErrNotExist) || err.Error() != want {
		t.Errorf("Decompress = %v, want ErrProgram and fs.ErrNotExist, %q", err, want)
	}
	if _, err := extract(t, TarXz, []byte("input"), roomy, opt); !errors.Is(err, ErrProgram) || err.Error() != want {
		t.Errorf("Extract = %v, want ErrProgram, %q", err, want)
	}
}

// TestCommand_EndedFromOutside pins that a program that somebody killed says nothing about the input.
func TestCommand_EndedFromOutside(t *testing.T) {
	t.Parallel()
	const want = "unpack: the program was ended from outside"
	if _, err := decompress(t, []byte("input"), Xz, 1<<20, program(Xz, "killed")); !errors.Is(err, ErrProgram) || err.Error() != want {
		t.Errorf("Decompress = %v, want ErrProgram, %q", err, want)
	}
}

// TestCommand_Fails pins that a program that exits non-zero, or that ends before it has read its input, fails the call
// as a corrupt stream, whose text names neither its status nor its output.
func TestCommand_Fails(t *testing.T) {
	t.Parallel()
	for _, input := range [][]byte{[]byte("input"), bytes.Repeat([]byte("input"), 100_000)} {
		testCommandFails(t, input)
	}
}

func testCommandFails(t *testing.T, large []byte) {
	t.Helper()
	for name, opt := range map[string]Option{
		"exits non-zero":      program(Xz, "fail"),
		"leaves its input":    program(Xz, "early"),
		"exits in every mode": program(Xz, "no such mode"),
	} {
		_, err := decompress(t, large, Xz, 1<<20, opt)
		if err == nil || err.Error() != "unpack: corrupt xz stream" || errors.Unwrap(err) != nil {
			t.Errorf("%s: Decompress = %v, want a corrupt xz stream with no cause", name, err)
		}
		if _, err := extract(t, TarXz, large, roomy, opt); err == nil {
			t.Errorf("%s: Extract = nil, want an error", name)
		}
	}
}

func TestCommand_StopsWhenCancelled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	r, err := Decompress(ctx, strings.NewReader("input"), Zstd, 1<<20, 1<<20, program(Zstd, "hang"))
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, err := io.ReadAll(r); !errors.Is(err, context.Canceled) {
		t.Errorf("ReadAll = %v, want context.Canceled", err)
	}
	if err := r.Close(); err != nil {
		t.Errorf("Close = %v, want nil", err)
	}
}

// TestCommand_ClosedEarly pins that a Close in the middle of the stream ends the program and has read the source for
// the last time when it returns.
func TestCommand_ClosedEarly(t *testing.T) {
	t.Parallel()
	src := &endless{}
	r, err := Decompress(t.Context(), src, Xz, 1<<20, 1<<20, program(Xz, "hang"))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Errorf("Close = %v, want nil", err)
	}
	reads := src.reads.Load()
	time.Sleep(20 * time.Millisecond)
	if now := src.reads.Load(); now != reads {
		t.Errorf("the source was read %d times after Close", now-reads)
	}
	if _, err := r.Read(make([]byte, 1)); err == nil || !strings.Contains(err.Error(), "is closed") {
		t.Errorf("Read after Close = %v, want it refused", err)
	}
}

type endless struct{ reads atomic.Int64 }

func (e *endless) Read(p []byte) (int, error) {
	e.reads.Add(1)
	return len(p), nil
}

func TestCommand_PastTheLimit(t *testing.T) {
	t.Parallel()
	_, err := decompress(t, gzipOf(t, bytes.Repeat([]byte("x"), 1<<20)), Xz, 1000, program(Xz, "gunzip"))
	if !isLimit(err, MaxBytes, 1000) {
		t.Errorf("Decompress = %v, want *LimitError{MaxBytes, 1000}", err)
	}
}

func TestCommand_Refusals(t *testing.T) {
	t.Parallel()
	for want, opt := range map[string]Option{
		"needs an absolute path": Command(Xz, "xz", nil), "takes Xz or Zstd": Command(Gz, "/bin/gzip", nil), "is empty": {},
	} {
		if _, err := decompress(t, []byte("x"), Gz, 1, opt); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Decompress = %v, want %q", err, want)
		}
	}
}

// installed is the path of a program of the system, which the checks at GitHub have.
func installed(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	switch {
	case err == nil:
		return path
	case os.Getenv("CI") != "":
		t.Fatal(name + " is not installed")
	}
	t.Skip(name + " is not installed")
	return ""
}

func packed(t *testing.T, content []byte, path string, args ...string) []byte {
	t.Helper()
	c := exec.CommandContext(t.Context(), path, args...)
	c.Stdin = bytes.NewReader(content)
	b, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestCommand_RealPrograms runs the system's own programs: what they packed comes back, a dictionary above the limit is
// refused, and trailing garbage is no end.
func TestCommand_RealPrograms(t *testing.T) {
	t.Parallel()
	content := bytes.Repeat([]byte("a line that packs well\n"), 400_000) // 9 MB, above both limits below
	for f, args := range map[Format][]string{Xz: {"-6", "-c"}, Zstd: {"--ultra", "-22", "-c"}} {
		name := map[Format]string{Xz: "xz", Zstd: "zstd"}[f]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := installed(t, name)
			packed := packed(t, content, path, args...)
			read := func(data []byte, maxDict uint32) ([]byte, error) {
				rc, err := Decompress(t.Context(), bytes.NewReader(data), f, 64<<20, maxDict, Command(f, path, nil))
				if err != nil {
					return nil, err
				}
				defer func() { _ = rc.Close() }()
				return io.ReadAll(rc)
			}
			if got, err := read(packed, 128<<20); err != nil || !bytes.Equal(got, content) {
				t.Errorf("Decompress = %d bytes, %v; want %d", len(got), err, len(content))
			}
			if _, err := read(packed, 1<<20); err == nil {
				t.Error("a dictionary of 8 MiB under a limit of 1 MiB = nil, want an error")
			}
			if _, err := read(append(bytes.Clone(packed), "garbage"...), 128<<20); err == nil {
				t.Error("garbage behind the stream = nil, want an error")
			}
			if _, err := read(packed[:len(packed)-5], 128<<20); err == nil {
				t.Error("a cut stream = nil, want an error")
			}
		})
	}
}

// TestCommand_ZstdReadsXz pins that a part in the format of xz, which zstd reads without its own limit, gets no more
// memory than the call allows.
func TestCommand_ZstdReadsXz(t *testing.T) {
	t.Parallel()
	zstd, xz := installed(t, "zstd"), installed(t, "xz")
	first := packed(t, []byte("first "), zstd, "-c")
	for dict, fits := range map[string]bool{"1MiB": true, "512MiB": false} {
		data := append(bytes.Clone(first), packed(t, []byte("second"), xz, "-c", "--lzma2=preset=0,dict="+dict)...)
		got, err := decompress(t, data, Zstd, 1<<20, Command(Zstd, zstd, nil))
		if (err == nil) != fits || fits && string(got) != "first second" {
			t.Errorf("a dictionary of %s = %q, %v; want it read: %v", dict, got, err, fits)
		}
	}
}

// closeCounter is a decoder whose Close fails, counting its calls.
type closeCounter struct {
	io.Reader
	closes int
}

func (c *closeCounter) Close() error {
	c.closes++
	return errors.New("close failed")
}

// failingDecoder returns a decoder that gives content, reads its whole input and fails its Close.
func failingDecoder(content string) (*closeCounter, Option) {
	cc := &closeCounter{}
	return cc, sealed(seal.Zstd, func(r io.Reader, _ uint32) (io.ReadCloser, error) {
		cc.Reader = io.MultiReader(strings.NewReader(content), drained{r})
		return cc, nil
	})
}

// drained is an empty reader that reads r to its end first.
type drained struct{ r io.Reader }

func (d drained) Read([]byte) (int, error) {
	_, err := io.Copy(io.Discard, d.r)
	if err == nil {
		err = io.EOF
	}
	return 0, err
}

// TestDecoder_ClosedOnce pins that a decoder is closed once: at the end, where its error fails the last Read, and
// before the end, where its error is dropped, since it was stopped on purpose.
func TestDecoder_ClosedOnce(t *testing.T) {
	t.Parallel()
	cc, opt := failingDecoder("data")
	if _, err := decompress(t, []byte("x"), Zstd, 1<<20, opt); err == nil || err.Error() != "unpack: corrupt zst stream" {
		t.Errorf("read to the end = %v, want the failed Close as a corrupt stream", err)
	}
	if cc.closes != 1 {
		t.Errorf("closed %d times at the end, want 1", cc.closes)
	}
	cc, opt = failingDecoder("data")
	r, err := Decompress(t.Context(), strings.NewReader("x"), Zstd, 1<<20, 1<<20, opt)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := r.Close(); err != nil {
			t.Errorf("Close before the end = %v, want nil", err)
		}
	}
	if cc.closes != 1 {
		t.Errorf("closed %d times before the end, want 1", cc.closes)
	}
	whole := string(tarOf(t, reg("a", "x", 0o644)))
	cc, opt = failingDecoder(whole)
	if _, err := extract(t, TarZstd, nil, roomy, opt); err == nil || err.Error() != "unpack: corrupt tar.zst stream" {
		t.Errorf("Extract of a whole tar whose decoder fails its Close = %v, want a corrupt stream", err)
	}
	if cc.closes != 1 {
		t.Errorf("closed %d times by Extract, want 1", cc.closes)
	}
}

// TestDecoder_LeavesNothingBehind pins that an end the decoder reports is none while the source goes on.
func TestDecoder_LeavesNothingBehind(t *testing.T) {
	t.Parallel()
	opt := sealed(seal.Zstd, func(io.Reader, uint32) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("data")), nil })
	if _, err := decompress(t, nil, Zstd, 100, opt); err != nil {
		t.Errorf("an empty rest = %v, want nil", err)
	}
	if _, err := decompress(t, []byte("more"), Zstd, 100, opt); err == nil || !strings.Contains(err.Error(), "goes on after the end") {
		t.Errorf("four bytes left = %v, want them refused", err)
	}
}

// TestDecoder_SourceFailureComesFirst pins that a refusal by a decoder whose input broke off is not the input's fault.
func TestDecoder_SourceFailureComesFirst(t *testing.T) {
	t.Parallel()
	opt := sealed(seal.Zstd, func(r io.Reader, _ uint32) (io.ReadCloser, error) {
		_, _ = io.Copy(io.Discard, r)
		return nil, seal.ErrTime
	})
	src := io.MultiReader(strings.NewReader("half"), iotest.ErrReader(errors.New("the network is gone")))
	if _, err := Decompress(t.Context(), src, Zstd, 100, 1<<20, opt); !errors.Is(err, ErrSource) {
		t.Errorf("Decompress = %v, want ErrSource", err)
	}
	if _, err := Decompress(t.Context(), strings.NewReader("whole"), Zstd, 100, 1<<20, opt); err == nil || err.Error() != "unpack: the archive takes too much time" {
		t.Errorf("Decompress of a whole source = %v, want its time named", err)
	}
}

func TestDecoder_GetsTheDictionaryLimit(t *testing.T) {
	t.Parallel()
	var got uint32
	opt := sealed(seal.Zstd, func(r io.Reader, maxDict uint32) (io.ReadCloser, error) {
		got = maxDict
		return io.NopCloser(r), nil
	})
	l := roomy
	l.MaxDict = 12345
	if _, err := extract(t, TarZstd, tarOf(t, reg("a", "x", 0o644)), l, opt); err != nil || got != l.MaxDict {
		t.Errorf("Extract = %v with a limit of %d, want %d", err, got, l.MaxDict)
	}
}
