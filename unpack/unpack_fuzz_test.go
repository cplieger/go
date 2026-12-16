package unpack

import (
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// FuzzFormatOf checks that the answer depends only on the name's tail and not on ASCII case, and that ok is false
// exactly for Raw.
func FuzzFormatOf(f *testing.F) {
	for _, e := range extensions {
		f.Add("dir/", "tool"+e.ext)
	}
	f.Add("", "z\u0130p")
	f.Add("a.tar", ".GZ")
	f.Add("x", "")
	f.Fuzz(func(t *testing.T, prefix, name string) {
		got, ok := FormatOf(name)
		if ok == (got == Raw) || got < Raw || got > Zstd {
			t.Fatalf("FormatOf(%q) = %v, %v", name, got, ok)
		}
		upper := strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' {
				return r - 'a' + 'A'
			}
			return r
		}, name)
		if g, k := FormatOf(upper); g != got || k != ok {
			t.Fatalf("FormatOf(%q) = %v, %v; FormatOf(%q) = %v, %v", name, got, ok, upper, g, k)
		}
		// A prefix that ends with a dot can lengthen the extension (x.tar + .gz), so only a prefix ending in a slash
		// keeps the tail.
		if prefix = strings.TrimRight(prefix, "/") + "/"; ok {
			if g, k := FormatOf(prefix + name); g != got || !k {
				t.Fatalf("FormatOf(%q) = %v, %v; FormatOf(%q) = %v, %v", name, got, ok, prefix+name, g, k)
			}
		}
	})
}

// FuzzDecompressGz holds Decompress to gzipReference over the same bytes: a stream the reference decodes whole within
// maxOut is decoded the same, the MaxBytes refusal comes exactly when the reference decodes past maxOut, a stream the
// reference refuses within maxOut is refused, and what Decompress returns in full is what the reference decodes.
func FuzzDecompressGz(f *testing.F) {
	const maxOut = 4096
	one := gzipOf(f, []byte("hello, world\n"))
	f.Add(one)
	f.Add(append(bytes.Clone(one), one...))
	f.Add(append(bytes.Clone(one), 0, 0, 0, 0))
	f.Add(append(append(bytes.Clone(one), 0, 0), 'x'))
	f.Add(one[:len(one)-3])
	f.Add(gzipOf(f, bytes.Repeat([]byte("z"), maxOut+1)))
	reserved := bytes.Clone(one)
	reserved[3] |= 0x80
	f.Add(append(bytes.Clone(one), reserved...))
	f.Fuzz(func(t *testing.T, data []byte) {
		got, err := decompressFuzzed(t, data, Gz, maxOut)
		assertMaxOut(t, err, maxOut)
		ref, rerr := gzipReference(data, maxOut)
		holdToReference(t, got, err, ref, rerr, maxOut)
	})
}

// gzipReference decodes data as gzip -d does, member by member with compress/gzip, up to maxOut+1 bytes: it ends
// cleanly at the end of the input or at zero bytes running to it, and refuses a member whose FLG byte sets a bit RFC
// 1952 reserves, which compress/gzip ignores. compress/gzip reads a bytes.Reader, an io.ByteReader, with no read-ahead,
// so each member starts where the last one's trailer ended.
func gzipReference(data []byte, maxOut int64) ([]byte, error) {
	br := bytes.NewReader(data)
	var out []byte
	var zr *gzip.Reader
	for {
		rest := data[len(data)-br.Len():]
		if zr != nil && !slices.ContainsFunc(rest, func(b byte) bool { return b != 0 }) {
			return out, nil
		}
		if len(rest) >= 4 && rest[3]&0xE0 != 0 {
			return out, errors.New("reserved flag")
		}
		var err error
		if zr == nil {
			zr, err = gzip.NewReader(br)
		} else {
			err = zr.Reset(br)
		}
		if err != nil {
			return out, err
		}
		zr.Multistream(false)
		b, err := io.ReadAll(io.LimitReader(zr, maxOut+1-int64(len(out))))
		out = append(out, b...)
		if int64(len(out)) > maxOut || err != nil {
			return out, err
		}
	}
}

