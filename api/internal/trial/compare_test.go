package trial

import (
	"strings"
	"testing"

	"github.com/cplieger/go/api"
)

// Each case edits the real description as a release would.
func TestCompare(t *testing.T) {
	t.Parallel()
	h, err := api.New(NewApp(0).Config())
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := h.Generate()
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for name, c := range map[string]struct{ from, to, version, says string }{
		"nothing":             {"", "", "3.4", ""},
		"a corrected text":    {"Goes up with every save.", "It goes up with each save.", "3.4", ""},
		"a wider text":        {`"maxLength": 500`, `"maxLength": 900`, "3.5", "note"},
		"a narrower text":     {`"maxLength": 500`, `"maxLength": 90`, "4.0", "note"},
		"a new enum value":    {`"fr",`, `"fr", "nl",`, "3.5", "nl"},
		"another permission":  {`"x-permission": "titles.edit"`, `"x-permission": "people.manage"`, "4.0", "people.manage"},
		"a renamed answer":    {`"revision"`, `"rev"`, "4.0", "revision"},
		"a removed call":      {`"/api/me"`, `"/api/whoami"`, "4.0", "GET /api/me is gone"},
		"a graver permission": {`"grave": false`, `"grave": true`, "4.0", "is grave now"},
		"another status":      {`"status": 412`, `"status": 409`, "4.0", "changed has status"},
		"an added code":       {`  "no_such_title",`, `  "no_such_title", "locked",`, "3.5", "locked"},
	} {
		if c.from != "" && !strings.Contains(doc, c.from) {
			t.Errorf("%s: the description has no %s", name, c.from)
			continue
		}
		after := strings.ReplaceAll(doc, c.from, c.to)
		if c.from == "" {
			after = doc
		}
		got, err := api.Compare(b, []byte(after))
		if err != nil {
			t.Fatal(name, err)
		}
		v, err := got.Version("3.4")
		if err != nil || v != c.version || !strings.Contains(strings.Join(append(got.Breaks, got.Adds...), "\n"), c.says) {
			t.Errorf("%s: %s, want %s\nbreaks %q\nadds %q", name, v, c.version, got.Breaks, got.Adds)
		}
	}
}
