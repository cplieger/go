package fixtures

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/cplieger/go/apptest/internal/ioclass"
)

// Policy is one upstream's rules for its committed answers. It must name
// at least one marker or shape.
type Policy struct {
	Source  *regexp.Regexp            // when set, every answer's source must match it
	Fields  map[string]*regexp.Regexp // a JSON member name to its placeholder form, at any depth of a JSON body
	Markers []string                  // credential names refused anywhere in an answer, in any case
	Shapes  []Shape                   // credential shapes refused unless a match is a declared placeholder
	Headers []string                  // the header names an answer may carry, compared canonically; nil admits any
}

// Shape is one credential shape and the placeholders that take its form.
type Shape struct {
	Pattern     *regexp.Regexp // the shape; it must not match the empty string
	Placeholder *regexp.Regexp // a match it matches is a placeholder; nil admits none
	Cut         *regexp.Regexp // text blanked before Pattern runs, such as a random trace id; nil cuts none
	Name        string         // names the shape in a finding
}

// Finding is one refusal: the file relative to the checked root, where in
// it, and the rule. It carries no fixture byte.
//
// Where is "file", "source", "request", "header N" (N counts the answer's
// header names sorted canonically from 1), "body" or "body byte N".
type Finding struct{ File, Where, Rule string }

// String returns "file: where: rule".
func (f Finding) String() string { return f.File + ": " + f.Where + ": " + f.Rule }

// Scan decodes every file under fsys's root as an answer and returns each
// finding of p, by file in walk order and by place in the file. Its error
// reports an invalid policy, naming a marker, shape or field by its number,
// or a tree it cannot walk or read, naming a directory or a file by its
// number in walk order, all counting from 1. Every entry that is not a
// directory counts as a file. The root is directory 1, named "the root" when
// it cannot be opened. An I/O error keeps only its class for errors.Is.
func Scan(fsys fs.FS, p Policy) ([]Finding, error) { //nolint:gocritic // hugeParam: a test builds its Policy inline at the call
	findings, _, err := scan(fsys, &p)
	return findings, err
}

// Check runs Scan from a test: each finding is one test error, and an
// invalid policy, an unwalkable tree or a tree holding no file fails t.
func Check(t testing.TB, fsys fs.FS, p Policy) { //nolint:gocritic // hugeParam: a test builds its Policy inline at the call
	t.Helper()
	findings, files, err := scan(fsys, &p)
	if err != nil {
		t.Fatalf("fixtures: %v", err)
	}
	if files == 0 {
		t.Fatalf("fixtures: the tree holds no file")
	}
	for _, f := range findings {
		t.Errorf("fixtures: %s", f)
	}
}

func scan(fsys fs.FS, p *Policy) (findings []Finding, files int, err error) {
	r, err := compile(p)
	if err != nil {
		return nil, 0, err
	}
	dirs := 0
	err = fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		switch {
		case err != nil && d == nil:
			return fmt.Errorf("the root cannot be read: %w", ioclass.Of(err))
		case err != nil:
			return fmt.Errorf("directory %d cannot be read: %w", dirs, ioclass.Of(err))
		case d.IsDir():
			dirs++
			return nil
		}
		files++
		if !d.Type().IsRegular() {
			findings = append(findings, Finding{name, whereFile, "not a regular file"})
			return nil
		}
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			return fmt.Errorf("file %d cannot be read: %w", files, ioclass.Of(err))
		}
		findings = append(findings, r.check(name, b)...)
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return findings, files, nil
}

// rules is a Policy ready to run.
type rules struct {
	headers map[string]bool
	p       Policy
	markers []*regexp.Regexp
}

func compile(p *Policy) (*rules, error) {
	if len(p.Markers) == 0 && len(p.Shapes) == 0 {
		return nil, errors.New("the policy names no marker and no shape, so it refuses no credential")
	}
	markers, err := compileMarkers(p.Markers)
	if err != nil {
		return nil, err
	}
	r := &rules{p: *p, markers: markers}
	for i, s := range p.Shapes {
		switch {
		case s.Name == "":
			return nil, fmt.Errorf("shape %d has no name", i+1)
		case s.Pattern == nil:
			return nil, fmt.Errorf("shape %d has no pattern", i+1)
		case s.Pattern.MatchString(""):
			return nil, fmt.Errorf("shape %d matches the empty string", i+1)
		}
	}
	for i, name := range slices.Sorted(maps.Keys(p.Fields)) {
		if p.Fields[name] == nil {
			return nil, fmt.Errorf("field %d in name order has no placeholder form", i+1)
		}
	}
	if p.Headers != nil {
		r.headers = map[string]bool{}
		for _, h := range p.Headers {
			r.headers[http.CanonicalHeaderKey(h)] = true
		}
	}
	return r, nil
}

