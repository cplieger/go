package urlform_test

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/cplieger/go/core/urlform"
)

func TestClass_String(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"": "empty", "https://[": "malformed", "https://nas.example/x": "absolute", "https:nas.example": "hidden_host",
		"//nas.example/x": "protocol_relative", "nas.example/x": "schemeless_host", "/x": "relative",
	} {
		if got := urlform.Classify(raw).Class.String(); got != want {
			t.Errorf("Classify(%q) is of class %q, want %q", raw, got, want)
		}
	}
	for _, c := range []urlform.Class{-1, urlform.ClassRelative + 1} {
		if got := c.String(); got[:6] != "Class(" {
			t.Errorf("a number that is no class reads %q", got)
		}
	}
}

func TestClass_inAJSONLog(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	slog.New(slog.NewJSONHandler(&b, nil)).Info("x", "class", urlform.ClassHiddenHost)
	if !strings.Contains(b.String(), `"class":"hidden_host"`) {
		t.Errorf("the line is %s, want the word", b.String())
	}
}
