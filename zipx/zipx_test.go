package zipx_test

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/zipx"
)

// archive is a ZIP file with an empty entry for each name.
func archive(t testing.TB, names ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, name := range names {
		if _, err := w.CreateHeader(&zip.FileHeader{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// noted is an archive of two entries with a note at each.
func noted(t testing.TB, note string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, name := range []string{"a", "b"} {
		if _, err := w.CreateHeader(&zip.FileHeader{Name: name, Comment: note}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// ended is an archive of two entries with a note at its end.
func ended(t testing.TB, note string) []byte {
	t.Helper()
	data := archive(t, "a", "b")
	binary.LittleEndian.PutUint16(data[len(data)-2:], uint16(len(note)))
	return append(data, note...)
}

func numbered(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("file%d", i)
	}
	return names
}

func open(data []byte, maxEntries int) (*zip.Reader, error) {
	return zipx.NewReader(bytes.NewReader(data), int64(len(data)), maxEntries)
}

func TestNewReader(t *testing.T) {
	three := archive(t, "a", "dir/", "dir/b")
	count := func(data []byte, declared uint16) []byte { // of the end record, which has no comment
		data = slices.Clone(data)
		binary.LittleEndian.PutUint16(data[len(data)-12:], declared)
		return data
	}
	length := func(data []byte, declared uint32) []byte { // of the list
		data = slices.Clone(data)
		binary.LittleEndian.PutUint32(data[len(data)-10:], declared)
		return data
	}
	behindList := func(data []byte) []byte { // so Go finds the first entry before it reads the list
		return slices.Concat(data[:len(data)-22], []byte("signature"), data[len(data)-22:])
	}
	many := archive(t, numbered(70_000)...) // Go writes a 64-bit end record past 65,535
	for name, c := range map[string]struct {
		data       []byte
		maxEntries int
		entries    int
		want       error
	}{
		"fewer than allowed":          {three, 4, 3, nil},
		"as many as allowed":          {three, 3, 3, nil},
		"one too many":                {three, 2, 0, zipx.ErrTooMany},
		"no entries":                  {archive(t), 1, 0, nil},
		"bytes in front":              {append([]byte("#!/bin/sh\nexit\n"), three...), 3, 3, nil},
		"bytes in front, too many":    {append([]byte("#!/bin/sh\nexit\n"), three...), 2, 0, zipx.ErrTooMany},
		"bytes behind the list":       {behindList(three), 3, 3, nil},
		"64 bits, as many":            {many, 70_000, 70_000, nil},
		"64 bits, one too many":       {many, 69_999, 0, zipx.ErrTooMany},
		"no limit worth the name":     {many, math.MaxInt, 70_000, nil},
		"a text":                      {[]byte("1\n00:00:01,000 --> 00:00:02,000\nHello\n"), 10, 0, zip.ErrFormat},
		"nothing":                     {nil, 10, 0, zip.ErrFormat},
		"says one more than it has":   {count(three, 4), 10, 0, zipx.ErrDamaged},
		"says one less than it has":   {count(three, 2), 10, 0, zipx.ErrDamaged},
		"its list lies outside":       {length(three, 1<<31), 10, 0, zipx.ErrDamaged},
		"cut off at the front":        {three[len(three)-30:], 10, 0, zipx.ErrDamaged},
		"cut off at the end":          {three[:len(three)-22], 10, 0, zipx.ErrDamaged},
		"notes that look like more":   {noted(t, strings.Repeat("PK\x01\x02", 9)), 2, 2, nil},
		"the longest note at its end": {ended(t, strings.Repeat("n", math.MaxUint16)), 2, 2, nil},
		"a note longer than the end":  {append(slices.Clone(three[:len(three)-2]), 9, 0), 10, 0, zipx.ErrDamaged},
	} {
		t.Run(name, func(t *testing.T) {
			r, err := open(c.data, c.maxEntries)
			if !errors.Is(err, c.want) || errors.Is(err, zip.ErrFormat) != (c.want == zip.ErrFormat) { //nolint:errorlint // the row's own value
				t.Fatalf("NewReader = %v, want %v", err, c.want)
			}
			if (r == nil) != (c.want != nil) || r != nil && len(r.File) != c.entries {
				t.Errorf("reader %+v, want %d entries", r, c.entries)
			}
		})
	}
}

// Go looks for the first entry at the place the archive names, and again behind the
// bytes that stand in front of it.
func TestNewReader_bytesInFront(t *testing.T) {
	data := archive(t, numbered(500)...)
	for front := range 200 {
		for _, fill := range []string{"\x00", "PK\x01\x02"} {
			file := append([]byte(strings.Repeat(fill, front)[:front]), data...)
			if r, err := open(file, 500); err != nil || len(r.File) != 500 {
				t.Errorf("%d bytes in front: NewReader = %v, want 500 entries", front, err)
			}
			if _, err := open(file, 200); !errors.Is(err, zipx.ErrTooMany) {
				t.Errorf("%d bytes in front, 200 allowed: NewReader = %v, want ErrTooMany", front, err)
			}
		}
	}
}

// An archive kept unpacked inside another has a list of its own near the end.
func TestNewReader_archiveInside(t *testing.T) {
	inner := archive(t, numbered(60)...)
	for nameLen := 1; nameLen < 200; nameLen++ {
		var b bytes.Buffer
		w := zip.NewWriter(&b)
		f, err := w.CreateHeader(&zip.FileHeader{Name: strings.Repeat("n", nameLen), Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write(inner)
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := open(b.Bytes(), 1); err != nil {
			t.Errorf("name of %d bytes: NewReader = %v", nameLen, err)
		}
	}
}

func TestNewReader_wrongCall(t *testing.T) {
	if r, err := open(archive(t, "a"), 0); r != nil || err == nil || errors.Is(err, zipx.ErrTooMany) {
		t.Errorf("NewReader with maxEntries 0 = %v, %v, want an error of its own", r, err)
	}
}

func TestNewReader_entriesOpen(t *testing.T) {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	text := "PK\x01\x02" + strings.Repeat("\x00", 42) // as a whole entry of the list looks
	for i := range 3 {
		f, err := w.CreateHeader(&zip.FileHeader{Name: fmt.Sprint(i), Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(f, strings.Repeat(text, 5000))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := open(b.Bytes(), 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range r.File {
		t.Run(f.Name, func(t *testing.T) {
			t.Parallel()
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer rc.Close()
			if got, err := io.ReadAll(rc); err != nil || string(got) != strings.Repeat(text, 5000) {
				t.Errorf("%d bytes, error %v", len(got), err)
			}
		})
	}
}

type failing struct {
	io.ReaderAt
	after int64
	err   error
}

func (f failing) ReadAt(p []byte, off int64) (int, error) {
	if off < f.after {
		return 0, f.err
	}
	return f.ReaderAt.ReadAt(p, off)
}

func TestNewReader_errorOfTheFile(t *testing.T) {
	gone := errors.New("the disk is gone")
	data := archive(t, numbered(100)...)
	for name, c := range map[string]struct {
		data  []byte
		after int64
	}{
		"at the end":       {data, math.MaxInt64},
		"in the list":      {data, int64(len(data)) - 1024},
		"at its beginning": {bytes.Repeat([]byte("no archive"), 10_000), 10},
	} {
		if _, err := zipx.NewReader(failing{bytes.NewReader(c.data), c.after, gone}, int64(len(c.data)), 100); err != gone { //nolint:errorlint // as it is
			t.Errorf("%s: NewReader = %v, want the file's own error", name, err)
		}
	}
}

func TestNewReader_shortFile(t *testing.T) {
	data := archive(t, "a")
	if _, err := zipx.NewReader(bytes.NewReader(data), int64(len(data))+100, 5); !errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, zipx.ErrDamaged) {
		t.Errorf("NewReader of a file shorter than it was said to be = %v, want io.ErrUnexpectedEOF", err)
	}
}

// An archive that points outside itself is damaged, and the file is not to blame.
func TestNewReader_pointsOutside(t *testing.T) {
	for _, at := range []uint64{1 << 20, math.MaxInt64, 1 << 63, math.MaxUint64} {
		file := newEndless(0, 0, 5, 5)
		binary.LittleEndian.PutUint64(file.end[56+8:], at)
		if _, err := zipx.NewReader(file, file.size(), 5); !errors.Is(err, zipx.ErrDamaged) {
			t.Errorf("end record said to be at %d: NewReader = %v, want ErrDamaged", at, err)
		}
	}
}

// The list may hold 512 bytes for each entry allowed and 1 MiB.
func TestNewReader_lengthOfTheList(t *testing.T) {
	const entries = 1024
	for nameLen, want := range map[int]error{
		(1<<20)/entries + 512 - 46: nil,
		(1<<20)/entries + 513 - 46: zipx.ErrTooMany,
	} {
		file := newEndless(0, nameLen, entries, entries)
		if _, err := zipx.NewReader(file, file.size(), entries); !errors.Is(err, want) {
			t.Errorf("names of %d bytes: NewReader = %v, want %v", nameLen, err, want)
		}
	}
}

// endless is an archive whose list holds entries of one form, made as it is read.
// front bytes stand before the list, where the files are.
type endless struct {
	entry   []byte
	end     []byte
	front   int64
	entries int64
	read    int64
}

func newEndless(front uint64, nameLen int, entries, declared uint64) *endless {
	entry := make([]byte, 46+nameLen)
	copy(entry, "PK\x01\x02")
	binary.LittleEndian.PutUint16(entry[28:], uint16(nameLen))
	list := uint64(len(entry)) * entries
	end := make([]byte, 56+20+22)
	copy(end, "PK\x06\x06")
	binary.LittleEndian.PutUint64(end[24:], declared)
	binary.LittleEndian.PutUint64(end[32:], declared)
	binary.LittleEndian.PutUint64(end[40:], list)
	binary.LittleEndian.PutUint64(end[48:], front)
	copy(end[56:], "PK\x06\x07")
	binary.LittleEndian.PutUint64(end[64:], front+list)
	binary.LittleEndian.PutUint32(end[72:], 1)
	copy(end[76:], "PK\x05\x06")
	for i := 84; i < 96; i++ {
		end[i] = 0xff
	}
	return &endless{entry: entry, front: int64(front), entries: int64(entries), end: end}
}

// endsInRecord moves the 64-bit end record into the note at the very end.
func (e *endless) endsInRecord() *endless {
	record, locator, end := e.end[:56], e.end[56:76], e.end[76:]
	binary.LittleEndian.PutUint64(locator[8:], uint64(e.listEnd())+20+22)
	binary.LittleEndian.PutUint16(end[20:], uint16(len(record)))
	e.end = slices.Concat(locator, end, record)
	return e
}

// behind puts n bytes in front of the archive, which knows nothing of them.
func (e *endless) behind(n int64) *endless {
	e.front += n
	binary.LittleEndian.PutUint64(e.end[64:], uint64(e.listEnd()))
	return e
}

func (e *endless) size() int64 { return e.listEnd() + int64(len(e.end)) }

func (e *endless) listEnd() int64 { return e.front + e.entries*int64(len(e.entry)) }

func (e *endless) ReadAt(p []byte, off int64) (int, error) {
	for i := range p {
		switch at := off + int64(i); {
		case at < e.front:
			p[i] = 0
		case at < e.listEnd():
			p[i] = e.entry[(at-e.front)%int64(len(e.entry))]
		case at < e.size():
			p[i] = e.end[at-e.listEnd()]
		default:
			e.read += int64(i)
			return i, io.EOF
		}
	}
	e.read += int64(len(p))
	return len(p), nil
}

// A list that Go would read whole is given up after what is allowed, whatever the
// archive says of its length.
func TestNewReader_memoryIsBounded(t *testing.T) {
	const most = 10 << 20
	for name, c := range map[string]struct {
		file       *endless
		maxEntries int
	}{
		"4 million entries":                    {newEndless(0, 0, 4_000_000, 4_000_000), 20_000},
		"4 million entries, 5 of them named":   {newEndless(0, 0, 4_000_000, 5), 20_000},
		"5 entries, room asked for 4 million":  {newEndless(1<<27, 0, 5, 4_000_000), 20_000},
		"the same, asked for at the very end":  {newEndless(1<<27, 0, 5, 4_000_000).endsInRecord(), 20_000},
		"4 million behind 46 bytes":            {newEndless(0, 0, 4_000_000, 5).behind(46), 20_000},
		"few entries with names of 64 KB":      {newEndless(0, 65_535, 2000, 2000), 2000},
		"few entries with long names, unnamed": {newEndless(0, 65_535, 2000, 5), 2000},
	} {
		t.Run(name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			_, err := zipx.NewReader(c.file, c.file.size(), c.maxEntries)
			runtime.ReadMemStats(&after)
			if !errors.Is(err, zipx.ErrTooMany) {
				t.Errorf("NewReader = %v, want ErrTooMany", err)
			}
			if got := after.TotalAlloc - before.TotalAlloc; got > most {
				t.Errorf("%d MB allocated, want at most %d", got>>20, most>>20)
			}
			if c.file.read > most {
				t.Errorf("%d MB read, want at most %d", c.file.read>>20, most>>20)
			}
		})
	}
}
