package gen_test

import (
	"bytes"
	"compress/gzip"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/secretscan/internal/gen"
)

const rulesFile = "../../rules_gen.go"

// TestRulesGenIsGenerated renders rules_gen.go from the pinned file and
// compares it with the committed one. With UPDATE_RULES=1 it writes the
// rendering instead, never under CI, so a stale file fails there rather than
// being rewritten.
func TestRulesGenIsGenerated(t *testing.T) {
	have, err := os.ReadFile(rulesFile)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := gen.ReadPin(have)
	if err != nil {
		t.Fatal(err)
	}
	gz, err := os.ReadFile("pinned/gitleaks.toml.gz")
	if err != nil {
		t.Fatal(err)
	}
	data, err := gen.Decompress(gz)
	if err != nil {
		t.Fatal(err)
	}
	tab, err := gen.Parse(pin, data)
	if err != nil {
		t.Fatal(err)
	}
	want, err := gen.Render(&tab)
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case os.Getenv("UPDATE_RULES") == "1":
		if os.Getenv("CI") != "" {
			t.Fatal("UPDATE_RULES is refused under CI")
		}
		if err := os.WriteFile(rulesFile, want, 0o644); err != nil {
			t.Fatal(err)
		}
		have = want
	case !bytes.Equal(have, want):
		t.Error("rules_gen.go differs from what the pinned file generates; re-render it with UPDATE_RULES=1 go test -count=1 -run ^TestRulesGenIsGenerated$ . in secretscan/internal/gen")
	}
	golden, err := os.ReadFile("../../testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{"rules_gen.go": have, "pinned/gitleaks.toml.gz": gz, "testdata/golden.json": golden} {
		if id := tab.Exposes(b); id != "" {
			t.Errorf("%s holds a string rule %s matches", name, id)
		}
	}
}

func TestCompressRoundTrip(t *testing.T) {
	data := []byte("title = \"x\"\n")
	gz, err := gen.Compress(data)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := gen.Decompress(gz); err != nil || !bytes.Equal(got, data) {
		t.Errorf("Decompress(Compress(x)) = %q, %v", got, err)
	}
	if zr, err := gzip.NewReader(bytes.NewReader(gz)); err != nil || !zr.ModTime.IsZero() || zr.Name != "" {
		t.Error("Compress writes a timestamp or name into the gzip header, so the pin is not reproducible")
	}
	if _, err := gen.Decompress(data); err == nil {
		t.Error("Decompress accepted bytes that are not gzip")
	}
}

func TestRenderSplitsProviderShapes(t *testing.T) {
	sample := "tok_" + strings.Repeat("Q", 12)
	file := `
[[rules]]
id = "tok"
regex = '''tok_[A-Z]{12}'''
[[rules.allowlists]]
regexes = ['''^` + sample + `$''']

[[rules]]
id = "generic-x"
regex = '''x=(\w+)'''
`
	tab, err := gen.Parse(pin, []byte(file))
	if err != nil {
		t.Fatal(err)
	}
	src, err := gen.Render(&tab)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), sample) {
		t.Errorf("rendered source holds %q whole:\n%s", sample, src)
	}
	if !strings.Contains(string(src), "` + `") {
		t.Errorf("rendered source has no concatenation:\n%s", src)
	}
}

// TestRenderSplitsAnchoredSample covers a provider rule that wants a
// delimiter after its token: in an allowlist regex the sample is followed by
// regex syntax, which the rule does not take for one. A token may itself
// hold a dot, which is regex syntax too.
func TestRenderSplitsAnchoredSample(t *testing.T) {
	const plain, dotted = `\b(tok_[A-Z]{12})(?:[\s;]|$)`, `\b(tok\.[A-Z]{12})(?:[\s;]|$)`
	under, dot := "tok_"+strings.Repeat("Q", 12), "tok."+strings.Repeat("Q", 12)
	for _, tc := range []struct{ shape, sample, entry string }{
		{plain, under, "^" + under + "$"},
		{plain, under, `\b` + under + `\b`},
		{plain, under, "(?i)" + under + `\.`},
		{plain, under, `\x60` + under + `\x60`},
		{dotted, dot, "^" + dot + "$"},
		{dotted, dot, dot + `\b`},
	} {
		shape, sample, entry := tc.shape, tc.sample, tc.entry
		t.Run(entry, func(t *testing.T) {
			if regexp.MustCompile(shape).MatchString(entry) {
				t.Fatalf("the rule matches %q itself, so this case tests nothing", entry)
			}
			file := "[[rules]]\nid = \"tok\"\nregex = '''" + shape + "'''\n[[rules.allowlists]]\nregexes = ['''" + entry + "''']\n"
			tab, err := gen.Parse(pin, []byte(file))
			if err != nil {
				t.Fatal(err)
			}
			if id := tab.Exposes([]byte(entry)); id != "tok" {
				t.Errorf("Exposes(%q) = %q, want tok", entry, id)
			}
			src, err := gen.Render(&tab)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(src), sample) || tab.Exposes(src) != "" {
				t.Errorf("rendered source exposes %q:\n%s", sample, src)
			}
		})
	}
}

func TestExposesSkipsGeneric(t *testing.T) {
	tab, err := gen.Parse(pin, []byte("[[rules]]\nid = \"generic-x\"\nregex = '''x=(\\w+)'''\n"))
	if err != nil {
		t.Fatal(err)
	}
	if id := tab.Exposes([]byte("x=abc")); id != "" {
		t.Errorf("Exposes = %q, want a generic rule ignored", id)
	}
}

