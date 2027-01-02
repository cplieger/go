package wiregen

import (
	"encoding/json"
	"html"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

func refMD(doc []byte) (string, error) {
	p, err := buildReference(doc)
	if err != nil {
		return "", err
	}
	return renderMarkdown(p)
}

func TestReferenceMarkdownEscaping(t *testing.T) {
	d := refDoc(t)
	jobs := []string{"paths", "/api/jobs", "post"}
	refAt(d, jobs...)["summary"] = "<script>alert(1)</script>"
	refAt(d, jobs...)["description"] = "Starts a job, see <https://x.example/a?b=1&c=2>.\n\n```sh\necho ```` x\n```"
	refAt(d, "x-error-codes", "bad_body")["remediation"] = `"><img src=x onerror=1> See https://x.example, www.example.com or admin@example.com; a|b.`
	refAt(d, append(jobs, "parameters", "Idempotency-Key", "schema")...)["pattern"] = "a|b"
	refAt(d, "paths", "/api/users/register", "post", "parameters", "Account-Expect")["description"] = "<style>"
	refAt(d, "components", "schemas", "RangeUnit")["enum"] = []any{"a`|b", "javascript:x"}
	refAt(d, "info")["title"] = "</title><style>"
	refAt(d, "info")["description"] = "1. one\n2. two\n   \\- not a list\n\n**Strong** text $5 and $6, \\[x\\]: y."
	refAt(d, "tags", "jobs")["description"] = "Jobs run work.\n\n# Paging {#x}\n\nPages."
	md, err := refMD(refEncode(t, d))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"# \\</title\\>\\<style\\> 1.0\n",
		"\n\\<script\\>alert(1)\\</script\\>\n",
		"\nStarts a job, see <https://x.example/a?b=1&c=2>.\n",
		"\n`````sh\necho ```` x\n`````\n",
		` | "\>\<img src=x onerror=1\> See https\://x.example, www\.example.com or admin\@example.com; a\|b. |` + "\n",
		"; pattern `\"a\\|b\"` |",
		" | \\<style\\> |\n",
		"\nType\\: one of ``\"a`|b\"``, `\"javascript:x\"`\n",
		"\n1. one\n2. two\n   \\- not a list\n",
		"\n**Strong** text \\$5 and \\$6, \\[x\\]\\: y.\n",
		"\n### Paging \\{\\#x\\}\n",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if raw := scanMD(md).raw; len(raw) > 0 {
		t.Errorf("the page holds raw HTML: %q", raw)
	}
	if strings.Contains(md, "\n\n\n") || !strings.HasSuffix(md, "\n") || strings.HasSuffix(md, "\n\n") {
		t.Error("the page repeats a blank line or does not end in one newline")
	}
	if m := regexp.MustCompile(`(?m)[ \t]+$`).FindString(md); m != "" {
		t.Errorf("a line ends in white space: %q", m)
	}

	for _, tc := range []struct{ in, want string }{
		{"- x", `\- x`},
		{"+ x", `\+ x`},
		{"= x", `\= x`},
		{"12. x", `12\. x`},
		{"3) x", `3\) x`},
		{"1.5 rows", `1\.5 rows`},
		{"x - y", "x - y"},
		{"wwwx.y and awww.b", "wwwx.y and awww.b"},
		{"(www.x)", `(www\.x)`},
	} {
		w := &mdWriter{bol: true}
		w.text(tc.in, mdFlow)
		if got := w.b.String(); got != tc.want {
			t.Errorf("text(%q) at a line's start = %q, want %q", tc.in, got, tc.want)
		}
	}
	for _, tc := range []struct {
		in   string
		cell bool
		want string
	}{
		{"x", false, "`x`"},
		{"a`b", false, "``a`b``"},
		{"`a", false, "`` `a ``"},
		{" a ", false, "`  a  `"},
		{"   ", false, "`   `"},
		{"a|b", true, "`a\\|b`"},
		{"a|b", false, "`a|b`"},
		{"a\nb", false, "`a b`"},
	} {
		if got := codeSpan(tc.in, tc.cell); got != tc.want {
			t.Errorf("codeSpan(%q, %v) = %q, want %q", tc.in, tc.cell, got, tc.want)
		}
	}
}

func TestReferenceSlugs(t *testing.T) {
	raw, err := os.ReadFile("testdata/reference/lychee-slugs.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Kebab []struct{ Heading, ID string }
		Pages []struct{ Headings, IDs []string }
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, v := range vectors.Kebab {
		if got := slug(v.Heading); got != v.ID {
			t.Errorf("slug(%q) = %q, want %q", v.Heading, got, v.ID)
		}
	}
	prose := func(texts ...string) []pageHeading {
		hs := make([]pageHeading, 0, len(texts))
		for i, s := range texts {
			hs = append(hs, pageHeading{text: s, who: "field " + strconv.Itoa(i)})
		}
		return hs
	}
	for _, v := range vectors.Pages {
		ids, err := slugHeadings(prose(v.Headings...))
		if err != nil || !slices.Equal(ids, v.IDs) {
			t.Errorf("slugHeadings(%q) = %q, %v, want %q", v.Headings, ids, err, v.IDs)
		}
	}
	for _, tc := range []struct {
		name string
		in   []string
		want []string
	}{
		{"composed", []string{"Caf\u00e9"}, []string{"caf\u00e9"}},
		{"repeats", []string{"Examples", "Other", "Examples"}, []string{"examples", "other", "examples-1"}},
		{"suffix of no heading", []string{"Step-2", "Step 1"}, []string{"step-2", "step-1"}},
		{"heading attribute braces", []string{"Paging {#x}"}, []string{"paging-x"}},
		{"lone capital sigma", []string{"\u03a3"}, []string{"\u03c3"}},
		{"initial capital sigma", []string{"\u03a3X"}, []string{"\u03c3x"}},
		{"medial capital sigma", []string{"A\u03a3B"}, []string{"a\u03c3b"}},
	} {
		ids, err := slugHeadings(prose(tc.in...))
		if err != nil || !slices.Equal(ids, tc.want) {
			t.Errorf("%s: slugHeadings(%q) = %q, %v, want %q", tc.name, tc.in, ids, err, tc.want)
		}
	}
	for _, tc := range []struct {
		name string
		in   []pageHeading
		want string
	}{
		{"counter suffix", prose("foo", "foo-1", "foo"), `wiregen: the heading "foo-1" of field 1 gives the anchor foo-1, which lychee and GitHub give a repeat of the heading "foo" of field 0; rename it`},
		{"combining mark", prose("Cafe\u0301"), `wiregen: the heading "Cafe` + "\u0301" + `" of field 0 gives an anchor that differs on GitHub at rune U+0301; write the composed form`},
		{"no-break space", prose("a\u00a0b"), `wiregen: the heading "a\u00a0b" of field 0 gives an anchor that differs on GitHub at rune U+00A0; drop the rune`},
		{"connector", prose("a\u203fb"), `wiregen: the heading "a‿b" of field 0 gives an anchor that differs on GitHub at rune U+203F; drop the rune`},
		{"circled letter", prose("\u24b6"), `wiregen: the heading "Ⓐ" of field 0 gives an anchor that differs on GitHub at rune U+24B6; drop the rune`},
		{"dotted capital I", prose("\u0130"), `wiregen: the heading "İ" of field 0 gives an anchor that differs on GitHub at rune U+0130; write the letter in lower case`},
		{"final capital sigma", prose("X\u03a3"), `wiregen: the heading "XΣ" of field 0 gives an anchor that differs on GitHub at rune U+03A3; write the letter in lower case`},
		{"final capital sigma before a stop", prose("A\u03a3."), `wiregen: the heading "AΣ." of field 0 gives an anchor that differs on GitHub at rune U+03A3; write the letter in lower case`},
		{"generated twice", []pageHeading{{text: "Shapes"}, {text: "shapes"}}, `wiregen: the generated heading "shapes" gives the anchor shapes, which the generated heading "Shapes" also gives; rename it`},
		{"prose on generated", []pageHeading{{text: "Shapes"}, {text: "Shapes", who: "field 1"}}, `wiregen: the heading "Shapes" of field 1 gives the anchor shapes, which the generated heading "Shapes" also gives; rename it`},
		{"generated after prose", []pageHeading{{text: "Overview", who: "field 0"}, {text: "Overview"}}, `wiregen: the heading "Overview" of field 0 gives the anchor overview, which the generated heading "Overview" also gives; rename it`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := slugHeadings(tc.in)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v\nwant %s", err, tc.want)
			}
		})
	}

	d := refDoc(t)
	refAt(d, "tags", "jobs")["description"] = "Jobs.\n\n# Examples\n\nOne."
	refAt(d, "tags", "notes")["description"] = "Notes.\n\n# Examples\n\nTwo."
	md, err := refMD(refEncode(t, d))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(md, "\n### Examples\n"); n != 2 {
		t.Errorf("the page holds %d area headings Examples, want 2", n)
	}
	d = refDoc(t)
	refAt(d, "info")["description"] = "# Area jobs\n\nText."
	_, err = refMD(refEncode(t, d))
	if want := `wiregen: the heading "Area jobs" of OpenAPIInfo Description gives the anchor area-jobs, which the generated heading "Area jobs" also gives; rename it`; err == nil || err.Error() != want {
		t.Errorf("err = %v\nwant %s", err, want)
	}
}

