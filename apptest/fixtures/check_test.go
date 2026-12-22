package fixtures_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cplieger/go/apptest/fixtures"
)

// policy is an upstream's rules as a client would pass them, with
// synthetic names throughout.
func policy() fixtures.Policy {
	return fixtures.Policy{
		Source:  regexp.MustCompile(`^Example upstream 1\.0\b`),
		Fields:  map[string]*regexp.Regexp{"ServerName": regexp.MustCompile(`^server-test$`)},
		Markers: []string{"X-Api-Key", "token="},
		Shapes: []fixtures.Shape{
			{
				Name:        "an unscrubbed id",
				Pattern:     regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`),
				Placeholder: regexp.MustCompile(`^00000000-0000-0000-0000-0000000000[0-9a-f]{2}$`),
				Cut:         regexp.MustCompile(`"traceId":"[0-9a-f-]+"`),
			},
			{Name: "a URL", Pattern: regexp.MustCompile(`https?://`)},
			{Name: "a 40-hex key", Pattern: regexp.MustCompile(`\b[0-9a-f]{40}\b`)},
		},
		Headers: []string{"Content-Type", "Server"},
	}
}

// rawID is an id in the shape the policy refuses.
const rawID = "12345678-90ab-cdef-1234-567890abcdef" // gitleaks:allow

func scanOne(t *testing.T, file []byte) []fixtures.Finding {
	t.Helper()
	got, err := fixtures.Scan(fstest.MapFS{"a.json": {Data: file}}, policy())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	return got
}

// at is the offset of sub in body, the place a finding in it names.
func at(body, sub string) string {
	return "body byte " + strconv.Itoa(strings.Index(body, sub))
}

func TestCheckRefusesEachCredentialShape(t *testing.T) {
	jsonType := map[string][]string{"Content-Type": {"application/json"}}
	idBody := `{"Id":"` + rawID + `"}`
	textBody := `{"note":"send x-api-key here"}`
	mixedBody := `{"note":"send X-API-KEY here"}`
	binary := "\xff\xfe token=synthetic"
	urlBody := `{"url":"https://example.invalid"}`
	escapedURL := `{"url":"https:\/\/example.invalid\/x"}`
	escapedHex := `{"value":"0123456789abcdef\u00300123456789abcdef0123456"}`
	escapedName := `{"X\u002dApi-Key":"synthetic"}`
	escapeFirst := `{"note":"a\/b https://example.invalid"}`
	tests := []struct {
		name string
		file []byte
		want []fixtures.Finding
	}{
		{
			"a marker in the source",
			fileWith(t, "source", "Example upstream 1.0 token=synthetic"),
			[]fixtures.Finding{{"a.json", "source", "marker token="}},
		},
		{
			"a marker in the request",
			fileWith(t, "request", "GET /x?token=synthetic"),
			[]fixtures.Finding{{"a.json", "request", "marker token="}},
		},
		{
			"a marker as a header name",
			answerFile(t, map[string][]string{"Content-Type": {"text/plain"}, "X-Api-Key": {"synthetic"}}, nil),
			[]fixtures.Finding{{"a.json", "header 2", "a header outside the allowlist"}, {"a.json", "header 2", "marker X-Api-Key"}},
		},
		{
			"a marker in a header value",
			answerFile(t, map[string][]string{"Content-Type": {"text/plain"}, "Server": {"proxy token=synthetic"}}, nil),
			[]fixtures.Finding{{"a.json", "header 2", "marker token="}},
		},
		{
			"a marker in a text body",
			answerFile(t, jsonType, textBody),
			[]fixtures.Finding{{"a.json", at(textBody, "x-api-key"), "marker X-Api-Key"}},
		},
		{
			"a marker in mixed case",
			answerFile(t, jsonType, mixedBody),
			[]fixtures.Finding{{"a.json", at(mixedBody, "X-API-KEY"), "marker X-Api-Key"}},
		},
		{
			"a marker in a base64 body",
			answerFile(t, nil, map[string]string{"base64": base64.StdEncoding.EncodeToString([]byte(binary))}),
			[]fixtures.Finding{{"a.json", at(binary, "token="), "marker token="}},
		},
		{
			"a shape match that is no placeholder",
			answerFile(t, jsonType, idBody),
			[]fixtures.Finding{{"a.json", at(idBody, rawID), "an unscrubbed id"}},
		},
		{
			"a shape with no placeholder and no cut",
			answerFile(t, jsonType, urlBody),
			[]fixtures.Finding{{"a.json", at(urlBody, "https"), "a URL"}},
		},
		{
			"a URL behind escaped slashes",
			answerFile(t, jsonType, escapedURL),
			[]fixtures.Finding{{"a.json", at(escapedURL, "https"), "a URL"}},
		},
		{
			"a hex key holding an escaped digit",
			answerFile(t, jsonType, escapedHex),
			[]fixtures.Finding{{"a.json", at(escapedHex, "0123"), "a 40-hex key"}},
		},
		{
			"a marker escaped in a member name",
			answerFile(t, jsonType, escapedName),
			[]fixtures.Finding{{"a.json", at(escapedName, "X"), "marker X-Api-Key"}},
		},
		{
			"an unescaped credential after an escape, found once",
			answerFile(t, jsonType, escapeFirst),
			[]fixtures.Finding{{"a.json", at(escapeFirst, "https"), "a URL"}},
		},
		{
			"a field holding another string",
			answerFile(t, jsonType, `{"ServerName":"real-host"}`),
			[]fixtures.Finding{{"a.json", "body byte 14", "field ServerName is not its placeholder"}},
		},
		{
			"a field holding a number",
			answerFile(t, jsonType, `{"ServerName": 7}`),
			[]fixtures.Finding{{"a.json", "body byte 15", "field ServerName is not its placeholder"}},
		},
		{
			"a field holding null, nested",
			answerFile(t, jsonType, `{"a":[{"ServerName":null}]}`),
			[]fixtures.Finding{{"a.json", "body byte 20", "field ServerName is not its placeholder"}},
		},
		{
			"a header outside the allowlist",
			answerFile(t, map[string][]string{"Content-Type": {"text/plain"}, "X-Note": {"a"}}, nil),
			[]fixtures.Finding{{"a.json", "header 2", "a header outside the allowlist"}},
		},
		{
			"a source the policy does not name",
			fileWith(t, "source", "Other upstream 2.0"),
			[]fixtures.Finding{{"a.json", "source", "source does not match the policy"}},
		},
		{
			"a JSON-typed body that is not JSON",
			answerFile(t, map[string][]string{"Content-Type": {"application/problem+json"}}, "<html>"),
			[]fixtures.Finding{{"a.json", "body", "body is not the JSON its Content-Type names"}},
		},
		{
			"a file that is not an answer",
			[]byte(`{"read": "2026-12-08"}`),
			[]fixtures.Finding{{"a.json", "file", "not an answer: source is required"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := scanOne(t, tt.file); !slices.Equal(got, tt.want) {
				t.Errorf("findings = %v, want %v", got, tt.want)
			}
		})
	}
	t.Run("a zero-width shape match at the end of a JSON body", func(t *testing.T) {
		fsys := fstest.MapFS{"a.json": {Data: answerFile(t, jsonType, "true")}}
		got, err := fixtures.Scan(fsys, fixtures.Policy{Shapes: []fixtures.Shape{{Name: "a word end", Pattern: regexp.MustCompile(`\b\z`)}}})
		if err != nil {
			t.Fatalf("Scan: %v", err)
		}
		var body []fixtures.Finding
		for _, f := range got {
			if strings.HasPrefix(f.Where, "body") {
				body = append(body, f)
			}
		}
		if want := []fixtures.Finding{{"a.json", "body byte 4", "a word end"}}; !slices.Equal(body, want) {
			t.Errorf("body findings = %v, want %v", body, want)
		}
	})
	t.Run("a URL in JSON held in a string, by its escaped form", func(t *testing.T) {
		body := `{"data":"{\"u\":\"https:\\/\\/example.invalid\\/x\"}"}`
		fsys := fstest.MapFS{"a.json": {Data: answerFile(t, jsonType, body)}}
		got, err := fixtures.Scan(fsys, fixtures.Policy{Shapes: []fixtures.Shape{{Name: "an escaped URL", Pattern: regexp.MustCompile(`https?:\\/\\/`)}}})
		if err != nil {
			t.Fatalf("Scan: %v", err)
		}
		if want := []fixtures.Finding{{"a.json", at(body, "https"), "an escaped URL"}}; !slices.Equal(got, want) {
			t.Errorf("findings = %v, want %v", got, want)
		}
	})
	t.Run("a marker holding an escaped character above U+FFFF", func(t *testing.T) {
		body := `{"note":"send \ud83d\udd11key here"}`
		fsys := fstest.MapFS{"a.json": {Data: answerFile(t, jsonType, body)}}
		got, err := fixtures.Scan(fsys, fixtures.Policy{Markers: []string{"\U0001F511key"}})
		if err != nil {
			t.Fatalf("Scan: %v", err)
		}
		if want := []fixtures.Finding{{"a.json", at(body, `\ud83d`), "marker \U0001F511key"}}; !slices.Equal(got, want) {
			t.Errorf("findings = %v, want %v", got, want)
		}
	})
}

func TestCheckAdmitsDeclaredPlaceholders(t *testing.T) {
	jsonType := map[string][]string{"Content-Type": {"application/json"}}
	tests := []struct {
		name string
		file []byte
	}{
		{"a shape match that is a placeholder", answerFile(t, jsonType, `{"Id":"00000000-0000-0000-0000-00000000002a"}`)},
		{"a field holding its placeholder", answerFile(t, jsonType, `{"a":{"ServerName":"server-test"}}`)},
		{"a shape match inside cut text", answerFile(t, jsonType, `{"traceId":"`+rawID+`"}`)},
		{"an allowlisted header in another case", answerFile(t, map[string][]string{"content-type": {"text/plain"}, "SERVER": {"x"}}, nil)},
		{"a field name only in a string", answerFile(t, jsonType, `{"note":"ServerName"}`)},
		{"an empty body typed JSON", []byte(withStatus("204", `"headers": {"Content-Type": ["application/json"]}`))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := scanOne(t, tt.file); len(got) != 0 {
				t.Errorf("findings = %v, want none", got)
			}
		})
	}
	t.Run("any header when the policy lists none", func(t *testing.T) {
		p := policy()
		p.Headers = nil
		fsys := fstest.MapFS{"a.json": {Data: answerFile(t, map[string][]string{"X-Note": {"a"}}, nil)}}
		got, err := fixtures.Scan(fsys, p)
		if err != nil {
			t.Fatalf("Scan: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("findings = %v, want none", got)
		}
	})
}

func TestFindingsCarryNoFixtureBytes(t *testing.T) {
	jsonType := map[string][]string{"Content-Type": {"application/json"}}
	files := map[string][]byte{
		"a header name":          answerFile(t, map[string][]string{"Content-Type": {"text/plain"}, "Synthetic-Secret-Value": {"a"}}, nil),
		"a marker in mixed case": answerFile(t, jsonType, `{"note":"TOKEN=synthetic-secret-value"}`),
		"a shape match":          answerFile(t, jsonType, `{"Id":"`+rawID+`"}`),
		"a field value":          answerFile(t, jsonType, `{"ServerName":"synthetic-secret-value"}`),
		"not an answer":          []byte(`{"synthetic-secret-value": 1}`),
		"a source":               fileWith(t, "source", "synthetic-secret-value"),
	}
	planted := regexp.MustCompile(`(?i:synthetic|secret)|TOKEN=|` + rawID)
	for name, file := range files {
		t.Run(name, func(t *testing.T) {
			got := scanOne(t, file)
			if len(got) == 0 {
				t.Fatal("no finding")
			}
			for _, f := range got {
				if loc := planted.FindStringIndex(f.String()); loc != nil {
					t.Errorf("finding %q carries fixture text at %d", f, loc[0])
				}
			}
		})
	}
}

func TestCheckReportsEachFindingAsATestError(t *testing.T) {
	fsys := fstest.MapFS{
		"b.json":     {Data: fileWith(t, "request", "GET /x?token=synthetic")},
		"a/one.json": {Data: []byte("not json")},
		"c.json":     {Data: answerFile(t, nil, nil)},
	}
	r := run(t, func(tb testing.TB) { fixtures.Check(tb, fsys, policy()) })
	want := []string{
		"fixtures: a/one.json: file: not an answer: not JSON at byte 2",
		"fixtures: b.json: request: marker token=",
	}
	if r.fatal != "" || !slices.Equal(r.errors, want) {
		t.Errorf("fatal %q, errors %q; want no fatal and %q", r.fatal, r.errors, want)
	}
}

func TestCheckFailsOnAnEmptyTreeAndAnInvalidPolicy(t *testing.T) {
	tree := fstest.MapFS{"a.json": {Data: answerFile(t, nil, nil)}}
	shape := func(s fixtures.Shape) fixtures.Policy { return fixtures.Policy{Shapes: []fixtures.Shape{s}} }
	pattern := regexp.MustCompile(`[0-9a-f]{32}`)
	tests := []struct {
		name string
		fsys fstest.MapFS
		p    fixtures.Policy
	}{
		{"an empty tree", fstest.MapFS{}, policy()},
		{"a tree of directories only", fstest.MapFS{"sub": {Mode: os.ModeDir}}, policy()},
		{"no marker and no shape", tree, fixtures.Policy{Headers: []string{"Content-Type"}}},
		{"an empty marker", tree, fixtures.Policy{Markers: []string{"token=", ""}}},
		{"a marker that is not UTF-8", tree, fixtures.Policy{Markers: []string{"token\xff"}}},
		{"a shape with no pattern", tree, shape(fixtures.Shape{Name: "a key"})},
		{"a shape with no name", tree, shape(fixtures.Shape{Pattern: pattern})},
		{"a shape matching the empty string", tree, shape(fixtures.Shape{Name: "a key", Pattern: regexp.MustCompile(`[0-9a-f]*`)})},
		{"a field with no form", tree, fixtures.Policy{Markers: []string{"token="}, Fields: map[string]*regexp.Regexp{"Name": nil}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := run(t, func(tb testing.TB) { fixtures.Check(tb, tt.fsys, tt.p) })
			if r.fatal == "" {
				t.Errorf("Check passed %s", tt.name)
			}
		})
	}
}

func TestScanNamesPathsRelativeToTheRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a", "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a", "b", "x.json"), fileWith(t, "request", "token=synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("b/x.json", filepath.Join(root, "a", "link.json")); err != nil {
		t.Fatal(err)
	}
	got, err := fixtures.Scan(os.DirFS(root), policy())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	want := []fixtures.Finding{
		{"a/b/x.json", "request", "marker token="},
		{"a/link.json", "file", "not a regular file"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("findings = %v, want %v", got, want)
	}
	_, err = fixtures.Scan(os.DirFS(filepath.Join(root, "gone")), policy())
	if want := "the root cannot be read: file does not exist"; err == nil || err.Error() != want || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Scan of a missing root = %v, want %q that is fs.ErrNotExist", err, want)
	}
	fsys := absFS{MapFS: fstest.MapFS{"a/ok.json": {Data: answerFile(t, nil, nil)}, "a/broken.json": {}}, fail: "a/broken.json"}
	_, err = fixtures.Scan(fsys, policy())
	if want := "file 1 cannot be read: permission denied"; err == nil || err.Error() != want || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("Scan of an unreadable file = %v, want %q that is fs.ErrPermission", err, want)
	}
}

// fileWith is answerFile with one top-level member replaced.
func fileWith(t *testing.T, member, value string) []byte {
	t.Helper()
	b := string(answerFile(t, nil, nil))
	old := map[string]string{
		"source":  `"source":"Example upstream 1.0"`,
		"request": `"request":"GET /System/Info with a test API key"`,
	}[member]
	repl, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return []byte(strings.Replace(b, old, `"`+member+`":`+string(repl), 1))
}
