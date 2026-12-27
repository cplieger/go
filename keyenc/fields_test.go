package keyenc_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/keyenc"
)

// The programs that use the form store it, so its bytes are written out here.
func TestAppendField(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		field, want string
	}{
		"empty":                 {"", "\x00"},
		"short":                 {"ab", "\x02ab"},
		"with a zero byte":      {"\x00", "\x01\x00"},
		"127 bytes":             {strings.Repeat("a", 127), "\x7f" + strings.Repeat("a", 127)},
		"a length of two bytes": {strings.Repeat("a", 300), "\xac\x02" + strings.Repeat("a", 300)},
	} {
		if got := keyenc.AppendField([]byte("x"), c.field); string(got) != "x"+c.want {
			t.Errorf("%s = %q, want %q", name, got, "x"+c.want)
		}
		if got := keyenc.AppendField(nil, []byte(c.field)); string(got) != c.want {
			t.Errorf("%s as bytes = %q, want %q", name, got, c.want)
		}
	}
}

func TestAppendField_fromItsOwnBuffer(t *testing.T) {
	t.Parallel()
	buf := append(make([]byte, 0, 16), "abc"...)
	if got := keyenc.AppendField(buf[:0], buf); string(got) != "\x03abc" {
		t.Errorf("AppendField = %q, want the field as it was", got)
	}
}

func TestFieldDigest(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 300)
	if got, want := keyenc.FieldDigest("ab", "", long), sha256.Sum256([]byte("\x02ab\x00\xac\x02"+long)); got != want {
		t.Errorf("FieldDigest = %x, want the digest of its form, %x", got, want)
	}
	if got := keyenc.FieldDigest([]byte("ab"), nil, []byte(long)); got != keyenc.FieldDigest("ab", "", long) {
		t.Errorf("FieldDigest of bytes = %x, want that of the same strings", got)
	}
	if got := keyenc.FieldDigest[string](); hex.EncodeToString(got[:]) != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Errorf("FieldDigest of nothing = %x, want SHA-256 of no bytes", got)
	}
}

// FuzzAppendField reads a list back, so no two lists share their bytes.
func FuzzAppendField(f *testing.F) {
	f.Add("a", "bc", "")
	f.Add("\x01", strings.Repeat("x", 200), "\x00")
	f.Fuzz(func(t *testing.T, a, b, c string) {
		in := []string{a, b, c}
		var enc []byte
		for _, s := range in {
			enc = keyenc.AppendField(enc, s)
		}
		var out []string
		for r := bytes.NewBuffer(enc); r.Len() > 0; {
			n, err := binary.ReadUvarint(r)
			if err != nil || n > uint64(r.Len()) {
				t.Fatalf("the form of %q does not read back: %v", in, err)
			}
			out = append(out, string(r.Next(int(n))))
		}
		if !slices.Equal(in, out) {
			t.Errorf("%q reads back as %q", in, out)
		}
	})
}
