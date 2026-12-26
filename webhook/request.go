package webhook

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"encoding/xml"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/cplieger/go/errcode"
)

// request is what a template sends. Each part is the text a person would type
// for it, so a part of the file and one somebody typed are read alike.
type request struct {
	parts   map[string]string
	limits  map[string]limit
	address pattern
}

// The IDs of the parts, which are also the fields of an open template.
const (
	partMethod  = "method"
	partQuery   = "query"
	partHeaders = "headers"
	partFormat  = "format"
	partData    = "data"
)

var partIDs = []string{partMethod, partQuery, partHeaders, partFormat, partData}

// The forms of a body.
const (
	formatJSON = "json"
	formatForm = "form"
	formatXML  = "xml"
	formatText = "text"
)

var contentTypes = map[string]string{
	formatJSON: "application/json",
	formatForm: "application/x-www-form-urlencoded",
	formatXML:  "application/xml; charset=utf-8",
	formatText: "text/plain; charset=utf-8",
}

// partFields are the parts of r as fields.
func partFields(r *request) []Field {
	return []Field{
		{
			ID: partMethod, Kind: KindChoice, Name: "Method", Value: r.parts[partMethod],
			Choices: []Choice{
				{http.MethodPost, http.MethodPost}, {http.MethodPut, http.MethodPut}, {http.MethodGet, http.MethodGet},
			},
		},
		{
			ID: partQuery, Kind: KindPairs, Name: "Query", Value: r.parts[partQuery], Example: "title: {{title}}",
			Help: "What is added to the address behind the question mark.",
		},
		{
			ID: partHeaders, Kind: KindPairs, Name: "Headers", Value: r.parts[partHeaders],
			Example: "Authorization: Bearer {{my.key}}",
		},
		{
			ID: partFormat, Kind: KindChoice, Name: "Format", Value: r.parts[partFormat],
			Choices: []Choice{{formatJSON, "JSON"}, {formatXML, "XML"}, {formatForm, "Form"}, {formatText, "Plain text"}},
		},
		{
			ID: partData, Kind: KindText, Name: "Data", Value: r.parts[partData],
			Help: "Write {{my.key}} where a key belongs, since this text is shown again.",
		},
	}
}

// lineList is an object of names and texts, read into one "name: text" a line.
type lineList string

var errLines = errors.New("webhook: no name and text of one line")

// UnmarshalJSONFrom reads the object.
func (l *lineList) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if d.PeekKind() != '{' {
		return errLines
	}
	_, _ = d.ReadToken() // peeked at
	var rows []string
	for d.PeekKind() != '}' {
		var pair [2]string
		for i := range pair {
			if err := json.UnmarshalDecode(d, &pair[i]); err != nil {
				return err
			}
		}
		if strings.Contains(pair[0], ":") || strings.ContainsAny(pair[0]+pair[1], "\r\n") {
			return errLines
		}
		rows = append(rows, pair[0]+": "+pair[1])
	}
	*l = lineList(strings.Join(rows, "\n"))
	_, err := d.ReadToken()
	return err
}

// parseRequest reads the request of a file and tries each part.
func (t *Template) parseRequest(f *fileRequest) *fault {
	const body = "/request/body"
	address, bad := t.parseAddress(f.Address)
	if bad != nil {
		return bad
	}
	t.req = &request{limits: f.Limits, address: address, parts: map[string]string{
		partMethod: cmp.Or(f.Method, http.MethodPost), partQuery: string(f.Query),
		partHeaders: string(f.Headers), partFormat: cmp.Or(f.Format, formatJSON),
	}}
	switch {
	case len(f.Body) == 0 && f.Method == http.MethodGet:
	case len(f.Body) == 0:
		return &fault{body, ProblemMissing}
	case t.req.parts[partFormat] == formatJSON:
		_ = f.Body.Indent() // read already, so it is valid
		t.req.parts[partData] = string(f.Body)
	default:
		var s string
		if err := json.Unmarshal(f.Body, &s); err != nil {
			return &fault{body, ProblemValue}
		}
		t.req.parts[partData] = s
	}
	p, refused := t.plan(&filler{t: t})
	if len(refused) == 0 {
		if _, ok := p.body(&filler{t: t, m: sample()}); !ok {
			return &fault{body, ProblemValue}
		}
		return t.checkLimits(p)
	}
	first := &fault{"/request/" + strings.TrimPrefix(refused[0].Path, valuesPath+"."), ProblemValue}
	if refused[0].Path == valuePath(partData) {
		first.at = body
	}
	if refused[0].Code == errcode.FieldUnknown {
		first.why = ProblemUnknownName
	}
	return first
}