// mdRead is what a reader sees of a Markdown page: headings, code span and
// block contents, link targets and words, and any unescaped < that opens no
// autolink.
type mdRead struct {
	headings []string
	codes    []string
	links    []string
	raw      []string
	text     strings.Builder
}

var (
	mdFenceRe     = regexp.MustCompile("^(`{3,})[a-z0-9-]*$")
	mdTableSep    = regexp.MustCompile(`^\|( --- \|)+$`)
	mdHeadingLine = regexp.MustCompile(`^(#{1,6}) (.*)$`)
	mdItemMarker  = regexp.MustCompile(`^ *(- |\d+\. )`)
)

func scanMD(md string) *mdRead {
	s := &mdRead{}
	fence := ""
	var block []string
	for line := range strings.SplitSeq(md, "\n") {
		if m := mdFenceRe.FindStringSubmatch(line); m != nil && (fence == "" || line == fence) {
			if fence == "" {
				fence, block = m[1], nil
			} else {
				fence = ""
				s.codes = append(s.codes, strings.Join(block, "\n"))
				s.text.WriteString(strings.Join(block, "\n") + "\n")
			}
			continue
		}
		switch {
		case fence != "":
			block = append(block, line)
		case mdTableSep.MatchString(line):
		case mdHeadingLine.MatchString(line):
			m := mdHeadingLine.FindStringSubmatch(line)
			start := s.text.Len()
			s.inline(m[2], false)
			s.headings = append(s.headings, m[1]+" "+s.text.String()[start:])
		default:
			s.inline(mdItemMarker.ReplaceAllString(line, ""), strings.HasPrefix(line, "|"))
		}
		s.text.WriteByte('\n')
	}
	return s
}

