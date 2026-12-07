package secretscan

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	goldenFile = "testdata/golden.json"
	regen      = "re-record with go generate -run TestGolden ."
)

// extraCases cover the match order and the per-match checks; like the true
// cases they are assembled at test time.
func extraCases() map[string]string {
	pat := assemble([]part{lit("ghp_"), gen(36, "0-9A-Za-z")})
	lab := assemble([]part{lit("glpat-"), gen(20, "0-9A-Za-z")})
	return map[string]string{
		"order/specific-before-generic": `api_key = "` + pat + `"`,
		"order/file-order":              lab + " " + pat,
		"entropy/second-match":          "glpat-" + strings.Repeat("a", 20) + " " + lab,
		"inline-allow-ignored":          pat + " // gitleaks:allow",
	}
}

// cases returns every recorded case by name: true/<rule>, extra cases, and
// corpus/<file> for each false case in testdata/corpus.
func cases(t testing.TB) map[string]string {
	t.Helper()
	out := extraCases()
	for _, c := range trueCases {
		out["true/"+c.rule] = assemble(c.parts)
	}
	files, err := filepath.Glob("testdata/corpus/*.txt")
	if err != nil || len(files) == 0 {
		t.Fatalf("no corpus files: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out["corpus/"+strings.TrimSuffix(filepath.Base(f), ".txt")] = string(b)
	}
	return out
}

func readGolden(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile(goldenFile)
	if err != nil {
		t.Fatalf("read %s: %v; %s", goldenFile, err, regen)
	}
	var g map[string]string
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatalf("%s: %v", goldenFile, err)
	}
	return g
}

// TestGolden compares each case's answer with testdata/golden.json, where ""
// is no match. With UPDATE_GOLDEN=1 it records them instead, never under CI,
// so a stale file fails there rather than being rewritten.
func TestGolden(t *testing.T) {
	got := make(map[string]string)
	for name, s := range cases(t) {
		rule, ok := Match(s)
		if ok != (rule != "") {
			t.Errorf("%s: Match returned (%q, %v)", name, rule, ok)
		}
		got[name] = rule
	}
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if os.Getenv("CI") != "" {
			t.Fatal("UPDATE_GOLDEN is refused under CI")
		}
		b, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenFile, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want := readGolden(t)
	for _, name := range slices.Sorted(maps.Keys(got)) {
		w, ok := want[name]
		if !ok {
			t.Errorf("%s has no recorded answer; %s", name, regen)
			continue
		}
		if got[name] != w {
			t.Errorf("%s: Match answers %q, recorded %q; %s", name, got[name], w, regen)
		}
	}
	for name := range want {
		if _, ok := got[name]; !ok {
			t.Errorf("%s is recorded but is no longer a case; %s", name, regen)
		}
	}
}

func TestRecordedOrder(t *testing.T) {
	want := map[string]string{
		"order/specific-before-generic": "github-pat",
		"order/file-order":              "github-pat",
		"entropy/second-match":          "gitlab-pat",
		"inline-allow-ignored":          "github-pat",
	}
	g := readGolden(t)
	for name, rule := range want {
		if g[name] != rule {
			t.Errorf("%s is recorded as %q, want %q", name, g[name], rule)
		}
	}
	for name, rule := range g {
		if strings.HasPrefix(name, "corpus/") && rule != "" {
			t.Errorf("false case %s is recorded as %q", name, rule)
		}
	}
}

// TestTrueCasesComplete holds trueCases to one case per rule, each matched by
// its own rule whatever an earlier rule answers first.
func TestTrueCasesComplete(t *testing.T) {
	seen := make(map[string]bool)
	for _, c := range trueCases {
		if seen[c.rule] {
			t.Errorf("%s has two true cases", c.rule)
		}
		seen[c.rule] = true
	}
	tab := table()
	for i := range tab.rules {
		r := &tab.rules[i]
		if !seen[r.id] {
			t.Errorf("rule %s has no true case in cases_test.go", r.id)
			continue
		}
		delete(seen, r.id)
		i := slices.IndexFunc(trueCases, func(c trueCase) bool { return c.rule == r.id })
		s := assemble(trueCases[i].parts)
		if !r.runs(strings.ToLower(s)) || !tab.matches(r, s) {
			t.Errorf("true case for %s is not matched by its rule", r.id)
		}
	}
	for id := range seen {
		t.Errorf("true case for %s names no rule", id)
	}
}

