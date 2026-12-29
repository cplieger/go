package httpserver_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/httpserver/v3"
)

func secrets(texts ...string) []masked.Secret {
	all := make([]masked.Secret, len(texts))
	for i, text := range texts {
		all[i] = masked.NewSecret(text)
	}
	return all
}

func TestNewTokenSet_dropsBadEntries(t *testing.T) {
	secret := "s3cr3t-token-value"
	oversized := secret + strings.Repeat("x", httpserver.MaxTokenBytes+1-len(secret))
	cases := []struct {
		name    string
		in      []string
		refused []int
		kept    []int
	}{
		{"none", nil, nil, nil},
		{"all good", []string{secret, "second-token"}, nil, []int{0, 1}},
		{"an empty token", []string{secret, ""}, []int{1}, []int{0}},
		{"a token one byte over the bound", []string{oversized, secret}, []int{0}, []int{1}},
		{"a repeated token keeps the first", []string{secret, "second-token", secret}, []int{2}, []int{0, 1}},
		{"a leading space", []string{" " + secret}, []int{0}, nil},
		{"a trailing tab", []string{secret + "\t"}, []int{0}, nil},
		{"a leading no-break space", []string{"\u00a0" + secret}, []int{0}, nil},
		{"a trailing line feed", []string{secret, secret + "\n"}, []int{1}, []int{0}},
		{"an interior control byte", []string{"s3cr3t\x00value"}, []int{0}, nil},
		{"invalid UTF-8", []string{"s3cr3t\xffvalue"}, []int{0}, nil},
		{"an invisible rune", []string{"s3cr3t\u200bvalue"}, []int{0}, nil},
		{"several, ascending", []string{"", secret, " " + secret, oversized, secret}, []int{0, 2, 3, 4}, []int{1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			set, refused := httpserver.NewTokenSet(secrets(tc.in...))
			if !slices.Equal(refused.Positions, tc.refused) {
				t.Errorf("Positions = %v, want %v", refused.Positions, tc.refused)
			}
			if set.Len() != len(tc.kept) {
				t.Errorf("Len = %d, want %d", set.Len(), len(tc.kept))
			}
			for _, i := range tc.kept {
				if index, ok := set.Match(tc.in[i]); !ok || index != i {
					t.Errorf("Match(token %d) = (%d, %v), want (%d, true); a kept token answers its configured position", i, index, ok, i)
				}
			}
			if s := fmt.Sprintf("%#v", refused); strings.Contains(s, "s3cr3t") {
				t.Errorf("refusals %s quote a token", s)
			}
		})
	}
}

func TestNewTokenSet_sinceIsUTCWholeSeconds(t *testing.T) {
	before := time.Now().UTC().Truncate(time.Second)
	_, refused := httpserver.NewTokenSet(secrets(""))
	after := time.Now()
	if refused.Since.Location() != time.UTC {
		t.Errorf("Since location = %v, want UTC", refused.Since.Location())
	}
	if refused.Since.Nanosecond() != 0 {
		t.Errorf("Since = %v, want whole seconds", refused.Since)
	}
	if refused.Since.Before(before) || refused.Since.After(after) {
		t.Errorf("Since = %v, want within [%v, %v]", refused.Since, before, after)
	}
}

// TestNewTokenSet_emptyResultRefusesEverySender pins the fail direction: a
// list whose every entry was dropped must not admit a sender presenting one of
// the dropped values, or presenting nothing.
func TestNewTokenSet_emptyResultRefusesEverySender(t *testing.T) {
	in := []string{"", " padded-token", "padded-token\n"}
	set, refused := httpserver.NewTokenSet(secrets(in...))
	if !slices.Equal(refused.Positions, []int{0, 1, 2}) {
		t.Errorf("Positions = %v, want [0 1 2]", refused.Positions)
	}
	for _, presented := range append(in, "padded-token") {
		if index, ok := set.Match(presented); ok || index != -1 {
			t.Errorf("Match(%q) = (%d, %v), want (-1, false)", presented, index, ok)
		}
	}
}