// compileMarkers returns a case-blind pattern for each marker, naming a
// refused one by its number.
func compileMarkers(markers []string) ([]*regexp.Regexp, error) {
	out := make([]*regexp.Regexp, 0, len(markers))
	for i, m := range markers {
		switch {
		case m == "":
			return nil, fmt.Errorf("marker %d is empty", i+1)
		case !utf8.ValidString(m):
			return nil, fmt.Errorf("marker %d is not UTF-8", i+1)
		}
		// QuoteMeta and (?i) keep offsets exact; strings.ToLower can change a
		// text's byte length.
		re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(m))
		if err != nil {
			return nil, fmt.Errorf("marker %d cannot be compiled", i+1)
		}
		out = append(out, re)
	}
	return out, nil
}

// whereFile is the place of a finding about the file as a whole.
const whereFile = "file"

// Parts of an answer in the order a file's findings sort.
const (
	partSource = iota
	partRequest
	partHeader
	partBody
	partBodyAt
)

// found is a finding before its place is rendered: pos is the header's
// number or the body offset.
type found struct {
	rule      string
	part, pos int
}

func (r *rules) check(name string, b []byte) []Finding {
	a, err := Decode(b)
	if err != nil {
		return []Finding{{name, whereFile, "not an answer: " + err.Error()}}
	}
	var got []found
	if r.p.Source != nil && !r.p.Source.MatchString(a.Source) {
		got = append(got, found{"source does not match the policy", partSource, 0})
	}
	got = append(got, r.hits([]byte(a.Source), partSource, 0, false)...)
	got = append(got, r.hits([]byte(a.Request), partRequest, 0, false)...)
	for i, h := range headerNames(a.Header) {
		if r.headers != nil && !r.headers[http.CanonicalHeaderKey(h)] {
			got = append(got, found{"a header outside the allowlist", partHeader, i + 1})
		}
		got = append(got, r.hits([]byte(h), partHeader, i+1, false)...)
		for _, v := range a.Header[h] {
			got = append(got, r.hits([]byte(v), partHeader, i+1, false)...)
		}
	}
	got = append(got, r.bodyHits(a.Body)...)
	got = append(got, r.fields(&a)...)
	slices.SortStableFunc(got, func(x, y found) int {
		return cmp.Or(cmp.Compare(x.part, y.part), cmp.Compare(x.pos, y.pos), cmp.Compare(x.rule, y.rule))
	})
	out := make([]Finding, len(got))
	for i, f := range got {
		out[i] = Finding{name, where(f), f.rule}
	}
	return out
}

func where(f found) string {
	switch f.part {
	case partSource:
		return "source"
	case partRequest:
		return "request"
	case partHeader:
		return "header " + strconv.Itoa(f.pos)
	case partBody:
		return "body"
	case partBodyAt:
		return "body byte " + strconv.Itoa(f.pos)
	}
	return whereFile
}

// hits runs the markers and shapes over one part of an answer. With at set,
// a hit's pos is its offset in text; otherwise every hit takes pos.
func (r *rules) hits(text []byte, part, pos int, at bool) []found {
	var out []found
	add := func(rule string, off int) {
		if at {
			pos = off
		}
		out = append(out, found{rule, part, pos})
	}
	for i, m := range r.markers {
		for _, loc := range m.FindAllIndex(text, -1) {
			add("marker "+r.p.Markers[i], loc[0])
		}
	}
	for _, s := range r.p.Shapes {
		t := blank(text, s.Cut)
		for _, loc := range s.Pattern.FindAllIndex(t, -1) {
			if s.Placeholder == nil || !s.Placeholder.Match(t[loc[0]:loc[1]]) {
				add(s.Name, loc[0])
			}
		}
	}
	return out
}

// bodyHits runs the markers and shapes over the body. A JSON body is read
// with its string escapes undone, since an escape such as \/ or \u0030
// hides the character it stands for from a pattern; each hit's offset is
// mapped back to the body byte its first character came from, or to
// len(body) for a zero-width match at the end.
func (r *rules) bodyHits(body []byte) []found {
	if !json.Valid(body) {
		return r.hits(body, partBodyAt, 0, true)
	}
	text, from := unescape(body)
	out := r.hits(text, partBodyAt, 0, true)
	for i := range out {
		out[i].pos = from[out[i].pos]
	}
	return out
}