func TestMaxInput(t *testing.T) {
	tok := assemble([]part{lit("ghp_"), gen(36, "0-9A-Za-z")})
	inside := strings.Repeat(" ", MaxInput-len(tok)) + tok
	if rule, ok := Match(inside); !ok || rule != "github-pat" {
		t.Errorf("a token ending at MaxInput: Match = (%q, %v), want github-pat", rule, ok)
	}
	if rule, ok := Match(strings.Repeat(" ", MaxInput) + tok); ok {
		t.Errorf("a token starting at MaxInput: Match = %q, want no match", rule)
	}
	if rule, ok := Match(" " + inside); ok {
		t.Errorf("a token cut by MaxInput: Match = %q, want no match", rule)
	}
}

func FuzzMatch(f *testing.F) {
	for _, s := range cases(f) {
		f.Add(s)
	}
	ids := make(map[string]bool, len(rules))
	for _, r := range rules {
		ids[r.id] = true
	}
	f.Fuzz(func(t *testing.T, s string) {
		rule, ok := Match(s)
		if ok != ids[rule] {
			t.Fatalf("Match returned (%q, %v)", rule, ok)
		}
		if len(s) > MaxInput {
			if head, _ := Match(s[:MaxInput]); head != rule {
				t.Fatalf("Match answers %q, and %q on the first MaxInput bytes", rule, head)
			}
		}
	})
}

type leak struct {
	RuleID string `json:"RuleID"`
}

// TestParity runs each case through the gitleaks CLI with the pinned rules,
// its inline allow marker and decoding off as Match has them, and checks
// that the first rule gitleaks names in match order is the recorded one, or
// that it names none for a false case. The refresh runs it with the release
// it proposes; without gitleaks on PATH the test is skipped.
func TestParity(t *testing.T) {
	bin, err := exec.LookPath("gitleaks")
	if err != nil {
		t.Skip("gitleaks is not on PATH")
	}
	config := pinnedConfig(t)
	want := readGolden(t)
	pos := make(map[string]int, len(rules))
	for i, r := range rules {
		pos[r.id] = i
	}
	rank := func(id string) int {
		if i, ok := pos[id]; ok {
			return i
		}
		return -1 // an id outside the table ranks first, so it fails the check
	}
	for name, s := range cases(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(t.Context(), bin, "stdin", "--config", config,
				"--ignore-gitleaks-allow", "--max-decode-depth=0", "--no-banner", "--log-level=error",
				"--exit-code=0", "--report-format=json", "--report-path=-")
			cmd.Stdin = strings.NewReader(s)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("gitleaks: %v: %s", err, stderr.Bytes())
			}
			var leaks []leak
			if err := json.Unmarshal(out, &leaks); err != nil {
				t.Fatalf("gitleaks report: %v", err)
			}
			var found []string
			first := ""
			for _, l := range leaks {
				found = append(found, l.RuleID)
				if first == "" || rank(l.RuleID) < rank(first) {
					first = l.RuleID
				}
			}
			if w := want[name]; first != w {
				t.Errorf("recorded %q, gitleaks found %q", w, found)
			}
		})
	}
}

// pinnedConfig writes the pinned gzipped config/gitleaks.toml out for the
// gitleaks CLI and returns its path.
func pinnedConfig(t *testing.T) string {
	t.Helper()
	f, err := os.Open("internal/gen/pinned/gitleaks.toml.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "gitleaks.toml")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