func TestTokenSet_Match(t *testing.T) {
	set, refused := httpserver.NewTokenSet(secrets("alpha-token", "bravo-token", strings.Repeat("c", httpserver.MaxTokenBytes)))
	if refused.Positions != nil {
		t.Fatalf("Positions = %v, want none", refused.Positions)
	}
	cases := []struct {
		name      string
		presented string
		wantIndex int
		wantOK    bool
	}{
		{"the first", "alpha-token", 0, true},
		{"the second", "bravo-token", 1, true},
		{"one at the bound", strings.Repeat("c", httpserver.MaxTokenBytes), 2, true},
		{"no match", "charlie-token", -1, false},
		{"a prefix of one", "alpha", -1, false},
		{"empty", "", -1, false},
		{"one byte over the bound", strings.Repeat("c", httpserver.MaxTokenBytes+1), -1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			index, ok := set.Match(tc.presented)
			if index != tc.wantIndex || ok != tc.wantOK {
				t.Errorf("Match = (%d, %v), want (%d, %v)", index, ok, tc.wantIndex, tc.wantOK)
			}
		})
	}
}

func TestTokenSet_zeroMatchesNothing(t *testing.T) {
	var set httpserver.TokenSet
	if index, ok := set.Match(""); ok || index != -1 {
		t.Errorf("zero Match(\"\") = (%d, %v), want (-1, false)", index, ok)
	}
	if set.Len() != 0 {
		t.Errorf("zero Len = %d, want 0", set.Len())
	}
}

func TestTokenSet_comparesEveryDigest(t *testing.T) {
	set, _ := httpserver.NewTokenSet(secrets("alpha-token", "", "bravo-token", "charlie-token", "delta-token"))
	calls, restore := httpserver.CountDigestCompares()
	t.Cleanup(restore)
	for _, presented := range []string{"alpha-token", "delta-token", "no-such-token"} {
		*calls = 0
		set.Match(presented)
		if *calls != set.Len() {
			t.Errorf("Match(%q) compared %d digests, want all %d", presented, *calls, set.Len())
		}
	}
	*calls = 0
	set.Match(strings.Repeat("x", httpserver.MaxTokenBytes+1))
	if *calls != 0 {
		t.Errorf("an over-long value was compared %d times, want 0", *calls)
	}
}

func FuzzTokenSet_matchesOnlyItsOwn(f *testing.F) {
	for _, seed := range []string{"", "alpha-token", "alpha-tokem", "bravo", strings.Repeat("z", httpserver.MaxTokenBytes+1)} {
		f.Add(seed)
	}
	configured := []string{"alpha-token", "", "bravo-token"}
	set, _ := httpserver.NewTokenSet(secrets(configured...))
	f.Fuzz(func(t *testing.T, presented string) {
		index, ok := set.Match(presented)
		want := -1
		for i, c := range configured {
			if c != "" && c == presented {
				want = i
			}
		}
		if ok != (want >= 0) || index != want {
			t.Fatalf("Match(%q) = (%d, %v), want index %d", presented, index, ok, want)
		}
	})
}

// FuzzNewTokenSet_keepsEveryOtherEntry holds the drop to the fail direction:
// every kept entry matches at its own position, and a refused one matches
// nothing or an earlier position. TestNewTokenSet_dropsBadEntries owns which
// entries are refused.
func FuzzNewTokenSet_keepsEveryOtherEntry(f *testing.F) {
	f.Add("alpha-token", "bravo-token", "alpha-token")
	f.Add("", " lead", "trail\t")
	f.Add("ok", "a\x00b", "\u200b")
	f.Add(strings.Repeat("z", httpserver.MaxTokenBytes+1), "z", "\xff")
	f.Add("\u00a0x", "x\u2003", "x")
	f.Fuzz(func(t *testing.T, a, b, c string) {
		in := []string{a, b, c}
		set, refused := httpserver.NewTokenSet(secrets(in...))
		if !slices.IsSorted(refused.Positions) {
			t.Fatalf("Positions = %v, want ascending", refused.Positions)
		}
		if set.Len()+len(refused.Positions) != len(in) {
			t.Fatalf("Len %d + %d refused, want %d entries", set.Len(), len(refused.Positions), len(in))
		}
		for i, tok := range in {
			index, ok := set.Match(tok)
			if slices.Contains(refused.Positions, i) {
				if ok && index >= i {
					t.Fatalf("refused entry %d %q Match = (%d, true), want no match or an index below %d", i, tok, index, i)
				}
			} else if !ok || index != i {
				t.Fatalf("kept entry %d Match = (%d, %v), want (%d, true)", i, index, ok, i)
			}
		}
	})
}
