package sealed

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
)

// The vectors are from Python's cryptography package, made from
// docs/format.md and never with this package. The last value is one the first
// version sealed. What opens today opens for ever.
func TestVectors(t *testing.T) {
	text, err := os.ReadFile("testdata/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Keys   []struct{ Key, ID string }
		Files  []string
		Values []struct{ Purpose, Payload, Value string }
	}
	if err := json.Unmarshal(text, &v); err != nil {
		t.Fatal(err)
	}
	var keys []key
	for _, one := range v.Keys {
		b, err := hex.DecodeString(one.Key)
		if err != nil {
			t.Fatal(err)
		}
		k := keyOf(b)
		if k.id != one.ID {
			t.Errorf("the number of key %s = %s, want %s", one.Key, k.id, one.ID)
		}
		keys = append(keys, k)
	}
	for _, one := range v.Values {
		for _, s := range []*Sealer{newSealer(keys[0]), newSealer(keys[1], keys[0])} {
			if got, err := s.Open(Purpose(one.Purpose), one.Value); err != nil || string(got) != one.Payload {
				t.Errorf("Open(%q) = %q, %v; want %q", one.Value, got, err, one.Payload)
			}
		}
		if _, err := newSealer(keys[1]).Open(Purpose(one.Purpose), one.Value); !errors.Is(err, ErrInvalid) {
			t.Errorf("with the other key: %v, want ErrInvalid", err)
		}
	}
	for i, want := range [][]key{{keys[0]}, {keys[1], keys[0]}} {
		if got := string(encode(want...)); got != v.Files[i] {
			t.Errorf("key file %d = %q, want %q", i, got, v.Files[i])
		}
		if got, err := decode([]byte(v.Files[i])); err != nil || len(got) != len(want) || got[0].id != want[0].id {
			t.Errorf("reading key file %d = %v, %v", i, got, err)
		}
	}
}

func TestSealAndOpen(t *testing.T) {
	s := NewEphemeral()
	for _, n := range []int{0, 1, 100, MaxPayload} {
		payload := bytes.Repeat([]byte("x"), n)
		value, err := s.Seal("a", payload)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := s.Open("a", value); err != nil || !bytes.Equal(got, payload) {
			t.Errorf("%d bytes came back as %d, %v", n, len(got), err)
		}
		if again, _ := s.Seal("a", payload); again == value {
			t.Errorf("sealing twice gave the same value")
		}
	}
	if _, err := s.Seal("a", make([]byte, MaxPayload+1)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("too large: %v", err)
	}
	value, _ := s.Seal("settings/a", []byte("secret"))
	for name, bad := range map[string]func() ([]byte, error){
		"another purpose": func() ([]byte, error) { return s.Open("settings/b", value) },
		"another key":     func() ([]byte, error) { return NewEphemeral().Open("settings/a", value) },
		"empty":           func() ([]byte, error) { return s.Open("settings/a", "") },
		"a line end":      func() ([]byte, error) { return s.Open("settings/a", value+"\n") },
		"padding":         func() ([]byte, error) { return s.Open("settings/a", value+"=") },
		"very long":       func() ([]byte, error) { return s.Open("settings/a", strings.Repeat("A", 1<<20)) },
	} {
		if got, err := bad(); !errors.Is(err, ErrInvalid) || got != nil {
			t.Errorf("%s: %q, %v; want ErrInvalid", name, got, err)
		}
	}
	for i := range value {
		for _, c := range []byte("AQgw_-9") {
			if changed := value[:i] + string(c) + value[i+1:]; changed != value {
				if got, err := s.Open("settings/a", changed); !errors.Is(err, ErrInvalid) {
					t.Fatalf("changed at %d: %q, %v; want ErrInvalid", i, got, err)
				}
			}
		}
	}
	for _, none := range []*Sealer{nil, {}} {
		if _, err := none.Seal("a", nil); err == nil {
			t.Error("a Sealer without a key sealed")
		}
		if _, err := none.Open("a", value); err == nil || errors.Is(err, ErrInvalid) {
			t.Errorf("a Sealer without a key: %v, want its own error", err)
		}
	}
}

// Nothing that prints shows a key.
func TestPrinting(t *testing.T) {
	f, err := CreateKeyFile(t.TempDir() + "/keys/app.key")
	if err != nil {
		t.Fatal(err)
	}
	secret := f.sealer.ring()[0].secret.Reveal()
	var out bytes.Buffer
	for _, v := range []any{f, f.sealer, *f.sealer, f.sealer.ring(), f.sealer.ring()[0]} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%q"} {
			fmt.Fprintf(&out, verb+"\n", v)
		}
		slog.New(slog.NewJSONHandler(&out, nil)).Info("x", "v", v)
	}
	for _, bad := range []string{secret, hex.EncodeToString([]byte(secret)), strings.Trim(fmt.Sprintf("%d", []byte(secret)), "[]"), strconv.Quote(secret)} {
		if strings.Contains(strings.ToLower(out.String()), strings.ToLower(bad)) {
			t.Fatalf("a printer showed the key in the form %.6s...", bad)
		}
	}
}

func BenchmarkOpen(b *testing.B) {
	s := NewEphemeral()
	value, _ := s.Seal("a", []byte("a password of usual length"))
	for b.Loop() {
		if _, err := s.Open("a", value); err != nil {
			b.Fatal(err)
		}
	}
}

// Each Sealer names its own key and knows no other.
func TestSealerID(t *testing.T) {
	a, b := NewEphemeral(), NewEphemeral()
	if a.ID() == "" || a.ID() == b.ID() || !a.Has(a.ID()) || a.Has(b.ID()) || a.Has("") {
		t.Errorf("IDs %q and %q: want two, each known to its own Sealer alone", a.ID(), b.ID())
	}
}
