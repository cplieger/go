package webhook

import (
	"encoding/json/v2"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

// FuzzFill_staysInPlace holds that no word of a message breaks out of its
// place: the body stays JSON of the same shape and every limit holds.
func FuzzFill_staysInPlace(f *testing.F) {
	for _, s := range []string{`"`, `\`, "\x00", "{{title}}", "{{my.key}}", "\u2028", "&amp;", strings.Repeat("_", 5000), "\xff"} {
		f.Add(s, s)
	}
	f.Add("Late", strings.Repeat("https://example.com/ ", 400))
	ts, _ := Load(f.Context(), "")
	all := ts.All()
	f.Fuzz(func(t *testing.T, title, text string) {
		m := Message{Title: title, Text: text, App: title, Details: []Detail{{title, text}}}
		for i := range all {
			x := &all[i]
			req, ok := x.build(values(x), &m)
			if !ok {
				if len(title)+len(text) < maxBody/8 {
					t.Fatalf("%s: no request", x.ID)
				}
				continue // larger than any service takes
			}
			body := asText(t, req)
			_, body, _ = strings.Cut(body, "\n\n")
			if !utf8.ValidString(body) {
				t.Fatalf("%s: not valid UTF-8", x.ID)
			}
			var v map[string]any
			if err := json.Unmarshal([]byte(body), &v); err != nil {
				t.Fatalf("%s: %v in %q", x.ID, err, body)
			}
			if strings.TrimSpace(line(title)) == "Late" && !strings.Contains(body, "Late") {
				t.Errorf("%s: the title is lost in %q", x.ID, body)
			}
			for at, l := range x.req.limits {
				s := textAt(v, at)
				if n := len(utf16.Encode([]rune(s))); l.Characters > 0 && n > l.Characters || l.Bytes > 0 && len(s) > l.Bytes {
					t.Errorf("%s: %s has %d characters and %d bytes, more than %+v", x.ID, at, n, len(s), l)
				}
			}
		}
	})
}

func textAt(v any, at string) string {
	for k := range strings.SplitSeq(strings.TrimPrefix(at, "/"), "/") {
		switch x := v.(type) {
		case map[string]any:
			v = x[k]
		case []any:
			i, _ := strconv.Atoi(k)
			v = x[i]
		}
	}
	s, _ := v.(string)
	return s
}

// FuzzTemplate_openedIsTheSame reads any file. What it accepts can be checked,
// shown and filled, and sends the same when it is opened.
func FuzzTemplate_openedIsTheSame(f *testing.F) {
	f.Add([]byte(small))
	entries, _ := shipped.ReadDir("templates")
	for _, e := range entries {
		b, _ := shipped.ReadFile("templates/" + e.Name())
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		x, bad := parseTemplate(b)
		if bad != nil {
			if x != nil || bad.why == "" {
				t.Fatalf("refused with %+v and a template", bad)
			}
			return
		}
		m := nasty()
		_ = x.Check(nil, Reach{})
		_ = x.Shown(nil)
		_, _ = x.Preview(nil, m)
		y := x.Opened()
		a, one := x.build(nil, &m)
		c, two := y.build(nil, &m)
		if one != two {
			t.Fatalf("closed %v, opened %v", one, two)
		}
		if one && asText(t, a) != asText(t, c) {
			t.Fatal("the opened template sends something else")
		}
	})
}
