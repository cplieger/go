package httpserver

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// colonHex is the openssl -fingerprint form of a fingerprint.
func colonHex(fp [sha256.Size]byte) string {
	parts := make([]string, len(fp))
	for i, b := range fp {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, ":")
}

func TestRootRefusalErrorFormatsNoOperatorValue(t *testing.T) {
	under := errors.New("underlying")
	fp := func(b byte) (out [sha256.Size]byte) {
		for i := range out {
			out[i] = b + byte(i)
		}
		return out
	}
	full := RootRefusalError{
		Err: under, File: "/srv/certs/root.pem", Sibling: "root.pem.refused-secretname",
		RootFile: fp(0x10), Live: fp(0x30), Candidate: fp(0x50),
		Given: fp(0x70), Intended: fp(0x90), Found: fp(0xb0),
	}
	leaks := []string{full.File, "root.pem", full.Sibling}
	for _, f := range [][sha256.Size]byte{full.RootFile, full.Live, full.Candidate, full.Given, full.Intended, full.Found} {
		leaks = append(leaks, hex.EncodeToString(f[:]), colonHex(f), strings.ToUpper(hex.EncodeToString(f[:])))
	}
	seen := map[string]bool{}
	for k := refusalRootUnreadable; k <= refusalNotMoved; k++ {
		rr := full
		rr.kind = k
		t.Run(fmt.Sprint(int(k)), func(t *testing.T) {
			text := rr.Error()
			if text == "" || !strings.HasPrefix(text, "httpserver: ") || seen[text] {
				t.Errorf("Error() = %q, want a distinct httpserver message per kind", text)
			}
			seen[text] = true
			for _, verb := range []string{"%v", "%s", "%q", "%+v", "%#v", "%x", "%d"} {
				got := fmt.Sprintf(verb, &rr)
				for _, leak := range leaks {
					if strings.Contains(got, leak) {
						t.Errorf("%s renders %q, which contains %q", verb, got, leak)
					}
				}
			}
			if got := fmt.Sprintf("%v", &rr); got != text {
				t.Errorf("%%v = %q, want the fixed text %q", got, text)
			}
			if got := fmt.Errorf("wrapped: %w", &rr).Error(); got != "wrapped: "+text {
				t.Errorf("wrapped = %q", got)
			}
			if !errors.Is(&rr, under) {
				t.Error("Unwrap does not reach Err")
			}
		})
	}
}
