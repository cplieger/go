package gen_test

import (
	"bytes"
	"compress/gzip"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/secretscan/internal/gen"
)

func TestRulesGenIsGenerated(t *testing.T) {
	have, err := os.ReadFile("../../rules_gen.go")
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
	if !bytes.Equal(have, want) {
		t.Error("rules_gen.go differs from what the pinned file generates; regenerate it with go run ./refresh -release " + pin.Tag)
	}
	// Secret scanning on the public repository reads committed bytes and
	// honours no gitleaks:allow, so neither generated file may hold a string
	// a provider rule matches.
	for _, r := range tab.Rules {
		if strings.Contains(r.ID, "generic") {
			continue
		}
		re := regexp.MustCompile(r.Regex)
		for name, b := range map[string][]byte{"rules_gen.go": have, "pinned/gitleaks.toml.gz": gz} {
			if re.Match(b) {
				t.Errorf("%s holds a string rule %s matches", name, r.ID)
			}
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := gen.Parse(pin, []byte(tc.file))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Parse error %v, want one containing %q", err, tc.want)
			}
		})
	}
}