// checkLimits wants each limit in one unit and at a text that is there, so that
// a slip of the pen does not leave a place without its limit.
func (t *Template) checkLimits(p *plan) *fault {
	texts := map[string]pattern{}
	switch p.format {
	case formatJSON:
		if p.tree != nil {
			p.tree.texts("", texts)
		}
	case formatForm:
		for _, x := range p.form {
			texts[pointer(x.name)] = x.val
		}
	case formatText:
		texts[""] = p.text
	}
	for _, at := range slices.Sorted(maps.Keys(t.req.limits)) {
		l := t.req.limits[at]
		text, ok := texts[at]
		x, single := text.single()
		whole := single && (strings.HasPrefix(x.name, levelPrefix) || t.kindOf(x.name) == KindNumber)
		if !ok || whole || len(at) > maxPlace || l.Characters < 0 || l.Bytes < 0 || (l.Characters > 0) == (l.Bytes > 0) {
			return &fault{"/request/limits" + pointer(at), ProblemValue}
		}
	}
	return nil
}

// parseAddress wants a fixed https server, or an address field and what
// follows it.
func (t *Template) parseAddress(s string) (pattern, *fault) {
	bad := &fault{"/request/address", ProblemValue}
	p, ok := parsePattern(s)
	if !ok || len(p) != 1 || strings.ContainsAny(s, "?#") {
		return nil, bad
	}
	first, rest := p[0][0], p[0][1:]
	fixed := first.name == "" && fileAddress.MatchString(first.lit) && (len(rest) == 0 || strings.Count(first.lit, "/") > 2)
	typed := t.kindOf(first.name) == KindAddress && (len(rest) == 0 || strings.HasPrefix(rest[0].lit, "/"))
	if !fixed && !typed {
		return nil, bad
	}
	if !t.knowsAll(pattern{rest}) {
		return nil, &fault{bad.at, ProblemUnknownName}
	}
	whole := []string{cmp.Or(first.lit, "https://example.com")}
	for _, x := range rest {
		whole = append(whole, cmp.Or(x.lit, "x"))
	}
	if _, ok := parseAddress(strings.Join(whole, "")); !ok {
		return nil, bad
	}
	return p, nil
}

// kindOf is the kind of the field a name stands for, "" for any other name.
func (t *Template) kindOf(name string) FieldKind {
	id, ok := strings.CutPrefix(name, ownPrefix)
	if !ok {
		return ""
	}
	f, _ := t.field(id)
	return f.Kind
}

// knowsAll reports whether every name in p can stand in a part.
func (t *Template) knowsAll(p pattern) bool {
	return !slices.ContainsFunc(p.names(), func(n string) bool { return !t.knows(n) })
}

func (t *Template) knows(name string) bool {
	if id, ok := strings.CutPrefix(name, levelPrefix); ok {
		_, ok = t.levels[id]
		return ok
	}
	if id, ok := strings.CutPrefix(name, ownPrefix); ok {
		// An address stands at the head of the request alone, and a part is no
		// piece of another.
		k := t.kindOf(name)
		return k != "" && k != KindAddress && !slices.Contains(partIDs, id)
	}
	_, ok := messageNames[name]
	return ok
}

// pair is a name and its text: a query value, a header, a field of a form.
type pair struct {
	name string
	val  pattern
}

// plan is a request whose parts are read.
type plan struct {
	tree    *node
	method  string
	format  string
	query   []pair
	headers []pair
	form    []pair
	text    pattern
}

