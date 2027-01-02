package wiregen

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// refDoc is the table golden document, decoded.
func refDoc(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden/table/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func refEncode(t *testing.T, doc map[string]any) []byte {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func refHTML(doc []byte) (string, error) {
	p, err := buildReference(doc)
	if err != nil {
		return "", err
	}
	return renderHTML(p)
}

// refAt walks doc down keys, each a member name or, on an array, an index.
func refAt(doc map[string]any, keys ...string) map[string]any {
	var v any = doc
	for _, k := range keys {
		switch x := v.(type) {
		case map[string]any:
			v = x[k]
		case []any:
			for _, e := range x {
				if m, ok := e.(map[string]any); ok && (m["name"] == k || m["id"] == k) {
					v = m
				}
			}
		}
	}
	return v.(map[string]any)
}

func TestReferenceCompleteness(t *testing.T) {
	doc := refEncode(t, refDoc(t))
	page, err := refHTML(doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<meta name="document-digest" content="` + httpwire.DocumentDigest(doc) + `">`,
		`<h2 id="areaJobs">Area <code>jobs</code></h2>`,
		`<h3 id="opJobsStart"><code>POST /api/jobs</code> jobs.start</h3>`,
		`<h3 id="conceptClientAnswers">How the TypeScript client reads an answer</h3>`,
		`<h4>Rule 1</h4>`,
		`<h3 id="shapeEnvelopeArrFailure">Shape <code>Envelope.arr_failure</code></h3>`,
		`<a href="#shapeJobStart"><code>JobStart</code></a>`,
		`<a href="#conceptEnvelope">the error envelope</a>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if i := strings.Index(page, `<meta name="document-digest"`); i < 0 || i > 4096 {
		t.Errorf("the document-digest meta tag is at byte %d, past the 4 KiB httpwire reads", i)
	}

	jobs := []string{"paths", "/api/jobs", "post"}
	for _, tc := range []struct {
		name   string
		mutate func(doc map[string]any)
		want   string
	}{
		{"operation member", func(d map[string]any) { refAt(d, jobs...)["x-later"] = true }, `"x-later" at #/paths/~1api~1jobs/post`},
		{"root member", func(d map[string]any) { d["webhooks"] = map[string]any{} }, `"webhooks" at #`},
		{"schema keyword", func(d map[string]any) { refAt(d, "components", "schemas", "Job")["unevaluatedProperties"] = false }, `"unevaluatedProperties" at #/components/schemas/Job`},
		{"member keyword", func(d map[string]any) {
			refAt(d, "components", "schemas", "Job", "properties", "id")["deprecated"] = true
		}, `"deprecated" at #/components/schemas/Job/properties/id`},
		{"error code member", func(d map[string]any) {
			refAt(d, "x-error-codes", "bad_body")["retry"] = true
		}, `"retry" at #/x-error-codes/bad_body`},
		{"access class", func(d map[string]any) { refAt(d, append(jobs, "x-access")...)["class"] = "admin" }, `"admin" at #/paths/~1api~1jobs/post/x-access/class`},
		{"access recency", func(d map[string]any) { refAt(d, append(jobs, "x-access")...)["recent_auth"] = "sometimes" }, `"sometimes" at #/paths/~1api~1jobs/post/x-access/recent_auth`},
		{"idempotency scope", func(d map[string]any) {
			refAt(d, append(jobs, "x-idempotency")...)["scope"] = "credential,operation"
		}, `"scope" at #/paths/~1api~1jobs/post/x-idempotency`},
		{"idempotency concurrent", func(d map[string]any) {
			refAt(d, append(jobs, "x-idempotency")...)["concurrent"] = "joined"
		}, `"concurrent" at #/paths/~1api~1jobs/post/x-idempotency`},
		{"parameter member", func(d map[string]any) {
			refAt(d, append(jobs, "parameters", "Idempotency-Key")...)["examples"] = []any{}
		}, `"examples" at #/paths/~1api~1jobs/post/parameters/0`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := refDoc(t)
			tc.mutate(d)
			_, err := refHTML(refEncode(t, d))
			if want := "wiregen: the reference has no rendering for " + tc.want; err == nil || err.Error() != want {
				t.Fatalf("err = %v, want %s", err, want)
			}
		})
	}
}

// A code can have reasons of which the row lists none, or some.
func TestReferenceReasonsNotListed(t *testing.T) {
	d := refDoc(t)
	refAt(d, "paths", "/api/jobs", "post")["x-reasons"] = map[string]any{
		"forge_unreachable": map[string]any{"open": true},
		"job_refused":       map[string]any{"listed": []any{"busy", "late"}, "open": true},
	}
	page, err := refHTML(refEncode(t, d))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"<td><code>forge_unreachable</code></td><td>reasons not listed here</td>",
		"<td><code>job_refused</code></td><td><code>busy</code>, <code>late</code>, and reasons not listed here</td>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
}

func TestReferenceNamesEveryScopeThatOpensACall(t *testing.T) {
	d := refDoc(t)
	op := refAt(d, "paths", "/api/jobs", "post")
	refAt(op, "x-access")["or"] = []any{"edit", "admin"}
	op["security"] = []any{
		map[string]any{"key": []any{"operate"}},
		map[string]any{"key": []any{"edit"}},
		map[string]any{"key": []any{"admin"}},
		map[string]any{"session": []any{}},
		map[string]any{"session": []any{"edit"}},
	}
	page, err := refHTML(refEncode(t, d))
	if err != nil {
		t.Fatal(err)
	}
	const scopes = "with scope <code>operate</code> or <code>edit</code> or <code>admin</code>"
	for _, want := range []string{
		"an API key " + scopes,
		"<code>key</code> (HTTP bearer) " + scopes + " or <code>session</code> (cookie <code>fixture_session</code>) or <code>session</code> (cookie <code>fixture_session</code>) with scope <code>edit</code>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
}

func TestReferenceRecency(t *testing.T) {
	for form, want := range map[string]string{"step_up": ", after a recent step-up", "full_sign_in": ", after a recent full sign-in"} {
		t.Run(form, func(t *testing.T) {
			d := refDoc(t)
			refAt(d, "paths", "/api/jobs", "post", "x-access")["recent_auth"] = form
			page, err := refHTML(refEncode(t, d))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(page, want) {
				t.Errorf("the page lacks %q", want)
			}
		})
	}
}

func TestReferenceEscaping(t *testing.T) {
	d := refDoc(t)
	refAt(d, "paths", "/api/jobs", "post")["summary"] = "<script>alert(1)</script>"
	refAt(d, "x-error-codes", "bad_body")["remediation"] = `"><img src=x onerror=1>`
	refAt(d, "paths", "/api/users/register", "post", "parameters", "Account-Expect")["description"] = "<style>"
	refAt(d, "components", "schemas", "RangeUnit")["enum"] = []any{"a`|b", "javascript:x"}
	refAt(d, "info")["title"] = "</title><style>"
	page, err := refHTML(refEncode(t, d))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<p>&lt;script&gt;alert(1)&lt;/script&gt;</p>`,
		`<td>&#34;&gt;&lt;img src=x onerror=1&gt;</td>`,
		`<td>&lt;style&gt;</td>`,
		"<code>&#34;a`|b&#34;</code>",
		`<title>&lt;/title&gt;&lt;style&gt; 1.0</title>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if n := strings.Count(page, "<style"); n != 1 {
		t.Errorf("the page holds <style %d times, want once", n)
	}
	if strings.Contains(page, "<script") || strings.Contains(page, `href="javascript:`) {
		t.Error("the page holds a script or a javascript: link")
	}
	if m := regexp.MustCompile(`<[a-zA-Z][^>]*\son[a-z]+=`).FindString(page); m != "" {
		t.Errorf("the page holds an event handler attribute: %s", m)
	}

	for _, tc := range []struct{ name, desc, want string }{
		{"javascript link", "See [x](javascript:alert(1)).", "a link target that is not an https:// URL"},
		{"http link", "See [x](http://x.example).", "a link target that is not an https:// URL"},
		{"missing anchor", "See [the shape](#shapeNope).", "wiregen: row jobs.start Description, line 1 column 17: the link names #shapeNope, which the page does not hold; link to an anchor of the page, such as #conceptEnvelope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := refDoc(t)
			refAt(d, "paths", "/api/jobs", "post")["description"] = tc.desc
			_, err := refHTML(refEncode(t, d))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %s", err, tc.want)
			}
		})
	}

	d = refDoc(t)
	refAt(d, "paths", "/api/jobs", "post")["description"] = "Starts [a job](#shapeJob), see <https://x.example/a?b=1&c=2>."
	page, err = refHTML(refEncode(t, d))
	if err != nil {
		t.Fatal(err)
	}
	if want := `<p>Starts <a href="#shapeJob">a job</a>, see <a href="https://x.example/a?b=1&amp;c=2">https://x.example/a?b=1&amp;c=2</a>.</p>`; !strings.Contains(page, want) {
		t.Errorf("the page lacks %s", want)
	}
}