func (s *mdRead) inline(line string, cell bool) {
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case c == '\\' && i+1 < len(line) && isASCIIPunct(line[i+1]):
			i++
			s.text.WriteByte(line[i])
		case c == '`':
			n := len(line[i:]) - len(strings.TrimLeft(line[i:], "`"))
			fence := line[i : i+n]
			end := strings.Index(line[i+n:], fence)
			content := line[i+n : i+n+end]
			if cell {
				content = strings.ReplaceAll(content, `\|`, "|")
			}
			if len(content) > 1 && content[0] == ' ' && content[len(content)-1] == ' ' && strings.Trim(content, " ") != "" {
				content = content[1 : len(content)-1]
			}
			s.codes = append(s.codes, content)
			s.text.WriteString(content)
			i += 2*n + end - 1
		case c == '*' || c == '_' || c == '[':
		case c == ']' && strings.HasPrefix(line[i:], "]("):
			end := strings.IndexByte(line[i:], ')')
			s.links = append(s.links, line[i+2:i+end])
			i += end
		case c == '<' && strings.HasPrefix(line[i:], "<https://"):
			end := strings.IndexByte(line[i:], '>')
			s.links = append(s.links, line[i+1:i+end])
			s.text.WriteString(line[i+1 : i+end])
			i += end
		case c == '<':
			s.raw = append(s.raw, line[i:min(len(line), i+16)])
			s.text.WriteByte(c)
		case c == '|' && cell:
			s.text.WriteByte(' ')
		default:
			s.text.WriteByte(c)
		}
	}
}

var (
	htmlHeading = regexp.MustCompile(`(?s)<h([1-6])(?: id="([^"]*)")?>(.*?)</h[1-6]>`)
	htmlCode    = regexp.MustCompile(`(?s)<code>(.*?)</code>`)
	htmlHref    = regexp.MustCompile(`href="([^"]*)"`)
	htmlTag     = regexp.MustCompile(`<[^>]*>`)
)

