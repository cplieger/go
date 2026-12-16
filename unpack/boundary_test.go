package unpack

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func assertNotLimit(t *testing.T, err error) {
	t.Helper()
	if _, ok := errors.AsType[*LimitError](err); ok {
		t.Errorf("err = %v, a *LimitError", err)
	}
}

// closable fails every Read after Close, as a closed decoder may.
type closable struct {
	r      io.Reader
	closed atomic.Bool
}

func (c *closable) Read(p []byte) (int, error) {
	if c.closed.Load() {
		return 0, errors.New("read after close")
	}
	return c.r.Read(p)
}

func (c *closable) Close() error {
	c.closed.Store(true)
	return nil
}

// TestDecoder_EndIsSticky pins that once a Decoder stream has returned io.EOF, and was closed for it, every later
// Read returns io.EOF without touching the closed decoder, and that Close racing the final Read leaves one verdict:
// the whole stream or a closed one.
func TestDecoder_EndIsSticky(t *testing.T) {
	t.Parallel()
	dec := func(_ context.Context, r io.Reader, _ uint32) (io.ReadCloser, error) { return &closable{r: r}, nil }
	rc, err := Decompress(t.Context(), strings.NewReader("content"), Zstd, 100, WithDecoder(Zstd, dec))
	if err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(rc); err != nil || string(b) != "content" {
		t.Fatalf("ReadAll = %q, %v", b, err)
	}
	for range 2 {
		if n, err := rc.Read(make([]byte, 8)); n != 0 || !errors.Is(err, io.EOF) {
			t.Errorf("Read after the end = %d, %v; want 0, io.EOF", n, err)
		}
	}
	if err := rc.Close(); err != nil {
		t.Errorf("Close = %v, want nil", err)
	}
	for _, f := range []Format{Raw, Zstd} {
		for range 50 {
			cl := &closable{r: strings.NewReader("content")}
			rc, err := Decompress(t.Context(), strings.NewReader("content"), f, 100, WithDecoder(Zstd, func(context.Context, io.Reader, uint32) (io.ReadCloser, error) { return cl, nil }))
			if err != nil {
				t.Fatal(err)
			}
			var b []byte
			var rerr, cerr error
			var wg sync.WaitGroup
			wg.Go(func() { b, rerr = io.ReadAll(rc) })
			wg.Go(func() { cerr = rc.Close() })
			wg.Wait()
			// Either the Read claimed the end first and the stream is whole, or Close stopped it first.
			if cerr != nil || (rerr == nil && string(b) != "content") || (rerr != nil && rerr != errClosed) { //nolint:errorlint // the package's own value
				t.Errorf("%s: ReadAll = %q, %v and Close = %v; want the whole content or the closed-stream error, and a nil Close", f.name(), b, rerr, cerr)
			}
		}
	}
}

// errSource returns err from every read.
type errSource struct{ err error }

func (s errSource) Read([]byte) (int, error) { return 0, s.err }

// TestDecompress_SourceErrorsAreClassified pins the source boundary: an error that wraps io.EOF is no end and keeps
// its text out, and a *LimitError from the source is not one the call returns.
func TestDecompress_SourceErrorsAreClassified(t *testing.T) {
	t.Parallel()
	for name, serr := range map[string]error{
		"wrapped EOF": fmt.Errorf("SECRET path: %w", io.EOF),
		"a limit":     &LimitError{Limit: MaxBytes, At: 7},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rc, err := Decompress(t.Context(), errSource{serr}, Raw, 100)
			if err != nil {
				t.Fatal(err)
			}
			_, err = io.ReadAll(rc)
			if err == nil || strings.Contains(err.Error(), "SECRET") {
				t.Errorf("ReadAll = %v, want a classified failure", err)
			}
			assertNotLimit(t, err)
		})
	}
}

// TestDecoder_LimitIsRebuilt pins the decoder boundary: a dictionary refusal carries the maxDict the decoder was
// given, whatever At it chose, and any other limit from a decoder is a corrupt stream.
func TestDecoder_LimitIsRebuilt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		derr  error
		limit bool
	}{
		"its own At":    {&LimitError{Limit: MaxDict, At: 123456}, true},
		"another limit": {&LimitError{Limit: MaxBytes, At: 5}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dec := func(context.Context, io.Reader, uint32) (io.ReadCloser, error) {
				return io.NopCloser(errSource{tc.derr}), nil
			}
			rc, err := Decompress(t.Context(), strings.NewReader("x"), Zstd, 5000, WithDecoder(Zstd, dec))
			if err != nil {
				t.Fatal(err)
			}
			_, err = io.ReadAll(rc)
			if tc.limit && !isLimit(err, MaxDict, 5000) {
				t.Errorf("ReadAll = %#v, want *LimitError{MaxDict, 5000}", err)
			}
			if !tc.limit {
				assertNotLimit(t, err)
			}
			dec = func(context.Context, io.Reader, uint32) (io.ReadCloser, error) { return nil, tc.derr }
			_, err = Decompress(t.Context(), strings.NewReader("x"), Zstd, 5000, WithDecoder(Zstd, dec))
			if tc.limit != isLimit(err, MaxDict, 5000) {
				t.Errorf("Decompress = %#v, want a limit: %t", err, tc.limit)
			}
		})
	}
}