func TestReferenceTrustedTypes(t *testing.T) {
	banned := []string{"HTML", "HTMLAttr", "CSS", "URL", "JS", "JSStr", "Srcset", "HTMLEscaped"}
	for _, file := range []string{"reference.go", "reference_html.go"} {
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == "template" && slices.Contains(banned, sel.Sel.Name) {
					t.Errorf("%s uses template.%s, which skips html/template's escaping", file, sel.Sel.Name)
				}
			}
			return true
		})
	}
}

func TestReferenceTemplate(t *testing.T) {
	raw, err := os.ReadFile("reference_html.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if strings.Count(src, "<style") != 1 || strings.Count(src, "</style>") != 1 {
		t.Fatal("the template must hold exactly one <style> element")
	}
	_, rest, _ := strings.Cut(src, "<style>")
	css, _, _ := strings.Cut(rest, "</style>")
	for _, bad := range []string{"{{", "</", "<!--"} {
		if strings.Contains(css, bad) {
			t.Errorf("the stylesheet holds %q", bad)
		}
	}

	page, err := refHTML(refEncode(t, refDoc(t)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page, "<!-- [html-validate-disable-next no-style-tag] -->\n<style>") {
		t.Error("the page lacks html-validate's no-style-tag disable comment before <style>")
	}

	for _, tc := range []struct {
		title string
		ok    bool
	}{{strings.Repeat("T", 66), true}, {strings.Repeat("T", 67), false}, {strings.Repeat("\u00e9", 66), true}, {strings.Repeat("T", 65) + "\U0001F3AC", false}} {
		d := refDoc(t)
		refAt(d, "info")["title"] = tc.title
		_, err := refHTML(refEncode(t, d))
		want := `wiregen: OpenAPIInfo: the page title "` + tc.title + ` 1.0" is longer than 70 UTF-16 code units`
		switch {
		case tc.ok && err != nil:
			t.Errorf("title of %d runes: %v", len([]rune(tc.title)), err)
		case !tc.ok && (err == nil || err.Error() != want):
			t.Errorf("err = %v, want %s", err, want)
		}
	}

	for _, tc := range []struct {
		name   string
		mutate func(d map[string]any)
		want   string
	}{
		{"summary bidi", func(d map[string]any) { refAt(d, "paths", "/api/jobs", "post")["summary"] = "Starts\u200e a job" }, "wiregen: row jobs.start Summary, line 1 column 7: U+200E, a control, bidi or line-separator character; delete it"},
		{"remediation BOM", func(d map[string]any) {
			refAt(d, "x-error-codes", "bad_body")["remediation"] = "Fix\ufeff it."
		}, "wiregen: code bad_body Remediation, line 1 column 4: U+FEFF, a byte order mark; delete it"},
		{"enum value newline", func(d map[string]any) { refAt(d, "components", "schemas", "RangeUnit")["enum"] = []any{"a\u2028b"} }, "wiregen: the document at #/components/schemas/RangeUnit/enum/0, line 1 column 2: U+2028, a control, bidi or line-separator character; delete it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := refDoc(t)
			tc.mutate(d)
			_, err := refHTML(refEncode(t, d))
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %s", err, tc.want)
			}
		})
	}
}