// plan reads each part, a person's where the template is open. It answers the
// fields that do not fit.
func (t *Template) plan(f *filler) (*plan, errcode.FieldErrors) {
	part := func(id string) string {
		if x, ok := t.field(id); ok && t.open {
			return f.typed(x)
		}
		return t.req.parts[id]
	}
	p := &plan{method: part(partMethod), format: part(partFormat)}
	var bad errcode.FieldErrors
	refuse := func(id string, c errcode.Code) {
		if c != "" {
			bad = append(bad, errcode.Field{Path: valuePath(id), Code: c})
		}
	}
	var c errcode.Code
	if p.method != http.MethodPost && p.method != http.MethodPut && p.method != http.MethodGet {
		refuse(partMethod, errcode.FieldEnum)
	}
	p.query, c = t.pairs(part(partQuery), ":")
	refuse(partQuery, c)
	p.headers, c = t.pairs(part(partHeaders), ":")
	if c == "" && slices.ContainsFunc(p.headers, func(x pair) bool { return !validHeader(x.name) }) {
		c = errcode.FieldPattern
	}
	refuse(partHeaders, c)
	if _, ok := contentTypes[p.format]; !ok {
		refuse(partFormat, errcode.FieldEnum)
	} else if p.method != http.MethodGet {
		refuse(partData, p.data(t, part(partData)))
	}
	return p, bad
}

// data reads the body by the plan's format.
func (p *plan) data(t *Template, s string) errcode.Code {
	var c errcode.Code
	switch p.format {
	case formatJSON:
		var ok bool
		if p.tree, ok = parseNode(s); !ok {
			return errcode.FieldMalformed
		}
		names, known := 0, true
		p.tree.each(func(x pattern) {
			names += len(x.names())
			known = known && t.knowsAll(x)
		})
		if !known {
			return errcode.FieldUnknown
		}
		return codeIf(names > maxNames, errcode.FieldMalformed)
	case formatForm:
		p.form, c = t.pairs(s, "=")
		return c
	default:
		p.text, c = t.pattern(s)
		return c
	}
}

func (t *Template) pattern(s string) (pattern, errcode.Code) {
	p, ok := parsePattern(s)
	if !ok {
		return nil, errcode.FieldMalformed
	}
	return p, codeIf(!t.knowsAll(p), errcode.FieldUnknown)
}

func codeIf(bad bool, c errcode.Code) errcode.Code {
	if bad {
		return c
	}
	return ""
}

// pairs reads one name and its text a line, blank lines aside.
func (t *Template) pairs(s, between string) ([]pair, errcode.Code) {
	var out []pair
	for row := range strings.SplitSeq(s, "\n") {
		if strings.TrimSpace(row) == "" {
			continue
		}
		name, val, ok := strings.Cut(row, between)
		name = strings.TrimSpace(name)
		if !ok || name == "" || strings.Contains(name, "{{") || len(out) == maxPairs || row != line(row) {
			return nil, errcode.FieldMalformed
		}
		p, c := t.pattern(strings.TrimSpace(val))
		if c != "" {
			return nil, c
		}
		out = append(out, pair{name, p})
	}
	return out, ""
}

// kept are the headers the transport or a proxy sets, and two that some servers
// take for the path.
var kept = []string{
	"Host", "Content-Length", "Transfer-Encoding", "Connection", "Keep-Alive", "Te", "Trailer", "Upgrade",
	"Expect", "Forwarded", "Via", "X-Real-Ip", "X-Original-Url", "X-Rewrite-Url",
}

func validHeader(name string) bool {
	// Some servers read "_" as "-".
	c := http.CanonicalHeaderKey(strings.ReplaceAll(name, "_", "-"))
	for _, r := range name {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
		if !letter && !strings.ContainsRune("!#$%&'*+-.^_`|~", r) {
			return false
		}
	}
	return name != "" && !slices.Contains(kept, c) &&
		!strings.HasPrefix(c, "X-Forwarded-") && !strings.HasPrefix(c, "Proxy-")
}