// unescape returns a valid JSON body with each string escape replaced by
// the UTF-8 it decodes to, and for each byte of that text the offset in
// body of the byte or escape it came from, plus one entry, len(body), for
// the end of the text, where a zero-width match such as \b can fall.
// Valid JSON holds a backslash only as the start of an escape inside a
// string.
func unescape(body []byte) (text []byte, from []int) {
	text, from = make([]byte, 0, len(body)), make([]int, 0, len(body))
	for i := 0; i < len(body); {
		if body[i] != '\\' {
			text, from = append(text, body[i]), append(from, i)
			i++
			continue
		}
		n := escapeLen(body[i:])
		var s string
		// The body is valid JSON, so the quoted escape decodes.
		_ = json.Unmarshal(append(append([]byte{'"'}, body[i:i+n]...), '"'), &s)
		text = append(text, s...)
		for range len(s) {
			from = append(from, i)
		}
		i += n
	}
	return text, append(from, len(body))
}

// escapeLen returns the length of the escape b starts with: a \u pair that
// encodes one character above U+FFFF is read whole (RFC 8259 7).
func escapeLen(b []byte) int {
	if b[1] != 'u' {
		return 2
	}
	if len(b) >= 12 && b[6] == '\\' && b[7] == 'u' && utf16.DecodeRune(hex4(b[2:6]), hex4(b[8:12])) != utf8.RuneError {
		return 12
	}
	return 6
}

func hex4(b []byte) rune {
	v, _ := strconv.ParseUint(string(b), 16, 16)
	return rune(v)
}

// blank replaces each match of cut with spaces of the same length, so an
// offset past it still points into the uncut text.
func blank(text []byte, cut *regexp.Regexp) []byte {
	if cut == nil {
		return text
	}
	out := bytes.Clone(text)
	for _, loc := range cut.FindAllIndex(text, -1) {
		for i := loc[0]; i < loc[1]; i++ {
			out[i] = ' '
		}
	}
	return out
}

// fields holds every Fields member of a JSON body to its placeholder form;
// a body its Content-Type calls JSON must be empty or JSON for that check
// to run.
func (r *rules) fields(a *Answer) []found {
	if len(r.p.Fields) == 0 || len(a.Body) == 0 {
		return nil
	}
	if !json.Valid(a.Body) {
		if jsonTyped(a.Header) {
			return []found{{"body is not the JSON its Content-Type names", partBody, 0}}
		}
		return nil
	}
	w := fieldWalk{body: a.Body, fields: r.p.Fields, dec: json.NewDecoder(bytes.NewReader(a.Body))}
	w.dec.UseNumber()
	if err := w.value(); err != nil {
		return []found{{"body is not the JSON its Content-Type names", partBody, 0}}
	}
	return w.found
}

func jsonTyped(h http.Header) bool {
	for name, values := range h {
		if http.CanonicalHeaderKey(name) != contentType || len(values) == 0 {
			continue
		}
		mt, _, err := mime.ParseMediaType(values[0])
		if err == nil && (mt == "application/json" || strings.HasSuffix(mt, "+json")) {
			return true
		}
	}
	return false
}

type fieldWalk struct {
	fields map[string]*regexp.Regexp
	dec    *json.Decoder
	body   []byte
	found  []found
}

func (w *fieldWalk) value() error {
	tok, err := w.dec.Token()
	if err != nil {
		return err
	}
	return w.after(tok)
}

// after reads the rest of the value tok opens.
func (w *fieldWalk) after(tok json.Token) error {
	switch tok {
	case json.Delim('{'):
		for w.dec.More() {
			if err := w.member(); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for w.dec.More() {
			if err := w.value(); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err := w.dec.Token()
	return err
}

func (w *fieldWalk) member() error {
	key, err := w.dec.Token()
	if err != nil {
		return err
	}
	at := next(w.body, w.dec.InputOffset(), ":")
	v, err := w.dec.Token()
	if err != nil {
		return err
	}
	name, _ := key.(string)
	if form, ok := w.fields[name]; ok {
		if s, isString := v.(string); !isString || !form.MatchString(s) {
			w.found = append(w.found, found{"field " + name + " is not its placeholder", partBodyAt, int(at)})
		}
	}
	return w.after(v)
}
