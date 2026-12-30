package textsafe_test

import (
	"errors"
	"io"
	"math"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/cplieger/go/core/textsafe"
)

// escaped is s with every byte as JSON's \u escape.
func escaped(s string) string {
	var b strings.Builder
	for i := range len(s) {
		b.WriteString(`\u00` + string("0123456789abcdef"[s[i]>>4]) + string("0123456789abcdef"[s[i]&15]))
	}
	return b.String()
}

// A key that lies across the cap shows none of its letters, in every spelling and at
// every place, one that repeats itself included.
func TestReadCapped_showsNoPartOfAKey(t *testing.T) {
	t.Parallel()
	const n = 40
	for _, key := range []string{"aaaaaa", "Zq7wZq7wZq", "k%y w+th/all"} {
		for name, spelled := range map[string]string{"as it is": key, "as JSON": escaped(key), "in a URL": url.QueryEscape(key)} {
			for at := range n + 1 {
				before := strings.Repeat("-", at)
				text, cut, err := textsafe.ReadCapped(strings.NewReader(before+spelled+strings.Repeat("-", 200)), n, "", key)
				if err != nil || !cut || len(text) > n {
					t.Fatalf("%q %s at %d: %q, %v, %v", key, name, at, text, cut, err)
				}
				if rest := strings.Trim(strings.ReplaceAll(text, "[redacted]", ""), "-"); rest != "" && !strings.HasPrefix("[redacted]", rest) {
					t.Errorf("%q %s at %d leaves %q in %q", key, name, at, rest, text)
				}
			}
		}
	}
}

// A read that breaks off gives no text: half a key could be its end.
func TestReadCapped_aFailedReadGivesNoText(t *testing.T) {
	t.Parallel()
	broken := errors.New("broken")
	r := io.MultiReader(strings.NewReader("refused: Zq7w"), iotest.ErrReader(broken))
	if text, cut, err := textsafe.ReadCapped(r, 100, "...", "Zq7wZq7wZq"); text != "" || cut || !errors.Is(err, broken) {
		t.Errorf("ReadCapped = %q, %v, %v; want no text and the reader's error", text, cut, err)
	}
}

// endless gives the same letter for ever and counts what was taken.
type endless struct{ read int }

func (e *endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	e.read += len(p)
	return len(p), nil
}

func TestReadCapped_readsNoFurtherThanAKeyReaches(t *testing.T) {
	t.Parallel()
	for _, n := range []int{-1, 0, 10} {
		var all endless
		text, cut, err := textsafe.ReadCapped(&all, n, "...", "0123456789")
		if err != nil || !cut || len(text) > max(n, 0) {
			t.Errorf("n %d: %q, %v, %v; want it cut", n, text, cut, err)
		}
		if limit := max(n, 0) + 2*10*12 + 1; all.read > limit {
			t.Errorf("n %d: %d bytes read, want at most %d", n, all.read, limit)
		}
	}
	if text, cut, err := textsafe.ReadCapped(strings.NewReader("all of it"), math.MaxInt, "...", "0123456789"); text != "all of it" || cut || err != nil {
		t.Errorf("with no real cap: %q, %v, %v", text, cut, err)
	}
}

// FuzzReadCapped holds that it answers what SanitizeCapped answers for the whole text.
func FuzzReadCapped(f *testing.F) {
	f.Add("refused: Zq7wZq7wZq", 12, "Zq7wZq7wZq")
	f.Add("aaaaaaaaaaaa", 5, "aaaa")
	f.Add(`\u0041\u0042\u0043`, 3, "ABC")
	f.Add("\xc3\xa9\xc3\xa9\xe2", 3, "")
	f.Add("a%2Bb c+d", 4, "+b c")
	f.Add("abcd", 3, "")
	// The mark for the first key makes room up to the second, which ends twice as far.
	f.Add(`\ud83d\ude00\ud83d\ude01-\ud83d\ude00\ud83d\ude01`, 20, "\U0001F600\U0001F601")
	f.Fuzz(func(t *testing.T, all string, n int, secret string) {
		if len(secret) > 1<<10 || n > 1<<20 {
			t.Skip()
		}
		want, wantCut := textsafe.SanitizeCapped(all, n, "...", secret)
		got, cut, err := textsafe.ReadCapped(iotest.HalfReader(strings.NewReader(all)), n, "...", secret)
		if err != nil || got != want || cut != wantCut {
			t.Fatalf("ReadCapped(%q, %d, %q) = %q, %v, %v; SanitizeCapped gives %q, %v", all, n, secret, got, cut, err, want, wantCut)
		}
	})
}