func words(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

func TestReferenceParity(t *testing.T) {
	doc := refEncode(t, refDoc(t))
	page, err := refHTML(doc)
	if err != nil {
		t.Fatal(err)
	}
	md, err := refMD(doc)
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(page, "<body>")
	body = regexp.MustCompile(`<a class="skip"[^>]*>[^<]*</a>`).ReplaceAllString(body, "")
	s := scanMD(md)

	var htmlHeadings, mdIDs []string
	ids := map[string]string{}
	var hs []pageHeading
	for _, h := range s.headings {
		level, text, _ := strings.Cut(h, " ")
		hs = append(hs, pageHeading{text: text, who: level})
	}
	slugs, err := slugHeadings(hs)
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range htmlHeading.FindAllStringSubmatch(body, -1) {
		level, _ := strconv.Atoi(m[1])
		htmlHeadings = append(htmlHeadings, strings.Repeat("#", level)+" "+html.UnescapeString(htmlTag.ReplaceAllString(m[3], "")))
		anchor := m[2]
		if level == 1 {
			anchor = "top"
		}
		if anchor != "" && i < len(slugs) {
			ids[anchor] = slugs[i]
		}
	}
	mdIDs = append(mdIDs, slugs...)
	if !slices.Equal(htmlHeadings, s.headings) {
		t.Fatalf("headings differ\nhtml %q\n  md %q", htmlHeadings, s.headings)
	}

	var htmlLinks []string
	for _, m := range htmlHref.FindAllStringSubmatch(body, -1) {
		href := html.UnescapeString(m[1])
		if anchor, ok := strings.CutPrefix(href, "#"); ok {
			if ids[anchor] == "" {
				t.Errorf("the HTML links to #%s, which no heading holds", anchor)
			}
			href = "#" + ids[anchor]
		}
		htmlLinks = append(htmlLinks, href)
	}
	if !slices.Equal(htmlLinks, s.links) {
		t.Errorf("links differ\nhtml %q\n  md %q", htmlLinks, s.links)
	}
	for _, l := range s.links {
		if id, ok := strings.CutPrefix(l, "#"); ok && !slices.Contains(mdIDs, id) {
			t.Errorf("the Markdown links to %s, which no heading's slug is", l)
		}
	}

	var htmlCodes []string
	for _, m := range htmlCode.FindAllStringSubmatch(body, -1) {
		htmlCodes = append(htmlCodes, html.UnescapeString(m[1]))
	}
	if !slices.Equal(htmlCodes, s.codes) {
		t.Errorf("code runs differ\nhtml %q\n  md %q", htmlCodes, s.codes)
	}
	if hw, mw := words(html.UnescapeString(htmlTag.ReplaceAllString(body, " "))), words(s.text.String()); !slices.Equal(hw, mw) {
		for i := range min(len(hw), len(mw)) {
			if hw[i] != mw[i] {
				t.Fatalf("text runs differ at word %d: html %q, md %q", i, hw[max(0, i-8):min(len(hw), i+8)], mw[max(0, i-8):min(len(mw), i+8)])
			}
		}
		t.Fatalf("text runs differ in length: html %d words, md %d", len(hw), len(mw))
	}
	if len(s.headings) < 10 || len(s.codes) < 50 || len(s.links) < 20 {
		t.Errorf("the page is too thin to compare: %d headings, %d codes, %d links", len(s.headings), len(s.codes), len(s.links))
	}
}

// The contents list has one line for each call, in the order of the calls
// below it: the call's heading as a link to it, then its summary.
func TestReferenceIndex(t *testing.T) {
	d := refDoc(t)
	calls := 0
	for _, methods := range d["paths"].(map[string]any) {
		calls += len(methods.(map[string]any))
	}
	doc := refEncode(t, d)
	page, err := refHTML(doc)
	if err != nil {
		t.Fatal(err)
	}
	md, err := refMD(doc)
	if err != nil {
		t.Fatal(err)
	}
	htmlLine := regexp.MustCompile(`(?m)^<li><a href="#(op[^"]+)">(<code>.+</code> .+)</a> - (.+)</li>$`)
	htmlCall := regexp.MustCompile(`(?m)^<h3 id="(op[^"]+)">(<code>.+</code> .+)</h3>\n<p>(.+)</p>$`)
	if got, want := rowsOf(htmlLine, page), rowsOf(htmlCall, page); len(got) != calls || !slices.Equal(got, want) {
		t.Errorf("the HTML index of %d calls is\n%s\nwant\n%s", calls, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	mdLine := regexp.MustCompile("(?m)^  - \\[(`[A-Z]+ .+` .+)\\]\\(#[^)]+\\) - (.+)$")
	mdCall := regexp.MustCompile("(?m)^### (`[A-Z]+ .+` .+)\n\n(.+)$")
	if got, want := rowsOf(mdLine, md), rowsOf(mdCall, md); len(got) != calls || !slices.Equal(got, want) {
		t.Errorf("the Markdown index of %d calls is\n%s\nwant\n%s", calls, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// rowsOf is each match of re in s, its groups joined.
func rowsOf(re *regexp.Regexp, s string) []string {
	var out []string
	for _, m := range re.FindAllStringSubmatch(s, -1) {
		out = append(out, strings.Join(m[1:], " | "))
	}
	return out
}

// What calls have in common stands once, and no call loses a header or a code by it: its own
// part and the common one name together what the document has for it.
func TestReferenceSaysOnceWhatCallsHaveInCommon(t *testing.T) {
	d := refDoc(t)
	// Two calls take a header in another way than the others, and one in a third way.
	for _, path := range []string{"/api/auth/sso", "/api/events"} {
		refAt(d, "paths", path, "get", "parameters", "Client-Version")["description"] = "The version, as two calls want it."
	}
	refAt(d, "paths", "/api/jobs", "post", "parameters", "Client-Version")["description"] = "The version, as one call wants it."
	md, err := refMD(refEncode(t, d))
	if err != nil {
		t.Fatal(err)
	}
	for _, once := range []string{"| The account the request was built for", "| The version, as two calls want it.", "| The version, as one call wants it."} {
		if n := strings.Count(md, once); n != 1 {
			t.Errorf("the page says %q %d times", once, n)
		}
	}
	part := func(from, to string) string {
		_, rest, ok := strings.Cut(md, "\n"+from)
		if !ok {
			t.Fatalf("the page has no part %q", from)
		}
		if i := strings.Index(rest, "\n"+to); i >= 0 {
			rest = rest[:i]
		}
		return rest
	}
	common := part("## In common\n", "## ")
	codeLink := regexp.MustCompile("\\[`([a-z0-9_]+)`\\]\\(#errors\\)")
	shared := codeLink.FindAllStringSubmatch(common, -1)
	for path, methods := range d["paths"].(map[string]any) {
		for method, v := range methods.(map[string]any) {
			op := v.(map[string]any)
			head := "### `" + strings.ToUpper(method) + " " + path + "`"
			own := part(head, "##")
			for _, p := range list(op, "parameters") {
				name := "`" + p.(map[string]any)["name"].(string) + "`"
				if !strings.Contains(own, name) {
					t.Errorf("%s does not name %s", head, name)
				}
				if !strings.Contains(own, "| "+name+" |") && !strings.Contains(common, "| "+name+" |") {
					t.Errorf("nothing explains %s of %s", name, head)
				}
				needs := regexp.MustCompile(regexp.QuoteMeta(name) + `(?: \(\d\))? required|\| ` + regexp.QuoteMeta(name) + ` \| \w+ \| yes \|`).MatchString(own)
				if want := p.(map[string]any)["required"] == true; needs != want {
					t.Errorf("%s says that it requires %s: %t, want %t", head, name, needs, want)
				}
			}
			var has []any
			for _, r := range op["responses"].(map[string]any) {
				has = append(has, list(r.(map[string]any), kwErrorCodes)...)
			}
			for _, c := range shared {
				if !slices.Contains(has, any(c[1])) {
					t.Errorf("the page says that every call answers %s, and %s does not", c[1], head)
				}
			}
			if n := len(codeLink.FindAllString(own, -1)); n+len(shared) != len(has) {
				t.Errorf("%s has %d codes of its own and %d in common, and the document has %d", head, n, len(shared), len(has))
			}
			for status, r := range op["responses"].(map[string]any) {
				for _, c := range list(r.(map[string]any), kwErrorCodes) {
					row := regexp.MustCompile(`(?m)^\| ` + status + ` .*\[` + "`" + regexp.QuoteMeta(c.(string)) + "`" + `\]`)
					if in, of := row.MatchString(own), row.MatchString(common); in == of {
						t.Errorf("%s: %s %s stands in its own part: %t, and in the common one: %t", head, status, c, in, of)
					}
				}
			}
		}
	}
	if own := part("### `POST /api/jobs`", "##"); !strings.Contains(own, "as one call wants it") {
		t.Errorf("the one call that takes a header in a way of its own lost the row:\n%s", own)
	}
	if own := part("### `GET /api/events`", "##"); !strings.Contains(own, "`Client-Version` (2)") || !strings.Contains(common, "| `Client-Version` (2) |") {
		t.Errorf("a call that takes a header in the second way does not say so:\n%s", own)
	}
}

// With one call nothing is in common.
func TestReferenceOfOneCallHasNothingInCommon(t *testing.T) {
	d := refDoc(t)
	d["paths"] = map[string]any{"/api/jobs": map[string]any{"post": refAt(d, "paths", "/api/jobs", "post")}}
	md, err := refMD(refEncode(t, d))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(md, "In common") || !strings.Contains(md, "| `Account-Expect` |") || !strings.Contains(md, "[`internal_error`](#errors)") {
		t.Errorf("the page of one call:\n%s", md)
	}
}
