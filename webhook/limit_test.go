package webhook

import (
	"encoding/json/v2"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

// place is the text at a JSON place of what x sends.
func place(t *testing.T, x *Template, m Message, at ...any) string {
	t.Helper()
	f := &filler{t: x, v: values(x), m: &m}
	p, _, bad := x.ready(f)
	if len(bad) > 0 {
		t.Fatal(bad)
	}
	b, ok := p.body(f)
	if !ok {
		t.Fatal("no body")
	}
	var v any
	if err := json.Unmarshal([]byte(b), &v); err != nil {
		t.Fatalf("%v in %s", err, b)
	}
	for _, k := range at {
		switch k := k.(type) {
		case string:
			v = v.(map[string]any)[k]
		case int:
			v = v.([]any)[k]
		}
	}
	s, _ := v.(string)
	return s
}

func TestLimits_theWholePlace(t *testing.T) {
	m := nasty()
	m.Text = strings.Repeat("a_b ", 3000)
	got := place(t, get(t, "discord"), m, "embeds", 0, "description")
	if n := len(utf16.Encode([]rune(got))); n > 4096 || n < 4000 {
		t.Errorf("description has %d characters, want just under 4096", n)
	}
	rest := "…\nSilent for: 2h\nSeen by: node\\_1 @" + afterAt + "here\n" + m.Link
	if !strings.HasSuffix(got, rest) {
		t.Errorf("description ends with %q, want the cut and then %q", got[len(got)-100:], rest)
	}
	if strings.HasSuffix(strings.TrimSuffix(got, rest), `\`) {
		t.Error("the cut left a backslash that would hold down the mark")
	}
}

func TestLimits_inBytes(t *testing.T) {
	m := nasty()
	m.Text, m.Title = strings.Repeat("通知", 3000), strings.Repeat("é", 2000)
	x := get(t, "ntfy")
	if got := place(t, x, m, "message"); len(got) > 4096 || len(got) < 4090 || !utf8.ValidString(got) {
		t.Errorf("message has %d bytes, valid %v, want just under 4096", len(got), utf8.ValidString(got))
	}
	if got := place(t, x, m, "title"); len(got) > 1024 {
		t.Errorf("title has %d bytes, want at most 1024", len(got))
	}
}

func TestLimits_whatStandsBesideStays(t *testing.T) {
	m := nasty()
	m.Title = strings.Repeat("a*b", 2000)
	x := get(t, "discord")
	if got := place(t, x, m, "content"); !strings.HasSuffix(got, "…**") {
		t.Errorf("content ends with %q, want the closing signs", got[len(got)-12:])
	}
	v := set(values(x), "title", strings.Repeat("typed ", 1000)+"{{app}}")
	if got := written(t, x, v, nasty()); !strings.Contains(got, "…knell") && !strings.Contains(got, `…**"`) {
		t.Errorf("typed words took the closing signs with them: %.200s", got)
	}
}

// TestLimits_aSecretIsNeverCut holds that a secret that does not fit its place
// is refused, neither cut nor left out in silence.
func TestLimits_aSecretIsNeverCut(t *testing.T) {
	file := strings.Replace(small, `"body": {"t": "{{title}}"`, `"limits": {"/t": {"bytes": 9}}, "body": {"t": "{{my.key}} {{title}}"`, 1)
	file = strings.Replace(file, `"fields": [`, `"fields": [{"id": "key", "kind": "secret", "name": "Key"},`, 1)
	ts, bad := Load(t.Context(), folder(t, map[string]string{"mine.json": file}))
	if len(bad) > 0 {
		t.Fatal(bad)
	}
	x, _ := ts.Get("mine")
	if err := x.Check(set(values(&x), "key", "abcdefg"), Reach{}); err != nil {
		t.Errorf("a secret that fits: Check = %v", err)
	}
	v, m := set(values(&x), "key", "abcdefghijkl"), nasty()
	if err := x.Check(v, Reach{}); err == nil {
		t.Error("Check took a secret that does not fit")
	}
	if _, ok := x.build(v, &m); ok {
		t.Error("a message was sent without its secret")
	}
}

func TestLimits_aLinkIsLeftOutNotCut(t *testing.T) {
	m := nasty()
	m.Link = "https://app.example.com/" + strings.Repeat("x", 600)
	if got := place(t, get(t, "pushover"), m, "url"); got != "" {
		t.Errorf("url = %q, want none", got)
	}
}

func TestLimits_aLinkBesideWordsIsWholeOrGone(t *testing.T) {
	m := nasty()
	m.Text, m.Details = "Look at it.", nil
	x := get(t, "discord")
	for _, c := range []struct {
		content string
		n       int
		whole   bool
	}{
		{"{{text}}", 3000, true},
		{"{{text}}", 5000, false},
		{"{{text}} {{link}}", 1000, true},
		{"{{text}} {{link}}", 3000, false}, // the template adds it once more
	} {
		m.Link = "https://app.example.com/" + strings.Repeat("x", c.n)
		v := set(values(x), "content", c.content)
		f := &filler{t: x, v: v, m: &m}
		p, _, bad := x.ready(f)
		if len(bad) > 0 {
			t.Fatal(bad)
		}
		b, _ := p.body(f)
		if !strings.Contains(b, "Look at it.") {
			t.Errorf("link of %d in %q: the text is gone", c.n, c.content)
		}
		if whole := strings.Contains(b, m.Link); whole != c.whole || !whole && strings.Contains(b, "https://app") {
			t.Errorf("link of %d in %q: whole %v, want %v in %.200s", c.n, c.content, whole, c.whole, b)
		}
	}
}

func TestLimit_cut(t *testing.T) {
	for _, c := range []struct {
		name, in string
		n        int
		marks    markup
		want     string
	}{
		{"an escaped sign stays whole", `ab\_cd`, 4, markupMarkdown, "ab…"},
		{"an entity stays whole", "ab&amp;cd", 6, markupSlack, "ab…"},
		{"an entity that fits", "ab&amp;cd", 8, markupSlack, "ab&amp;…"},
		{"two units for one sign", "a😀b", 3, markupNone, "a…"},
		{"no room", "abc", 1, markupNone, ""},
		{"no blank before the mark", "ab cd", 4, markupNone, "ab…"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := (limit{Characters: c.n}).cut(c.in, c.n, c.marks); got != c.want {
				t.Errorf("cut(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
			}
		})
	}
}
