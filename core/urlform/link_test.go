package urlform_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/cplieger/go/core/urlform"
)

func TestIsHTTPLinkContract(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("contract/link-verdicts.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []struct {
			In   string `json:"in"`
			Why  string `json:"why"`
			Link bool   `json:"link"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) == 0 {
		t.Fatal("the file holds no case")
	}
	for _, c := range file.Cases {
		f := urlform.Classify(c.In)
		if got := f.IsHTTPLink(); got != c.Link {
			t.Errorf("%q is a link: %v, want %v: %s", c.In, got, c.Link, c.Why)
		}
		if c.Link && !urlform.Classify(f.Trimmed).IsHTTPLink() {
			t.Errorf("%q is a link, and what is published of it, %q, is none", c.In, f.Trimmed)
		}
	}
}

// Invalid UTF-8 cannot stand in the file.
func TestIsHTTPLinkRefusesBrokenText(t *testing.T) {
	t.Parallel()
	if urlform.Classify("https://nyaa.si/\xff").IsHTTPLink() {
		t.Error("a link with a broken text is one")
	}
}