// FuzzDecompressBz2 holds Decompress to compress/bzip2 over the same bytes, as FuzzDecompressGz does for gzip, and
// checks that a failed stream stays failed: a Read after the error returns it again.
func FuzzDecompressBz2(f *testing.F) {
	const maxOut = 4096
	hello, err := os.ReadFile(filepath.Join("testdata", "hello.bz2"))
	if err != nil {
		f.Fatal(err)
	}
	f.Add(hello)
	f.Add(append(bytes.Clone(hello), hello...))
	f.Add(hello[:len(hello)-3])
	f.Add(append([]byte("junk"), hello...))
	f.Add([]byte("BZh9"))
	f.Fuzz(func(t *testing.T, data []byte) {
		got, err := decompressFuzzed(t, data, Bz2, maxOut)
		assertMaxOut(t, err, maxOut)
		ref, rerr := io.ReadAll(io.LimitReader(bzip2.NewReader(bytes.NewReader(data)), maxOut+1))
		holdToReference(t, got, err, ref, rerr, maxOut)
	})
}

// holdToReference fails unless Decompress's result, got and err, agrees with the reference decoder's first maxOut+1
// bytes, ref, and its error, rerr: past maxOut it is the MaxBytes limit; a reference that ends cleanly within maxOut
// is decoded byte for byte with no error; a reference that fails within maxOut fails as well.
func holdToReference(t *testing.T, got []byte, err error, ref []byte, rerr error, maxOut int64) {
	t.Helper()
	_, limited := errors.AsType[*LimitError](err)
	switch {
	case int64(len(ref)) > maxOut:
		if !limited {
			t.Fatalf("got %d bytes, %v; the reference decodes past maxOut, want the MaxBytes limit", len(got), err)
		}
	case rerr == nil:
		if err != nil || !bytes.Equal(got, ref) {
			t.Fatalf("got %d bytes, %v; the reference decodes %d bytes cleanly", len(got), err, len(ref))
		}
	case err == nil || limited:
		t.Fatalf("got %d bytes, %v; the reference fails with %v after %d bytes", len(got), err, rerr, len(ref))
	}
}

// sameError reports whether a and b are one error value, or two equal *LimitError copies.
func sameError(a, b error) bool {
	la, aok := a.(*LimitError) //nolint:errorlint // the latched value itself, never wrapped
	lb, bok := b.(*LimitError) //nolint:errorlint // the latched value itself, never wrapped
	if aok && bok {
		return *la == *lb
	}
	return a == b //nolint:errorlint // identity of the latched value is the point
}

// assertMaxOut fails unless err is nil, a corrupt stream, or the MaxBytes limit at maxOut.
func assertMaxOut(t *testing.T, err error, maxOut int64) {
	t.Helper()
	if le, ok := errors.AsType[*LimitError](err); ok && (le.Limit != MaxBytes || le.At != maxOut) {
		t.Fatalf("limit %v at %d, want max_bytes at %d", le.Limit, le.At, maxOut)
	}
	if err != nil && !strings.HasPrefix(err.Error(), "unpack: ") {
		t.Fatalf("error %q is not the package's own", err)
	}
}

// decompressFuzzed reads data through Decompress in format f and, once a Read failed, checks that the next Read
// returns the same error: the same value, or for a limit an equal copy.
func decompressFuzzed(t *testing.T, data []byte, f Format, maxOut int64) ([]byte, error) {
	r, err := Decompress(t.Context(), bytes.NewReader(data), f, maxOut)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(r)
	if err != nil {
		if n, again := r.Read(make([]byte, 64)); n != 0 || !sameError(again, err) {
			t.Fatalf("Read after %v = %d, %v; want 0 and the same error", err, n, again)
		}
	}
	if cerr := r.Close(); err == nil {
		err = cerr
	}
	return b, err
}