// target is the address the request goes to, without the template's query. It is
// judged once it is whole.
func (r *request) target(f *filler) (*url.URL, bool) {
	row := r.address[0]
	base := row[0].lit
	if row[0].name != "" {
		field, _ := f.t.field(strings.TrimPrefix(row[0].name, ownPrefix))
		base = strings.TrimSpace(f.typed(field))
	}
	u, ok := parseAddress(base)
	if !ok || len(row) == 1 {
		return u, ok
	}
	path := []string{u.EscapedPath()}
	if row[0].name != "" {
		path[0] = strings.TrimSuffix(path[0], "/")
	}
	for _, x := range row[1:] {
		s := x.lit
		if x.name != "" {
			s, _ = f.text(pattern{{x}}, limit{})
			if s == "" {
				return nil, false
			}
			s = url.PathEscape(s)
		}
		path = append(path, s)
	}
	whole := u.Scheme + "://" + u.Host + strings.Join(path, "")
	if u.RawQuery != "" {
		whole += "?" + u.RawQuery
	}
	return parseAddress(whole)
}

// addQuery puts the values of the plan behind those the address has. One of the
// same name replaces it.
func (p *plan) addQuery(u *url.URL, f *filler) {
	add := f.encode(p.query)
	ours := map[string]bool{}
	for _, s := range add {
		ours[queryName(s)] = true
	}
	var all []string
	for old := range strings.SplitSeq(u.RawQuery, "&") {
		if old != "" && !ours[queryName(old)] {
			all = append(all, old)
		}
	}
	u.RawQuery = strings.Join(append(all, add...), "&")
}

// queryName is the name of one query value, whichever way it is escaped.
func queryName(s string) string {
	name, _, _ := strings.Cut(s, "=")
	if n, err := url.QueryUnescape(name); err == nil {
		return n
	}
	return name
}

// encode fills pairs for an address or a form.
func (f *filler) encode(in []pair) []string {
	var out []string
	for _, p := range in {
		if s, ok := f.text(p.val, f.t.req.limits[pointer(p.name)]); ok {
			out = append(out, url.QueryEscape(p.name)+"="+url.QueryEscape(s))
		}
	}
	return out
}

// fits reports whether the query and the headers can be made. A body is judged
// by itself.
func (p *plan) fits(f *filler) bool {
	size := 0
	for _, x := range slices.Concat(p.query, p.headers) {
		s, _ := f.text(x.val, limit{})
		size += len(s)
	}
	return !f.tooBig && size <= maxBody
}

// header fills one header. A line break that a message brings becomes a blank.
func (f *filler) header(p pair) (string, bool) {
	s, ok := f.text(p.val, limit{})
	return line(s), ok
}

// body fills the body. A GET has none.
func (p *plan) body(f *filler) (string, bool) {
	switch {
	case p.method == http.MethodGet:
		return "", true
	case p.format == formatJSON:
		v, ok := f.tree(p.tree, "")
		return string(v), ok
	case p.format == formatForm:
		return strings.Join(f.encode(p.form), "&"), true
	case p.format == formatXML:
		g := *f
		g.wrap = xmlSigns.Replace
		s, _ := g.text(p.text, limit{})
		return s, wellFormed(s)
	default:
		s, _ := f.text(p.text, f.t.req.limits[""])
		return s, true
	}
}

// repeats reports an attribute that comes twice, which the reader lets pass.
func repeats(in []xml.Attr) bool {
	seen := map[xml.Name]bool{}
	for _, a := range in {
		if seen[a.Name] {
			return true
		}
		seen[a.Name] = true
	}
	return false
}

// wellFormed reports whether s is one XML element and what may stand around it.
func wellFormed(s string) bool {
	d := xml.NewDecoder(strings.NewReader(s))
	depth, elements := 0, 0
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return elements > 0
		}
		if err != nil {
			return false
		}
		switch x := tok.(type) {
		case xml.StartElement:
			if repeats(x.Attr) || depth == 0 && elements > 0 {
				return false
			}
			elements++
			depth++
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 0 && strings.TrimSpace(string(x)) != "" {
				return false
			}
		}
	}
}

var xmlSigns = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;", "\uFFFE", "", "\uFFFF", "")