// TestRenderHeaderOneLine renders a Table Parse would refuse: each
// externally supplied header field stays on its own comment line.
func TestRenderHeaderOneLine(t *testing.T) {
	const inject = "x\n//go:generate echo injected\n"
	tab := gen.Table{
		Tag:        inject,
		Commit:     inject,
		MinVersion: inject,
		SHA256:     inject,
		Dropped:    []string{inject, "b"},
	}
	src, err := gen.Render(&tab)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(src), "\n") {
		if strings.HasPrefix(line, "//go:") {
			t.Errorf("rendered header holds the directive line %q", line)
		}
	}
}

var pin = gen.Pin{Tag: "v0.0.1", Commit: strings.Repeat("a", 40)}

func TestParse(t *testing.T) {
	const file = `
minVersion = "v8.25.0"
[allowlist]
paths = ['''\.png$''']
regexes = ['''^example$''']
stopwords = ["Sample"]

[[rules]]
id = "generic-thing"
regex = '''thing=(\w+)'''
keywords = ["THING"]
[[rules.allowlists]]
condition = "AND"
paths = ['''\.md$''']
regexes = ['''x''']

[[rules]]
id = "file-only"
path = '''\.p12$'''

[[rules]]
id = "specific"
regex = '''sp_(\w+)_(\w+)'''
secretGroup = 2
entropy = 3.5
[[rules.allowlists]]
regexTarget = "line"
regexes = ['''ok''']
[[rules.allowlists]]
paths = ['''\.lock$''']
`
	tab, err := gen.Parse(pin, []byte(file))
	if err != nil {
		t.Fatal(err)
	}
	t.Run("order", func(t *testing.T) {
		var ids []string
		for _, r := range tab.Rules {
			ids = append(ids, r.ID)
		}
		if want := []string{"specific", "generic-thing"}; !slices.Equal(ids, want) {
			t.Errorf("rules %v, want %v", ids, want)
		}
	})
	t.Run("path rule dropped", func(t *testing.T) {
		if !slices.Equal(tab.Dropped, []string{"file-only"}) {
			t.Errorf("dropped %v", tab.Dropped)
		}
	})
	t.Run("global allowlist", func(t *testing.T) {
		g := tab.Global
		if g == nil || !slices.Equal(g.Regexes, []string{"^example$"}) || !slices.Equal(g.Stopwords, []string{"sample"}) {
			t.Errorf("global %+v", g)
		}
	})
	t.Run("pathless allowlists", func(t *testing.T) {
		if n := len(tab.Rules[1].Allowlists); n != 0 {
			t.Errorf("generic-thing keeps %d allowlists, want its AND one dropped", n)
		}
		al := tab.Rules[0].Allowlists
		if len(al) != 1 || al[0].Target != "line" {
			t.Errorf("specific's allowlists %+v, want the line one only", al)
		}
	})
	t.Run("fields", func(t *testing.T) {
		r := tab.Rules[0]
		if r.SecretGroup != 2 || r.Entropy != 3.5 || !slices.Equal(tab.Rules[1].Keywords, []string{"thing"}) {
			t.Errorf("rule %+v", r)
		}
	})
	t.Run("render", func(t *testing.T) {
		src, err := gen.Render(&tab)
		if err != nil {
			t.Fatal(err)
		}
		got, err := gen.ReadPin(src)
		if err != nil || got != pin {
			t.Errorf("ReadPin = %+v, %v", got, err)
		}
		for line := range strings.SplitSeq(string(src), "\n") {
			if strings.Contains(line, "`") && !strings.HasSuffix(line, "// gitleaks:allow") {
				t.Errorf("line %q holds a rule string with no gitleaks:allow", line)
			}
		}
	})
}

func TestParseRefuses(t *testing.T) {
	for _, tc := range []struct{ name, file, want string }{
		{"unknown key", "[[rules]]\nid = \"a\"\nregex = 'a'\nskipReport = true\n", "unknown keys: rules.skipReport"},
		{"unknown table", "[[rules]]\nid = \"a\"\nregex = 'a'\n[[rules.required]]\nid = \"b\"\n", "unknown keys"},
		{"RE2 refusal", "[[rules]]\nid = \"look\"\nregex = '''a(?=b)'''\n", `rule "look"`},
		{"AND without path", "[[rules]]\nid = \"a\"\nregex = 'a'\n[[rules.allowlists]]\ncondition = \"AND\"\nregexes = ['b']\nstopwords = ['c']\n", "an AND allowlist naming no path or commit"},
		{"unknown condition", "[[rules]]\nid = \"a\"\nregex = 'a'\n[[rules.allowlists]]\ncondition = \"XOR\"\nregexes = ['b']\n", "unknown allowlist condition"},
		{"unknown target", "[[rules]]\nid = \"a\"\nregex = 'a'\n[[rules.allowlists]]\nregexTarget = \"file\"\nregexes = ['b']\n", "unknown regexTarget"},
		{"secret group", "[[rules]]\nid = \"a\"\nregex = '(a)'\nsecretGroup = 2\n", "secretGroup 2"},
		{"no regex", "[[rules]]\nid = \"a\"\n", "no regex and no path"},
		{"duplicate", "[[rules]]\nid = \"a\"\nregex = 'a'\n[[rules]]\nid = \"a\"\nregex = 'b'\n", "appears twice"},
		{"multiline minVersion", "minVersion = \"\"\"v8.25.0\n//go:generate echo x\"\"\"\n", "minVersion"},
		{"multiline id", "[[rules]]\nid = \"\"\"a\n//go:generate echo x\"\"\"\nregex = 'a'\n", "rule id"},
		{"multiline path rule id", "[[rules]]\nid = \"\"\"a\n//go:generate echo x\"\"\"\npath = 'x'\n", "rule id"},
		{"no id", "[[rules]]\nregex = 'a'\n", "rule id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := gen.Parse(pin, []byte(tc.file))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Parse error %v, want one containing %q", err, tc.want)
			}
		})
	}
}
