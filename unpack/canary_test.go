package unpack_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/go/unpack"
	"github.com/cplieger/go/unpack/xz"
	ulxz "github.com/ulikunitz/xz"
)

// canary is a secret-shaped marker. The canary tests put it in every place an input or a callback can carry text
// into the module and require that it reaches no error.
const canary = "CANARY-7f1e-s3cr3t-token"

var canaryLimits = unpack.Limits{MaxBytes: 1 << 20, MaxEntries: 100, MaxEntryBytes: 1 << 20, MaxDict: 1 << 20}

// clean fails unless err is an error and every node of its chain, through both unwrap forms, is one the module owns
// and carries no canary: so no foreign error, and no type a caller could reach with errors.As, is in the chain.
func clean(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: nil, want an error", what)
		return
	}
	walk(err, func(e error) {
		if strings.Contains(e.Error(), canary) {
			t.Errorf("%s: %T %q carries the canary", what, e, e)
		}
		if !owned(e) {
			t.Errorf("%s: %T %q in the chain is not the module's own", what, e, e)
		}
	})
}

func walk(err error, visit func(error)) {
	visit(err)
	switch u := err.(type) { //nolint:errorlint // walking the chain node by node is the point
	case interface{ Unwrap() error }:
		if next := u.Unwrap(); next != nil {
			walk(next, visit)
		}
	case interface{ Unwrap() []error }:
		for _, next := range u.Unwrap() {
			walk(next, visit)
		}
	}
}

// owned reports whether e is a value the module builds or forwards by design.
func owned(e error) bool {
	switch e { //nolint:errorlint // identity of the allowed sentinels is the point
	case unpack.ErrNotArchive, unpack.ErrSource, zip.ErrAlgorithm, context.Canceled, context.DeadlineExceeded:
		return true
	}
	if _, ok := e.(syscall.Errno); ok { //nolint:errorlint // the node itself, not its chain
		return true
	}
	switch fmt.Sprintf("%T", e) {
	case "*unpack.LimitError", "*unpack.failure", "*xz.corrupt":
		return true
	}
	return false
}

// noPanic runs f and fails the test on a panic, whose value could carry the canary.
func noPanic(t *testing.T, what string, f func() error) (err error) {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("%s: panic %v", what, p)
			err = errors.New("panicked")
		}
	}()
	return f()
}

// failing delivers data, then fails every read with err.
type failing struct {
	err  error
	data []byte
}

func (f *failing) Read(p []byte) (int, error) {
	if len(f.data) == 0 {
		return 0, f.err
	}
	n := copy(p, f.data)
	f.data = f.data[n:]
	return n, nil
}

// failingAt serves data but fails, with err, every read that touches the bytes from lo to hi, so a zip's
// directory can be read while one member's content fails.
type failingAt struct {
	err    error
	data   []byte
	lo, hi int64
}

