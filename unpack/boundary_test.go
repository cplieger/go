package unpack

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/unpack/internal/seal"
)

// TestZip_LyingMemberIsALimit pins that a zip member declaring a size within MaxEntryBytes but holding more is a
// *LimitError through the public API, from the meter beneath archive/zip's own size check.
func TestZip_LyingMemberIsALimit(t *testing.T) {
	t.Parallel()
	data := zipDeclaring(t, "lies", 50, strings.Repeat("x", 100))
	l := generous
	l.MaxEntryBytes = 50
	if _, err := pick(t.Context(), data, l, 0); !isLimit(err, MaxEntryBytes, 50) {
		t.Errorf("Pick = %v, want *LimitError{MaxEntryBytes, 50}", err)
	}
	dst, err := extract(t, Zip, data, l)
	if !isLimit(err, MaxEntryBytes, 50) {
		t.Errorf("Extract = %v, want *LimitError{MaxEntryBytes, 50}", err)
	}
	if fi, serr := os.Stat(filepath.Join(dst, "lies")); serr == nil && fi.Size() > 50 {
		t.Errorf("lies holds %d bytes, want at most 50", fi.Size())
	}
}

// TestZip_ConflictingTypeBitsAreRefused pins that a directory name holding symlink or FIFO bits is refused, not
// made a directory.
func TestZip_ConflictingTypeBitsAreRefused(t *testing.T) {
	t.Parallel()
	for name, e := range map[string]ent{
		"symlink": {typ: tar.TypeSymlink, name: "d/", mode: 0o777}, // a directory name takes no content
		"fifo":    {typ: tar.TypeFifo, name: "p/", mode: 0o644},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dst, err := extract(t, Zip, zipOf(t, e), roomy)
			if err == nil || !strings.Contains(err.Error(), "unsupported or conflicting type") {
				t.Errorf("Extract = %v, want the entry refused", err)
			}
			assertNotLimit(t, err)
			assertEmpty(t, dst)
		})
	}
}

// TestExtract_HardLinkOnlyToThisCallsFiles pins that a hard link to a regular file already in the destination is
// refused: only a file the same call extracted can be a link's target.
func TestExtract_HardLinkOnlyToThisCallsFiles(t *testing.T) {
	t.Parallel()
	dst := t.TempDir()
	if err := os.WriteFile(filepath.Join(dst, "pre"), []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Extract(t.Context(), openRoot(t, dst), bytes.NewReader(tarOf(t, hard("l", "pre"))), Tar, roomy)
	if err == nil || !strings.Contains(err.Error(), "not a regular file this call extracted") {
		t.Errorf("Extract = %v, want the link refused", err)
	}
	assertAbsent(t, filepath.Join(dst, "l"))
	if _, err := extract(t, Tar, tarOf(t, reg("f", "x", 0o644), hard("l", "f"), hard("m", "l")), roomy); err != nil {
		t.Errorf("Extract(links to an extracted file and to its link) = %v, want nil", err)
	}
	if _, err := extract(t, Tar, tarOf(t, reg("f", "x", 0o644), sym("s", "f"), hard("l", "s")), roomy); err == nil || !strings.Contains(err.Error(), "not a regular file this call extracted") {
		t.Errorf("Extract(link to a symlink) = %v, want it refused", err)
	}
}

// TestDecompress_EndIsSticky pins that once a stream has returned io.EOF, or failed, every later Read says the same.
func TestDecompress_EndIsSticky(t *testing.T) {
	t.Parallel()
	for name, src := range map[string][]byte{"whole": gzipOf(t, []byte("content")), "cut": gzipOf(t, []byte("content"))[:22]} {
		rc, err := Decompress(t.Context(), bytes.NewReader(src), Gz, 100, 1)
		if err != nil {
			t.Fatal(err)
		}
		_, first := io.ReadAll(rc)
		if first == nil {
			first = io.EOF
		}
		for range 2 {
			if n, err := rc.Read(make([]byte, 8)); n != 0 || err != first { //nolint:errorlint // the same result is the contract
				t.Errorf("%s: Read after the end = %d, %v; want 0, %v", name, n, err, first)
			}
		}
		if err := rc.Close(); err != nil {
			t.Errorf("%s: Close = %v, want nil", name, err)
		}
	}
}

// TestZip_RecordOverTheCapIsRefused pins the per-record cap that bounds the central directory archive/zip holds: a
// record of 46 fixed bytes, a 1-byte name and a 4097-byte comment is refused before archive/zip reads it.
func TestZip_RecordOverTheCapIsRefused(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if _, err := zw.CreateHeader(&zip.FileHeader{Name: "a", Comment: strings.Repeat("c", maxName+1)}); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	const want = "a zip central directory record is over 4142 bytes"
	if _, err := entries(t, buf.Bytes(), generous); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Pick = %v, want %q", err, want)
	}
	if _, err := extract(t, Zip, buf.Bytes(), roomy); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Extract = %v, want %q", err, want)
	}
}

