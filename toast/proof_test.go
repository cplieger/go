package toast_test

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/cplieger/go/toast"
)

// A proof in its header form: 32 lowercase hex, a dot, and 32 bytes as 43
// characters of unpadded base64url.
const (
	proofID     = "0123456789abcdef0123456789abcdef"
	proofSecret = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8" //gitleaks:allow (test vector: the bytes 0 to 31)
)

func TestParseProof(t *testing.T) {
	p, err := toast.ParseProof(proofID + "." + proofSecret)
	if err != nil {
		t.Fatalf("ParseProof of a valid value: %v", err)
	}
	var want [32]byte
	for i := range want {
		want[i] = byte(i)
	}
	if p.Installation != proofID || p.Secret != want {
		t.Errorf("ParseProof = %+v, want %s with the bytes 0 to 31", p, proofID)
	}
	for name, v := range map[string]string{
		"empty":                  "",
		"75 bytes":               proofID + "." + proofSecret[:42],
		"77 bytes":               proofID + "." + proofSecret + "A",
		"upper-case hex":         strings.ToUpper(proofID) + "." + proofSecret,
		"no dot":                 proofID + "_" + proofSecret,
		"padded base64":          proofID + "." + proofSecret[:42] + "=",
		"standard base64":        proofID + "." + "+" + proofSecret[1:],
		"non-canonical last bit": proofID + "." + proofSecret[:42] + "9",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := toast.ParseProof(v); !errors.Is(err, toast.ErrProofShape) {
				t.Errorf("ParseProof = %v, want ErrProofShape", err)
			}
		})
	}
}

// FuzzParseProof holds ParseProof to its shape: a value it accepts is
// exactly its parts written back, any other answers ErrProofShape, and no
// error carries the value.
func FuzzParseProof(f *testing.F) {
	f.Add(proofID + "." + proofSecret)
	f.Add(proofID + "." + proofSecret[:42] + "9")
	f.Add(strings.ToUpper(proofID) + "." + proofSecret)
	f.Add("")
	f.Add(strings.Repeat(".", 76))
	f.Fuzz(func(t *testing.T, v string) {
		p, err := toast.ParseProof(v)
		if err != nil {
			if !errors.Is(err, toast.ErrProofShape) || err.Error() != toast.ErrProofShape.Error() {
				t.Fatalf("ParseProof(%q) = %v, want ErrProofShape alone", v, err)
			}
			return
		}
		if got := p.Installation + "." + base64.RawURLEncoding.EncodeToString(p.Secret[:]); got != v {
			t.Fatalf("ParseProof(%q) answered parts that write back as %q", v, got)
		}
	})
}