func (f *failingAt) ReadAt(p []byte, off int64) (int, error) {
	if off < f.hi && off+int64(len(p)) > f.lo {
		return 0, f.err
	}
	if off >= int64(len(f.data)) {
		return 0, io.EOF
	}
	n := copy(p, f.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (f *failingAt) Size() int64 { return int64(len(f.data)) }

// Read makes failingAt an Extract source; Extract reads a zip through ReadAt only.
func (f *failingAt) Read([]byte) (int, error) { return 0, f.err }

// sourceErrors are the source failures the canary tests feed: one wrapping io.EOF, which must not read as an end,
// one of the caller's own, and one wrapping the caller's cancellation, which is not the call's.
func sourceErrors() map[string]error {
	return map[string]error{
		"wrapped EOF":          fmt.Errorf("read /srv/%s: %w", canary, io.EOF),
		"plain":                errors.New("read /srv/" + canary),
		"wrapped cancellation": fmt.Errorf("%s: %w", canary, context.Canceled),
	}
}

func tarBytes(t *testing.T, hdrs ...*tar.Header) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, h := range hdrs {
		h.Format = tar.FormatPAX
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(bytes.Repeat([]byte("x"), int(h.Size))); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func gzipBytes(t *testing.T, b []byte, name string) []byte {
	t.Helper()
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	w.Name, w.Comment = name, name
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func xzBytes(t *testing.T, b []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w, err := ulxz.WriterConfig{DictCap: 1 << 16}.NewWriter(&out)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func bz2Bytes(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// zipBytes writes a zip of the name and body pairs, in order, each commented with the canary.
func zipBytes(t *testing.T, method uint16, pairs ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for i := 0; i+1 < len(pairs); i += 2 {
		f, err := w.CreateHeader(&zip.FileHeader{Name: pairs[i], Method: method, Comment: canary})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(f, pairs[i+1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

var decoders = []unpack.Option{xz.Decoder()}

func decompressAll(ctx context.Context, src io.Reader, f unpack.Format, opts ...unpack.Option) error {
	rc, err := unpack.Decompress(ctx, src, f, 1<<20, 1<<26, opts...)
	if err != nil {
		return err
	}
	_, err = io.ReadAll(rc)
	if cerr := rc.Close(); err == nil {
		err = cerr
	}
	return err
}

func pickFirst(t *testing.T, src io.ReaderAt, size int64) error {
	t.Helper()
	_, err := unpack.Pick(t.Context(), src, size, canaryLimits, func([]unpack.Entry) ([]int, error) { return []int{0}, nil })
	return err
}

func extractInto(t *testing.T, src io.Reader, f unpack.Format, opts ...unpack.Option) error {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	_, err = unpack.Extract(t.Context(), root, src, f, canaryLimits, opts...)
	return err
}

// TestCanary_SourceFailures feeds a failing source, after a complete valid stream, to every entry point: each call
// fails, with no canary and no foreign error in its chain, the wrapped io.EOF included.
func TestCanary_SourceFailures(t *testing.T) {
	t.Parallel()
	content := []byte("content of the canary stream\n")
	tarred := tarBytes(t, &tar.Header{Name: "f", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg})
	streams := map[unpack.Format][]byte{
		unpack.Raw: content, unpack.Gz: gzipBytes(t, content, ""), unpack.Bz2: bz2Bytes(t, "hello.bz2"),
		unpack.Xz: xzBytes(t, content),
	}
	archives := map[unpack.Format][]byte{
		unpack.Tar: tarred, unpack.TarGz: gzipBytes(t, tarred, ""), unpack.TarBz2: bz2Bytes(t, "hello.tar.bz2"),
		unpack.TarXz: xzBytes(t, tarred),
	}
	for name, serr := range sourceErrors() {
		for f, data := range streams {
			what := fmt.Sprintf("Decompress %v, %s", f, name)
			clean(t, what, noPanic(t, what, func() error {
				return decompressAll(t.Context(), &failing{data: data, err: serr}, f, decoders...)
			}))
		}
		for f, data := range archives {
			what := fmt.Sprintf("Extract %v, %s", f, name)
			clean(t, what, noPanic(t, what, func() error { return extractInto(t, &failing{data: data, err: serr}, f, decoders...) }))
		}
		// The first member is stored, and a second one longer than the 65 KiB end-record search lies after it, so
		// the first member's content lies apart from every directory read.
		body := strings.Repeat("stored member content\n", 100)
		zipped := zipBytes(t, zip.Store, "f", body, "pad", strings.Repeat("p", 70<<10))
		lo := int64(bytes.Index(zipped, []byte(body)))
		all := func() *failingAt { return &failingAt{data: zipped, err: serr, lo: 0, hi: int64(len(zipped))} }
		content := func() *failingAt { return &failingAt{data: zipped, err: serr, lo: lo, hi: lo + int64(len(body))} }
		what := "zip, " + name
		clean(t, "Extract "+what, noPanic(t, what, func() error { return extractInto(t, all(), unpack.Zip) }))
		clean(t, "Pick "+what, noPanic(t, what, func() error { return pickFirst(t, all(), int64(len(zipped))) }))
		clean(t, "Extract member "+what, noPanic(t, what, func() error { return extractInto(t, content(), unpack.Zip) }))
		clean(t, "Pick member "+what, noPanic(t, what, func() error { return pickFirst(t, content(), int64(len(zipped))) }))
	}
}

// TestCanary_InputText puts the canary in entry names, link targets, PAX records, gzip names and comments and zip
// comments of refused or corrupt input: no error carries it.
func TestCanary_InputText(t *testing.T) {
	t.Parallel()
	refused := map[string]*tar.Header{
		"climbing name":   {Name: "../" + canary, Mode: 0o644, Typeflag: tar.TypeReg},
		"device name":     {Name: canary, Mode: 0o644, Typeflag: tar.TypeChar},
		"link target":     {Name: "l", Linkname: "../../" + canary, Mode: 0o777, Typeflag: tar.TypeSymlink},
		"hard link":       {Name: "h", Linkname: canary, Typeflag: tar.TypeLink},
		"long name":       {Name: strings.Repeat(canary+"/", 200) + "f", Mode: 0o644, Typeflag: tar.TypeReg},
		"pax record":      {Name: "../x", Mode: 0o644, Typeflag: tar.TypeReg, PAXRecords: map[string]string{"comment": canary}},
		"declared size":   {Name: canary, Mode: 0o644, Size: 2 << 20, Typeflag: tar.TypeReg},
		"unsupported typ": {Name: canary, Mode: 0o644, Typeflag: 'Z'},
	}
	for name, h := range refused {
		data := tarBytes(t, h)
		clean(t, "Extract tar "+name, noPanic(t, name, func() error { return extractInto(t, bytes.NewReader(data), unpack.Tar) }))
		gz := gzipBytes(t, data, canary)
		clean(t, "Extract tar.gz "+name, noPanic(t, name, func() error { return extractInto(t, bytes.NewReader(gz), unpack.TarGz) }))
	}
	// A malformed PAX record: its length digits broken, so archive/tar refuses the header holding the canary.
	pax := tarBytes(t, &tar.Header{Name: "f", Mode: 0o644, Typeflag: tar.TypeReg, PAXRecords: map[string]string{"comment": canary}})
	i := bytes.Index(pax, []byte(" comment="+canary))
	if i < 2 {
		t.Fatal("INVALID: the PAX record is not in the archive")
	}
	pax[i-2] = 'x'
	clean(t, "Extract malformed PAX", extractInto(t, bytes.NewReader(pax), unpack.Tar))
	// A gzip stream named and commented with the canary, its CRC broken.
	gz := gzipBytes(t, []byte("content"), canary)
	gz[len(gz)-8] ^= 0xff
	clean(t, "Decompress gz", decompressAll(t.Context(), bytes.NewReader(gz), unpack.Gz))
	// Zip entries named and commented with the canary: one refused, one corrupt.
	for name, data := range map[string][]byte{
		"climbing name": zipBytes(t, zip.Deflate, "../"+canary, "x"),
		"bad crc":       zipBytes(t, zip.Store, canary, "stored content"),
	} {
		if name == "bad crc" {
			j := bytes.Index(data, []byte("stored content"))
			data[j] ^= 0xff
		}
		clean(t, "Extract zip "+name, extractInto(t, bytes.NewReader(data), unpack.Zip))
		if name == "bad crc" {
			clean(t, "Pick zip "+name, noPanic(t, name, func() error { return pickFirst(t, bytes.NewReader(data), int64(len(data))) }))
		}
	}
}
