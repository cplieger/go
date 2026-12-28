package unpack

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

const zipCorrupt = "unpack: corrupt zip stream"

// zipWithDescriptor returns a one-member zip whose member, stored, is followed by a signed data descriptor, as
// zip.Writer writes it, and the descriptor's offset.
func zipWithDescriptor(t *testing.T, content string) ([]byte, int) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "m", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, content); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	at := bytes.Index(data, []byte(content)) + len(content)
	if binary.LittleEndian.Uint32(data[at:]) != zipDescriptorSig {
		t.Fatal("INVALID: zip.Writer wrote no signed data descriptor after the content")
	}
	return data, at
}

// unsign drops the signature of the descriptor at at from a one-member, comment-free zip, moving the central
// directory's offset with it.
func unsign(data []byte, at int) []byte {
	out := append(bytes.Clone(data[:at]), data[at+4:]...)
	end := out[len(out)-zipEndLen:]
	binary.LittleEndian.PutUint32(end[16:], binary.LittleEndian.Uint32(end[16:])-4)
	return out
}

// readMember reads member 0 through Pick and Extract, and returns both errors.
func readMember(t *testing.T, data []byte) (picked, extracted error) {
	t.Helper()
	_, picked = pick(t.Context(), data, generous, 0)
	_, extracted = extract(t, Zip, data, roomy)
	return picked, extracted
}

// TestZip_DataDescriptor pins the data descriptor check, as archive/zip makes it: a descriptor with or without its
// signature whose CRC-32 matches reads, and one whose CRC-32 differs from the central directory's is corrupt.
func TestZip_DataDescriptor(t *testing.T) {
	t.Parallel()
	const content = "content behind a data descriptor"
	signed, at := zipWithDescriptor(t, content)
	unsigned := unsign(signed, at)
	badSigned := bytes.Clone(signed)
	badSigned[at+4] ^= 0xff
	badUnsigned := bytes.Clone(unsigned)
	badUnsigned[at] ^= 0xff
	for name, tc := range map[string]struct {
		data []byte
		ok   bool
	}{
		"signed": {signed, true}, "unsigned": {unsigned, true},
		"signed, other CRC": {badSigned, false}, "unsigned, other CRC": {badUnsigned, false},
	} {
		read, extracted := readMember(t, tc.data)
		for api, err := range map[string]error{"Pick": read, "Extract": extracted} {
			switch {
			case tc.ok && err != nil:
				t.Errorf("%s %s = %v, want nil", name, api, err)
			case !tc.ok && (err == nil || err.Error() != zipCorrupt):
				t.Errorf("%s %s = %v, want %q", name, api, err, zipCorrupt)
			}
		}
	}
}

// TestZip_DescriptorReads pins descriptor itself: both forms read, a cut one fails, and a CRC-32 other than the
// central directory's is corrupt.
func TestZip_DescriptorReads(t *testing.T) {
	t.Parallel()
	le := binary.LittleEndian
	body := le.AppendUint32(nil, 0xdeadbeef)
	body = le.AppendUint32(body, 5)
	body = le.AppendUint32(body, 5)
	sig := le.AppendUint32(nil, zipDescriptorSig)
	for name, tc := range map[string]struct {
		in     []byte
		ok     bool
		cutErr bool
	}{
		"signed":          {append(bytes.Clone(sig), body...), true, false},
		"unsigned":        {body, true, false},
		"signed, cut":     {append(bytes.Clone(sig), body[:6]...), false, true},
		"unsigned, cut":   {body[:7], false, true},
		"signature only":  {sig, false, true},
		"empty":           {nil, false, true},
		"other CRC":       {append(bytes.Clone(sig), append([]byte{0, 0, 0, 0}, body[4:]...)...), false, false},
		"other CRC, bare": {append([]byte{1, 2, 3, 4}, body[4:]...), false, false},
	} {
		err := descriptor(bytes.NewReader(tc.in), 0xdeadbeef)
		switch {
		case tc.ok && err != nil:
			t.Errorf("%s: descriptor = %v, want nil", name, err)
		case tc.cutErr && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF):
			t.Errorf("%s: descriptor = %v, want the cut reported", name, err)
		case !tc.ok && !tc.cutErr && (err == nil || err.Error() != zipCorrupt):
			t.Errorf("%s: descriptor = %v, want %q", name, err, zipCorrupt)
		}
	}
}

// TestZip_DescriptorCutIsCorrupt pins a member whose data descriptor the input cuts short: corrupt, not an end.
func TestZip_DescriptorCutIsCorrupt(t *testing.T) {
	t.Parallel()
	const content = "short descriptor"
	b := &budget{ctxErr: noContext, lim: generous, f: Zip}
	sum := crc32.ChecksumIEEE([]byte(content))
	c := &checked{
		r: strings.NewReader(content), desc: bytes.NewReader(binary.LittleEndian.AppendUint32(nil, zipDescriptorSig)),
		b: b, h: crc32.NewIEEE(), size: uint64(len(content)), crc: sum, sum: true,
	}
	if _, err := io.ReadAll(c); err == nil || err.Error() != zipCorrupt {
		t.Errorf("ReadAll = %v, want %q", err, zipCorrupt)
	}
}

