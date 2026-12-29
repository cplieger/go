package textsafe_test

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
	"testing"

	"github.com/cplieger/go/core/textsafe"
)

// quoted is an error of another service that holds what it was sent.
type quoted struct{ Body string }

func (q quoted) Error() string { return "refused: " + q.Body }

func TestSanitizeError(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		in, want string
		n        int
	}{
		"a line break and an escape": {"a\nb\x1b[31mc", "a b [31mc", 100},
		"the secret":                 {"key s3cr3t is wrong", "key [redacted] is wrong", 100},
		"too long":                   {strings.Repeat("a", 50), "aaaaaaa...", 10},
		"nothing to change":          {"plain", "plain", 100},
		"no limit named":             {strings.Repeat("a", 2000), strings.Repeat("a", 1021) + "...", 0},
	} {
		if got := textsafe.SanitizeError(errors.New(c.in), c.n, "...", "s3cr3t", ""); got.Error() != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	if err := textsafe.SanitizeError(nil, 10, "..."); err != nil {
		t.Errorf("SanitizeError(nil) = %v", err)
	}
}

func TestSanitizeError_keepsTheCause(t *testing.T) {
	t.Parallel()
	err := textsafe.SanitizeError(fmt.Errorf("read: %w: %w", fs.ErrNotExist, quoted{"x"}), 100, "...")
	if _, ok := errors.AsType[quoted](err); !ok || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%v lost its cause", err)
	}
}

// However it is printed, the text is the safe one.
func TestSanitizeError_everyVerb(t *testing.T) {
	t.Parallel()
	err := textsafe.SanitizeError(quoted{"s3cr3t\nfake line"}, 100, "...", "s3cr3t")
	var log bytes.Buffer
	slog.New(slog.NewTextHandler(&log, nil)).Info("x", "error", err)
	slog.New(slog.NewJSONHandler(&log, nil)).Info("x", "error", err)
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		if got := fmt.Sprintf(verb, err); strings.Contains(got, "s3cr3t") || strings.Contains(got, "\n") || strings.Contains(got, "733363723374") {
			t.Errorf("%s prints %q", verb, got)
		}
	}
	if got := log.String(); strings.Contains(got, "s3cr3t") || strings.Count(got, "refused: [redacted] fake line") != 2 || strings.Count(got, "\n") != 2 {
		t.Errorf("the log holds %q, want the safe text once in each form", got)
	}
	if got := fmt.Sprintf("%-8s|", textsafe.SanitizeError(errors.New("ab"), 9, "...")); got != "ab      |" {
		t.Errorf("a width gives %q", got)
	}
}
