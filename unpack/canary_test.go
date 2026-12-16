package unpack_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/unpack"
	"github.com/cplieger/go/unpack/xz"
	"github.com/cplieger/go/unpack/zstd"
	kzstd "github.com/klauspost/compress/zstd"
	ulxz "github.com/ulikunitz/xz"
)

// canary is a secret-shaped marker. The canary tests put it in every place an input or a callback can carry text
// into the module and require that it reaches no error.
const canary = "CANARY-7f1e-s3cr3t-token"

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

// owned reports whether e is a value the module builds or forwards by design: the context's error, a limit, or one
// of the three corrupt-stream types.
func owned(e error) bool {
	switch e { //nolint:errorlint // identity of the allowed sentinels is the point
	case context.Canceled, context.DeadlineExceeded:
		return true
	}
	switch fmt.Sprintf("%T", e) {
	case "*unpack.LimitError", "unpack.corrupt", "*xz.corrupt", "*zstd.corrupt":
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

// sourceErrors are the source failures the canary tests feed: one wrapping io.EOF, which must not read as an end,
// one of the caller's own, and one wrapping the caller's cancellation, which is not the call's.
func sourceErrors() map[string]error {
	return map[string]error{
		"wrapped EOF":          fmt.Errorf("read /srv/%s: %w", canary, io.EOF),
		"plain":                errors.New("read /srv/" + canary),
		"wrapped cancellation": fmt.Errorf("%s: %w", canary, context.Canceled),
	}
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

func zstdBytes(t *testing.T, b []byte) []byte {
	t.Helper()
	w, err := kzstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	return w.EncodeAll(b, nil)
}

func bz2Bytes(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var decoders = []unpack.Option{unpack.WithDecoder(unpack.Xz, xz.Decode), unpack.WithDecoder(unpack.Zstd, zstd.Decode)}

func decompressAll(ctx context.Context, src io.Reader, f unpack.Format, opts ...unpack.Option) error {
	rc, err := unpack.Decompress(ctx, src, f, 1<<20, opts...)
	if err != nil {
		return err
	}
	_, err = io.ReadAll(rc)
	if cerr := rc.Close(); err == nil {
		err = cerr
	}
	return err
}

// TestCanary_SourceFailures feeds a failing source, after a complete valid stream, to every entry point: each call
// fails, with no canary and no foreign error in its chain, the wrapped io.EOF included.
func TestCanary_SourceFailures(t *testing.T) {
	t.Parallel()
	content := []byte("content of the canary stream\n")
	streams := map[unpack.Format][]byte{
		unpack.Raw: content, unpack.Gz: gzipBytes(t, content, ""), unpack.Bz2: bz2Bytes(t, "hello.bz2"),
		unpack.Xz: xzBytes(t, content), unpack.Zstd: zstdBytes(t, content),
	}
	for name, serr := range sourceErrors() {
		for f, data := range streams {
			what := fmt.Sprintf("Decompress %v, %s", f, name)
			clean(t, what, noPanic(t, what, func() error {
				return decompressAll(t.Context(), &failing{data: data, err: serr}, f, decoders...)
			}))
		}
		for dname, d := range map[string]unpack.Decoder{"xz": xz.Decode, "zstd": zstd.Decode} {
			data := streams[unpack.Xz]
			if dname == "zstd" {
				data = streams[unpack.Zstd]
			}
			what := fmt.Sprintf("%s.Decode, %s", dname, name)
			clean(t, what, noPanic(t, what, func() error {
				r, err := d(t.Context(), &failing{data: data, err: serr}, 1<<20)
				if err != nil {
					return err
				}
				_, err = io.ReadAll(r)
				return err
			}))
		}
	}
}

// TestCanary_InputText puts the canary in a gzip stream's name and comment, its CRC broken: the error does not carry
// it.
func TestCanary_InputText(t *testing.T) {
	t.Parallel()
	gz := gzipBytes(t, []byte("content"), canary)
	gz[len(gz)-8] ^= 0xff
	clean(t, "Decompress gz", decompressAll(t.Context(), bytes.NewReader(gz), unpack.Gz))
}

// canaryDecoder is a Decoder whose every failure carries the canary: construction, a read, or a close after the end.
type canaryDecoder struct{ at string }

type canaryStream struct {
	at   string
	data []byte
}

func (s *canaryStream) Read(p []byte) (int, error) {
	if s.at == "read" {
		return 0, fmt.Errorf("decoder %s: %w", canary, io.ErrUnexpectedEOF)
	}
	if s.at == "wrapped EOF" && len(s.data) == 0 {
		return 0, fmt.Errorf("decoder %s: %w", canary, io.EOF)
	}
	if len(s.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, s.data)
	s.data = s.data[n:]
	return n, nil
}

func (s *canaryStream) Close() error {
	if s.at == "close" {
		return errors.New("child exited: " + canary)
	}
	return nil
}

func (d canaryDecoder) decode(context.Context, io.Reader, uint32) (io.ReadCloser, error) {
	switch d.at {
	case "construction":
		return nil, errors.New("decoder could not start: " + canary)
	case "typed nil limit":
		var le *unpack.LimitError
		return nil, le
	case "foreign limit":
		return nil, fmt.Errorf("%s: %w", canary, &unpack.LimitError{Limit: unpack.MaxDict, At: 7})
	}
	return &canaryStream{at: d.at, data: []byte("decoded")}, nil
}

// TestCanary_DecoderDiagnostics feeds a Decoder's failures, each carrying the canary, through Decompress: no error
// carries it, a typed nil limit does not panic, and a limit the decoder wrapped is no limit.
func TestCanary_DecoderDiagnostics(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"construction", "typed nil limit", "foreign limit", "read", "wrapped EOF", "close"} {
		opt := unpack.WithDecoder(unpack.Xz, canaryDecoder{at: at}.decode)
		err := noPanic(t, at, func() error { return decompressAll(t.Context(), strings.NewReader("x"), unpack.Xz, opt) })
		clean(t, "Decompress decoder "+at, err)
		if le, ok := errors.AsType[*unpack.LimitError](err); ok {
			t.Errorf("Decompress decoder %s = %v, a limit the decoder did not return as is", at, le)
		}
	}
}