// TestPinned_KeepsNothingOnceFrozen pins the pinned view: bytes the walk read are served from memory however the
// source changes, and bytes read after it are read through and not kept.
func TestPinned_KeepsNothingOnceFrozen(t *testing.T) {
	t.Parallel()
	src := []byte("0123456789abcdef")
	p := &pinned{r: bytes.NewReader(src), ctxErr: noContext, keep: true, limit: math.MaxInt64}
	head := make([]byte, 8)
	if _, err := p.ReadAt(head, 0); err != nil {
		t.Fatal(err)
	}
	copy(src, "XXXXXXXXXXXXXXXX")
	p.keep = false
	got := make([]byte, 16)
	if _, err := p.ReadAt(got, 0); err != nil {
		t.Fatal(err)
	}
	if string(got) != "01234567XXXXXXXX" {
		t.Errorf("ReadAt = %q, want the pinned head and the live tail", got)
	}
	if len(p.spans) != 1 || len(p.spans[0].b) != 8 {
		t.Errorf("spans = %d, want the 8 pinned bytes alone", len(p.spans))
	}
}

// TestCheckTree_StopsWhenCancelled pins that the final symlink walk checks the call's context.
func TestCheckTree_StopsWhenCancelled(t *testing.T) {
	t.Parallel()
	root := openRoot(t, t.TempDir())
	if err := root.Mkdir("d", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkTree(cancelledContext(t), root); !errors.Is(err, context.Canceled) {
		t.Errorf("checkTree = %v, want context.Canceled", err)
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
			rc, err := Decompress(t.Context(), errSource{serr}, Raw, 100, 1)
			if err != nil {
				t.Fatal(err)
			}
			_, err = io.ReadAll(rc)
			if !errors.Is(err, ErrSource) || strings.Contains(err.Error(), "SECRET") {
				t.Errorf("ReadAll = %v, want ErrSource without the source's text", err)
			}
			assertNotLimit(t, err)
		})
	}
}

// TestDecoder_DictionaryLimit pins the one error a decoder has for the limit: it carries the limit the call was given,
// from the opening and from a Read, and any other error is a corrupt stream.
func TestDecoder_DictionaryLimit(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		derr  error
		limit bool
	}{
		"the limit": {seal.ErrDict, true}, "wrapped": {fmt.Errorf("SECRET: %w", seal.ErrDict), false}, "another": {errors.New("SECRET"), false},
	} {
		for when, open := range map[string]func(io.Reader, uint32) (io.ReadCloser, error){
			"reading": func(io.Reader, uint32) (io.ReadCloser, error) { return io.NopCloser(errSource{tc.derr}), nil },
			"opening": func(io.Reader, uint32) (io.ReadCloser, error) { return nil, tc.derr },
		} {
			_, err := decompress(t, []byte("x"), Zstd, 5000, sealed(seal.Zstd, open))
			if err == nil || tc.limit != isLimit(err, MaxDict, testDict) || strings.Contains(err.Error(), "SECRET") {
				t.Errorf("%s, %s: Decompress = %v, want a limit: %t", name, when, err, tc.limit)
			}
		}
	}
}

// sparseAt reads zeros at any offset below size.
type sparseAt struct{ size int64 }

func (s sparseAt) ReadAt(b []byte, off int64) (int, error) {
	if off >= s.size {
		return 0, io.EOF
	}
	n := int(min(int64(len(b)), s.size-off))
	clear(b[:n])
	return n, nil
}

// TestPinned_RefusesUnreadMetadata pins the view archive/zip parses: below limit it reads through, from limit on it
// serves only bytes the walk read. A span far away, its gap past any int32, is handled in int64.
func TestPinned_RefusesUnreadMetadata(t *testing.T) {
	t.Parallel()
	p := &pinned{r: sparseAt{size: 1 << 34}, ctxErr: noContext, limit: 1 << 33}
	p.spans = []span{{off: 1 << 33, b: []byte("dir!")}}
	buf := make([]byte, 16)
	if _, err := p.ReadAt(buf, 0); err != nil {
		t.Errorf("ReadAt(member data) = %v, want nil", err)
	}
	if _, err := p.ReadAt(buf[:4], 1<<33); err != nil || string(buf[:4]) != "dir!" {
		t.Errorf("ReadAt(pinned) = %q, %v", buf[:4], err)
	}
	if _, err := p.ReadAt(buf, 1<<33); !errors.Is(err, errUnread) {
		t.Errorf("ReadAt(unread metadata) = %v, want errUnread", err)
	}
}