// zipMethodDeclaring is zipDeclaring for either method, its CRC-32 that of content, xored with flip.
func zipMethodDeclaring(t *testing.T, method uint16, unpacked uint64, content string, flip uint32) []byte {
	t.Helper()
	raw := []byte(content)
	if method == zip.Deflate {
		var b bytes.Buffer
		fw, err := flate.NewWriter(&b, flate.BestCompression)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(raw); err != nil {
			t.Fatal(err)
		}
		if err := fw.Close(); err != nil {
			t.Fatal(err)
		}
		raw = b.Bytes()
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateRaw(&zip.FileHeader{
		Name: "m", Method: method, CompressedSize64: uint64(len(raw)), UncompressedSize64: unpacked,
		CRC32: crc32.ChecksumIEEE([]byte(content)) ^ flip,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestZip_SizeAndSumPerMethod pins checked for both methods: a member over its declared size is the MaxEntryBytes
// limit, its CRC-32 right or wrong, since the content meter sees the overrun first; one under its size, or of its
// size with another CRC-32, is corrupt.
func TestZip_SizeAndSumPerMethod(t *testing.T) {
	t.Parallel()
	content := strings.Repeat("member content ", 10) // 150 bytes
	for _, method := range []uint16{zip.Store, zip.Deflate} {
		for name, tc := range map[string]struct {
			unpacked uint64
			flip     uint32
			limit    bool
		}{
			"overrun":               {50, 0, true},
			"overrun, other CRC":    {50, 1, true},
			"short":                 {151, 0, false},
			"short, other CRC":      {151, 1, false},
			"exact size, other CRC": {150, 1, false},
		} {
			data := zipMethodDeclaring(t, method, tc.unpacked, content, tc.flip)
			l, lr := generous, roomy
			l.MaxEntryBytes, lr.MaxEntryBytes = 50, 50
			if !tc.limit {
				l, lr = generous, roomy
			}
			_, read := pick(t.Context(), data, l, 0)
			_, extracted := extract(t, Zip, data, lr)
			for api, err := range map[string]error{"Pick": read, "Extract": extracted} {
				if tc.limit && !isLimit(err, MaxEntryBytes, 50) {
					t.Errorf("method %d, %s: %s = %v, want *LimitError{MaxEntryBytes, 50}", method, name, api, err)
				}
				if !tc.limit && (err == nil || err.Error() != zipCorrupt) {
					t.Errorf("method %d, %s: %s = %v, want %q", method, name, api, err, zipCorrupt)
				}
			}
		}
	}
}

// TestZip_DirectoryCap pins the 64 MiB central-directory cap, summed over every walked start: records that cross it
// are refused, without a 64 MiB input.
func TestZip_DirectoryCap(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, n := range []string{"a", "b"} {
		if _, err := zw.Create(n); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	offset, size := zipDirectory(data)
	b := &budget{ctxErr: noContext, lim: generous, f: Zip}
	for name, tc := range map[string]struct {
		before int64
		ok     bool
	}{
		"room for both":  {maxZipDirectory - int64(size), true},
		"room for one":   {maxZipDirectory - int64(size) + 1, false},
		"already at cap": {maxZipDirectory, false},
	} {
		used := tc.before
		n, err := countZipRecords(b, bytes.NewReader(data), int64(len(data)), int64(offset), &used)
		const want = "the zip central directory is over 64 MiB"
		switch {
		case tc.ok && (err != nil || n != 2):
			t.Errorf("%s: countZipRecords = %d, %v, want 2, nil", name, n, err)
		case !tc.ok && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: countZipRecords = %v, want %q", name, err, want)
		}
	}
}

// TestZip_WalkStopsWhenCancelled pins that the directory walk checks the call's context on each read: cancelled
// after its first read, openZip returns the context's error, not a corrupt zip.
func TestZip_WalkStopsWhenCancelled(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := range 50 {
		if _, err := zw.Create(strings.Repeat("n", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	for after := 1; after <= 3; after++ {
		calls := 0
		check := func() error {
			if calls++; calls > after {
				return context.Canceled
			}
			return nil
		}
		b := &budget{ctxErr: check, lim: generous, f: Zip}
		_, _, err := openZip(b, &sourceAt{r: bytes.NewReader(data), ctxErr: check}, int64(len(data)))
		if !errors.Is(err, context.Canceled) {
			t.Errorf("cancelled after %d checks: openZip = %v, want context.Canceled", after, err)
		}
	}
}

// TestIngress_DropsTheSourceError pins the input reader on its own, beneath every parser and projection: a source's
// failure, its wrapped io.EOF included, reads as ErrSource with no byte and nothing of the source, every later Read
// says the same without the source, and only io.EOF itself is an end.
func TestIngress_DropsTheSourceError(t *testing.T) {
	t.Parallel()
	for name, serr := range map[string]error{
		"plain": errors.New("read /srv/secret"), "wrapped EOF": fmt.Errorf("read /srv/secret: %w", io.EOF),
	} {
		g := &ingress{r: iotest.DataErrReader(iotest.ErrReader(serr)), ctxErr: noContext}
		for range 2 {
			n, err := g.Read(make([]byte, 8))
			if n != 0 || !errors.Is(err, ErrSource) || strings.Contains(err.Error(), "secret") {
				t.Errorf("%s: Read = %d, %v, want 0 and ErrSource alone", name, n, err)
			}
			g.r = nil // read once more, it would panic
		}
	}
	g := &ingress{r: strings.NewReader(""), ctxErr: noContext}
	if _, err := g.Read(make([]byte, 8)); err != io.EOF { //nolint:errorlint // io.EOF itself is the contract
		t.Errorf("Read at the end = %v, want io.EOF itself", err)
	}
}
