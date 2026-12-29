package httpserver

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/filesafe"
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
		cause: holdCause(under), file: new("/srv/certs/root.pem"), sibling: new("root.pem.refused-secretname"),
		RootFile: fp(0x10), Live: fp(0x30), Candidate: fp(0x50),
		Given: fp(0x70), Intended: fp(0x90), Found: fp(0xb0),
	}
	names := []string{full.File(), "root.pem", full.Sibling()}
	leaks := slices.Clone(names)
	for _, f := range [][sha256.Size]byte{full.RootFile, full.Live, full.Candidate, full.Given, full.Intended, full.Found} {
		leaks = append(leaks, hex.EncodeToString(f[:]), colonHex(f), strings.ToUpper(hex.EncodeToString(f[:])))
	}
	seen := map[string]bool{}
	for k := RootFileUnreadable; k <= RootKeyFileNotMoved; k++ {
		rr := full
		rr.reason = k
		t.Run(fmt.Sprint(int(k)), func(t *testing.T) {
			text := rr.Error()
			if text == "" || !strings.HasPrefix(text, "httpserver: ") || seen[text] {
				t.Errorf("Error() = %q, want a distinct httpserver message per reason", text)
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
			b, err := json.Marshal(&rr)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range names {
				if strings.Contains(string(b), name) {
					t.Errorf("json.Marshal = %s, which contains %q", b, name)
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

// A refusal over a real filesafe failure renders neither its path nor its
// key file names through json.Marshal or any fmt verb of it or of a copy,
// while errors.As still reaches the cause.
func TestRootRefusalErrorOverARealRefusalRendersNoPath(t *testing.T) {
	_, cause := filesafe.SyncDir(filepath.Join(t.TempDir(), "tok3n-abc123"))
	if cause == nil {
		t.Fatal("SyncDir(missing) = nil, want an error")
	}
	sibling := rootFileName + ".refused-unreadable-secretname"
	rr := &RootRefusalError{cause: holdCause(cause), file: new(rootFileName), sibling: new(sibling), reason: RootKeyFileMovedAside}
	b, err := json.Marshal(rr)
	if err != nil {
		t.Fatal(err)
	}
	renders := map[string]string{"json.Marshal": string(b)}
	for _, verb := range []string{"%s", "%q", "%v", "%+v", "%#v"} {
		renders[verb] = fmt.Sprintf(verb, rr)
		renders[verb+" of a copy"] = fmt.Sprintf(verb, *rr)
		renders[verb+" of a nested copy"] = fmt.Sprintf(verb, struct{ held any }{*rr})
	}
	for what, got := range renders {
		for _, leak := range []string{"tok3n-abc123", rootFileName, sibling} {
			if strings.Contains(got, leak) {
				t.Errorf("%s = %s, which contains %q", what, got, leak)
			}
		}
	}
	if _, ok := errors.AsType[*fs.PathError](rr); !ok {
		t.Error("errors.As does not reach the cause's *fs.PathError")
	}
}

// TestRootRefusalReasonNames pins each reason's String, the value an app logs
// as its reason field: snake_case, distinct, and set for every constant.
func TestRootRefusalReasonNames(t *testing.T) {
	want := map[RootRefusalReason]string{
		RootFileUnreadable:       "root_file_unreadable",
		RootCandidateWithoutRoot: "candidate_without_root",
		RootCandidateUnreadable:  "candidate_unreadable",
		RootFingerprintUnknown:   "fingerprint_unknown",
		RootFingerprintNotStaged: "fingerprint_not_staged",
		RootFileNotLive:          "root_file_not_live",
		RootStatesDisagree:       "states_disagree",
		RootKeyFileMovedAside:    "key_file_moved_aside",
		RootKeyFileNotMoved:      "key_file_not_moved",
	}
	for r := RootFileUnreadable; r <= RootKeyFileNotMoved; r++ {
		if got := r.String(); got != want[r] {
			t.Errorf("RootRefusalReason(%d).String() = %q, want %q", int(r), got, want[r])
		}
		if _, ok := rootRefusalText[r]; !ok {
			t.Errorf("%v has no Error text", r)
		}
	}
	if len(want) != int(RootKeyFileNotMoved) {
		t.Errorf("the test names %d reasons, the constants run to %d", len(want), int(RootKeyFileNotMoved))
	}
	for _, r := range []RootRefusalReason{0, RootKeyFileNotMoved + 1} {
		if got, want := r.String(), fmt.Sprintf("RootRefusalReason(%d)", int(r)); got != want {
			t.Errorf("String() of a value outside the constants = %q, want %q", got, want)
		}
	}
}
