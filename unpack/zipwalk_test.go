package unpack

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
)

// zipDirectory returns a comment-free zip's central-directory offset and size from its end record.
func zipDirectory(data []byte) (offset, size int) {
	end := data[len(data)-zipEndLen:]
	return int(binary.LittleEndian.Uint32(end[16:])), int(binary.LittleEndian.Uint32(end[12:]))
}

// setRecords rewrites a comment-free zip's end record to declare n records.
func setRecords(data []byte, n uint16) []byte {
	data = bytes.Clone(data)
	end := data[len(data)-zipEndLen:]
	binary.LittleEndian.PutUint16(end[8:], n)
	binary.LittleEndian.PutUint16(end[10:], n)
	return data
}

// toZip64 rewrites a comment-free zip to end in a ZIP64 end record declaring records, its locator pointing at
// locAt (the ZIP64 record's own offset when negative), and a classic end record with every field saturated.
func toZip64(data []byte, records uint64, locAt int64) []byte {
	offset, size := zipDirectory(data)
	body := bytes.Clone(data[:len(data)-zipEndLen])
	at := int64(len(body))
	if locAt < 0 {
		locAt = at
	}
	le := binary.LittleEndian
	body = le.AppendUint32(body, zip64EndSig)
	body = le.AppendUint64(body, zip64EndLen-12)
	body = le.AppendUint16(body, 45)
	body = le.AppendUint16(body, 45)
	body = le.AppendUint32(body, 0)
	body = le.AppendUint32(body, 0)
	body = le.AppendUint64(body, records)
	body = le.AppendUint64(body, records)
	body = le.AppendUint64(body, uint64(size))
	body = le.AppendUint64(body, uint64(offset))
	body = le.AppendUint32(body, zip64LocatorSig)
	body = le.AppendUint32(body, 0)
	body = le.AppendUint64(body, uint64(locAt))
	body = le.AppendUint32(body, 1)
	body = append(body, "PK\x05\x06\x00\x00\x00\x00\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\x00\x00"...)
	return body
}

// TestExtract_ZipDirectoryBoundRunsFirst pins that a central directory holding MaxEntries+1 records is refused
// before archive/zip reads it, so no entry lands.
func TestExtract_ZipDirectoryBoundRunsFirst(t *testing.T) {
	t.Parallel()
	data := zipOf(t, reg("a", "x", 0o644), reg("b", "x", 0o644), reg("c", "x", 0o644))
	l := roomy
	l.MaxEntries = 2
	dst, err := extract(t, Zip, data, l)
	if !isLimit(err, MaxEntries, 2) {
		t.Errorf("Extract = %v, want *LimitError{MaxEntries, 2}", err)
	}
	assertEmpty(t, dst)
}

// TestExtract_ZipDeclaredSumRunsFirst pins that declared sizes summing past MaxBytes are refused before the first
// entry lands, though each fits MaxEntryBytes.
func TestExtract_ZipDeclaredSumRunsFirst(t *testing.T) {
	t.Parallel()
	data := zipOf(t, reg("a", strings.Repeat("x", 600), 0o644), reg("b", strings.Repeat("y", 600), 0o644))
	l := Limits{MaxBytes: 1199, MaxEntries: 10, MaxEntryBytes: 600, MaxDict: 1}
	dst, err := extract(t, Zip, data, l)
	if !isLimit(err, MaxBytes, 1199) {
		t.Errorf("Extract = %v, want *LimitError{MaxBytes, 1199}", err)
	}
	assertEmpty(t, dst)
	l.MaxBytes = 1200
	if _, err := extract(t, Zip, data, l); err != nil {
		t.Errorf("Extract at exactly MaxBytes = %v, want nil", err)
	}
}

func TestExtract_ZipEndRecords(t *testing.T) {
	t.Parallel()
	two := zipOf(t, reg("a", "x", 0o644), reg("b", "y", 0o644))
	cases := map[string]struct {
		data []byte
		want string // "" for a clean extract
	}{
		"zip64":                  {toZip64(two, 2, -1), ""},
		"classic count lies":     {setRecords(two, 3), "holds a different number of records"},
		"classic count too low":  {setRecords(two, 1), "holds a different number of records"},
		"zip64 count lies":       {toZip64(two, 5, -1), "holds a different number of records"},
		"zip64 count huge":       {toZip64(two, 1<<62, -1), "holds a different number of records"},
		"zip64 outside":          {toZip64(two, 2, 1<<40), "the zip64 end record is outside the input"},
		"zip64 not at its place": {toZip64(two, 2, 3), "the zip64 end record has no signature"},
		"empty input":            {nil, "no end of central directory record"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dst, err := extract(t, Zip, c.data, roomy)
			if c.want == "" {
				if err != nil {
					t.Errorf("Extract = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Extract = %v, want %q", err, c.want)
			}
			if _, ok := errors.AsType[*LimitError](err); ok {
				t.Errorf("Extract = %v, a *LimitError for a malformed directory", err)
			}
			assertEmpty(t, dst)
		})
	}
}

func TestExtract_ZipDirectoryOutsideTheInput(t *testing.T) {
	t.Parallel()
	data := zipOf(t, reg("a", "x", 0o644))
	end := data[len(data)-zipEndLen:]
	binary.LittleEndian.PutUint32(end[12:], uint32(len(data))) // a directory larger than everything before the end record
	if _, err := extract(t, Zip, data, roomy); err == nil || !strings.Contains(err.Error(), "the zip central directory does not fit the input") {
		t.Errorf("Extract = %v, want the directory refused", err)
	}
}

// TestExtract_ZipWalksBothStarts plants a second central directory where the end record's declared offset points,
// ahead of the real one: archive/zip reads from there when a record sits at that offset, so the walk counts it too.
func TestExtract_ZipWalksBothStarts(t *testing.T) {
	t.Parallel()
	five := zipOf(t, reg("a", "", 0o644), reg("b", "", 0o644), reg("c", "", 0o644), reg("d", "", 0o644), reg("e", "", 0o644))
	fiveOff, fiveSize := zipDirectory(five)
	one := zipOf(t, reg("z", "", 0o644))
	oneOff, _ := zipDirectory(one)
	prefix := make([]byte, oneOff+fiveSize+64)
	copy(prefix[oneOff:], five[fiveOff:fiveOff+fiveSize])
	data := append(prefix, one...)

	l := roomy
	l.MaxEntries = 3
	if _, err := extract(t, Zip, data, l); !isLimit(err, MaxEntries, 3) {
		t.Errorf("Extract = %v, want *LimitError{MaxEntries, 3} from the records at the declared offset", err)
	}
	if _, err := extract(t, Zip, data, roomy); err == nil || !strings.Contains(err.Error(), "holds a different number of records") {
		t.Errorf("Extract = %v, want the five records at the declared offset to contradict the end record's one", err)
	}
}

// failingReaderAt fails every read, its error text carrying a path. Read lets it be Extract's src.
type failingReaderAt struct{ size int64 }

func (failingReaderAt) ReadAt([]byte, int64) (int, error) {
	return 0, errors.New("read /secret/path: input/output error")
}
func (f failingReaderAt) Size() int64 { return f.size }

func (failingReaderAt) Read([]byte) (int, error) { return 0, errors.New("unused") }

func TestExtract_ZipReadFailure(t *testing.T) {
	t.Parallel()
	_, err := Extract(t.Context(), openRoot(t, t.TempDir()), failingReaderAt{size: 1000}, Zip, roomy)
	if !errors.Is(err, ErrSource) {
		t.Errorf("Extract = %v, want a path-free stream error", err)
	}
}
