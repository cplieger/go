package wiregen

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/cplieger/go/core/textsafe"
	"github.com/cplieger/go/httpwire"
)

// refPage is the reference built from one rendered document. It holds
// slices only, so both encoders walk one fixed order whatever the order of
// the document's keys.
type refPage struct {
	anchors  map[string]bool
	Title    string
	Version  string
	Digest   string // the document's, by which httpwire.New knows its page
	Facts    []refFact
	Overview []refBlock
	Concepts []refConcept
	Shared   *refShared
	Areas    []refArea
	Errors   []refError
	Findings []refFinding
	Shapes   []refShape
}

// refShared is what calls have in common, which the page says once: the headers
// that several take in the same way, and the codes that every call can answer.
type refShared struct {
	Headers []refHeader
	Errors  []refAnswer
}

// refHeader is a header as several calls take it. Way is " (2)" for the second way to take a
// header of that name, and empty for the first.
type refHeader struct {
	Way string
	refParam
}

// refInline is one inline node: Kind is text, break, code, em, strong or
// link; a link's Href is an https URL or a #<logical anchor>.
type refInline struct {
	Kind     string
	Text     string
	Href     string
	Children []refInline
}

// refBlock is one block of prose: Kind is p, h, ul, ol or pre; a heading's
// Level is its rank on the page, and who is the field a slug error names it by.
type refBlock struct {
	Kind   string
	Code   string
	Info   string
	who    string
	Inline []refInline
	Items  [][]refInline
	Level  int
}

type refFact struct {
	Label string
	Value []refInline
}

type refConcept struct {
	Anchor, Title string
	Body          []refBlock
}

type refArea struct {
	Anchor, Name string
	Description  []refBlock
	Ops          []refOp
}

type refOp struct {
	Anchor, Method, Path, Name, Summary string
	Description                         []refBlock
	Facts                               []refFact
	Params                              []refParam
	Answers                             []refAnswer
	Events                              []refEvent
	Reasons                             []refReason
	Errors                              []refAnswer // each status with the codes that not every call has
	codes                               []refCode
}

type refCode struct{ status, code string }

type refParam struct {
	Name, In, Required, Description string
	Type, Constraints               []refInline
}

type refAnswer struct {
	Status string
	Body   []refInline
}

type refEvent struct {
	Name string
	Data []refInline
}

type refReason struct {
	Code    string
	Reasons []refInline
}

type refError struct {
	Status, Code, NoEffect, PreLookup, Adapter, Remediation string
	Body                                                    []refInline
}

type refFinding struct{ Code, Adapter, Remediation string }

type refShape struct {
	Anchor, Name, Note string
	Type               []refInline
	Members            []refMember
}

type refMember struct {
	Path, Required    string
	Type, Constraints []refInline
}

// refLink is a prose link to a page anchor, checked once every anchor is
// known.
type refLink struct {
	field, src, anchor string
}

type refBuilder struct {
	page    *refPage
	schemas map[string]any
	schemes map[string]any
	// variants are the components of the codes some status tells apart.
	variants map[string]any
	links    []refLink
}

// The members and keywords the reference renders. Anything else in the
// document fails buildReference, so a document feature cannot ship without
// its rendering.
var (
	schemaKeywords = []string{
		kwRef, kwAddlProps, kwAnyOf, kwConst, kwEncoding, kwDefault, kwDiscrim, kwEnum, kwOpenEnum, kwOpenUnion, kwOfferHolds,
		kwFormat, kwItems, "maxItems", kwMaxLength, "maximum", "minItems", kwMinLength, "minimum", kwNot, kwOneOf,
		kwPattern, kwProperties, "propertyNames", kwRequired, kwType, kwUniqueItems, kwWriteOnly, maxBytesKeyword, minBytesKeyword,
	}
	operationMembers = []string{
		kwDescription, "operationId", kwParameters, "requestBody", "responses", "security", "summary", "tags",
		"x-access", "x-adapter", "x-admitted-by", "x-changes", "x-check", "x-idempotency", "x-max-body-bytes", "x-person-only", "x-reasons", "x-resend", "x-searches", "x-shown-once",
	}
	httpMethods = []string{"delete", "get", "head", "options", "patch", "post", "put", "trace"}
)

// sortedKeys is the one way the reference reads an object: Go randomizes a
// map's range order, and the reference's bytes must not depend on it.
func sortedKeys(m map[string]any) []string { return slices.Sorted(maps.Keys(m)) }

func noRendering(member, at string) error {
	return fmt.Errorf("wiregen: the reference has no rendering for %q at %s", member, at)
}

// pointer is at's JSON pointer extended by key (RFC 6901).
func pointer(at, key string) string {
	return at + "/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(key)
}

// object answers v as an object holding only known members.
func object(v any, at string, known ...string) (map[string]any, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("wiregen: the reference reads %s as an object, and the document holds %T there", at, v)
	}
	for _, k := range sortedKeys(m) {
		if !slices.Contains(known, k) {
			return nil, noRendering(k, at)
		}
	}
	return m, nil
}

func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }

func list(m map[string]any, k string) []any { a, _ := m[k].([]any); return a }

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// The inline kinds the encoders switch on.
const (
	inlineText   = "text"
	inlineBreak  = "break"
	inlineCode   = "code"
	inlineEm     = "em"
	inlineStrong = "strong"
	inlineLink   = "link"
)

func text(s string) refInline { return refInline{Kind: inlineText, Text: s} }

func code(s string) refInline { return refInline{Kind: inlineCode, Text: s} }

func anchorLink(anchor string, children ...refInline) refInline {
	return refInline{Kind: inlineLink, Href: "#" + anchor, Children: children}
}

// joined is parts with sep between them.
func joined(parts [][]refInline, sep string) []refInline {
	var out []refInline
	for i, p := range parts {
		if i > 0 {
			out = append(out, text(sep))
		}
		out = append(out, p...)
	}
	return out
}

// literal is v's JSON text, the form every schema literal renders in.
func literal(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}

// camel is prefix followed by name's alphanumeric runs, each with its first
// letter upper-cased: the page's logical anchors, which the fleet's
// html-validate id-pattern accepts.
func camel(prefix, name string) string {
	var b strings.Builder
	b.WriteString(prefix)
	up := true
	for _, c := range []byte(name) {
		switch {
		case c >= 'a' && c <= 'z' && up:
			b.WriteByte(c - 'a' + 'A')
			up = false
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9':
			b.WriteByte(c)
			up = false
		default:
			up = true
		}
	}
	return b.String()
}

// plain checks a plain-text value under 2.5's character rules and folds
// each run of white space holding a line break to one space, so no rendered
// line ends in white space and a table cell stays one line.
func plain(field, s string, single bool) (string, error) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	p := &mdParser{field: field, src: s}
	for off, r := range s {
		switch {
		case r == utf8.RuneError && !strings.HasPrefix(s[off:], "\uFFFD"):
			return "", p.errAt(off, "a byte that is not UTF-8", "save the text as UTF-8")
		case r == '\r':
			return "", p.errAt(off, "a carriage return outside a CRLF line ending", "delete it")
		case r == '\uFEFF':
			return "", p.errAt(off, "U+FEFF, a byte order mark", "delete it")
		case single && textsafe.IsUnsafeSingleLine(r), !single && (r == '\t' || textsafe.IsUnsafeMultiLine(r)):
			return "", p.errAt(off, fmt.Sprintf("U+%04X, a control, bidi or line-separator character", r), "delete it")
		}
	}
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.Trim(lines[i], " ")
	}
	return strings.Join(lines, " "), nil
}

// buildReference builds the reference from the rendered document's bytes
// and nothing else, so the page states only what the served document does.
func buildReference(doc []byte) (*refPage, error) {
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("wiregen: the reference reads the document: %w", err)
	}
	root, err := object(v, "#", "components", "info", "openapi", "paths", "tags", "x-client-floor", "x-concepts", kwErrorCodes, kwFindings, "x-topics")
	if err != nil {
		return nil, err
	}
	b := &refBuilder{variants: map[string]any{}, page: &refPage{anchors: map[string]bool{"top": true}, Digest: httpwire.DocumentDigest(doc)}}
	steps := []func(map[string]any) error{b.header, b.components, b.overview, b.concepts, b.areas, b.shared, b.errors, b.findings, b.shapes, b.checkLinks}
	for _, step := range steps {
		if err := step(root); err != nil {
			return nil, err
		}
	}
	return b.page, nil
}

func (b *refBuilder) claim(anchor, who string) error {
	if b.page.anchors[anchor] {
		return fmt.Errorf("wiregen: %s gives the page anchor %s, which another part holds; rename it", who, anchor)
	}
	b.page.anchors[anchor] = true
	return nil
}

func (b *refBuilder) header(root map[string]any) error {
	info, err := object(root["info"], "#/info", kwDescription, "title", "version")
	if err != nil {
		return err
	}
	p := b.page
	if p.Title, err = plain("OpenAPIInfo Title", str(info, "title"), true); err != nil {
		return err
	}
	if p.Version, err = plain("the API's version", str(info, "version"), true); err != nil {
		return err
	}
	if title := p.Title + " " + p.Version; len(utf16.Encode([]rune(title))) > 70 {
		return fmt.Errorf("wiregen: OpenAPIInfo: the page title %q is longer than 70 UTF-16 code units", title)
	}
	p.Facts = append(p.Facts, refFact{"Version", []refInline{code(p.Version)}})
	if h := str(root, "x-client-floor"); h != "" {
		p.Facts = append(p.Facts, refFact{"Client version header", []refInline{code(h)}})
	}
	var topics [][]refInline
	for i, t := range list(root, "x-topics") {
		m, err := object(t, pointer("#/x-topics", strconv.Itoa(i)), "adapter", kwName)
		if err != nil {
			return err
		}
		topics = append(topics, []refInline{code(str(m, kwName)), text(" from adapter "), code(str(m, "adapter"))})
	}
	if len(topics) > 0 {
		p.Facts = append(p.Facts, refFact{"Event topics", joined(topics, ", ")})
	}
	return nil
}

// components validates every component and security scheme before any
// operation links to one.
func (b *refBuilder) components(root map[string]any) error {
	c, err := object(root["components"], "#/components", "schemas", "securitySchemes")
	if err != nil {
		return err
	}
	b.schemas, _ = c["schemas"].(map[string]any)
	b.schemes, _ = c["securitySchemes"].(map[string]any)
	for _, name := range sortedKeys(b.schemes) {
		s, err := object(b.schemes[name], pointer("#/components/securitySchemes", name), "in", kwName, "scheme", kwType)
		if err != nil {
			return err
		}
		if t := str(s, kwType); t != schemeHTTP && t != schemeParam && t != schemeMutualTLS {
			return noRendering(t, pointer("#/components/securitySchemes", name)+"/type")
		}
	}
	for _, name := range sortedKeys(b.schemas) {
		if err := b.walkSchema(b.schemas[name], pointer("#/components/schemas", name)); err != nil {
			return err
		}
		if err := b.claim(camel("shape", name), "component "+name); err != nil {
			return err
		}
	}
	return nil
}

func (b *refBuilder) overview(root map[string]any) error {
	info, _ := root["info"].(map[string]any)
	blocks, err := b.prose("OpenAPIInfo Description", mdInfoDescription, str(info, kwDescription), 2)
	b.page.Overview = blocks
	if len(blocks) > 0 {
		b.page.anchors["overview"] = true
	}
	return err
}

func (b *refBuilder) concepts(root map[string]any) error {
	for i, v := range list(root, "x-concepts") {
		at := pointer("#/x-concepts", strconv.Itoa(i))
		m, err := object(v, at, kwDescription, "id", "title")
		if err != nil {
			return err
		}
		id := str(m, "id")
		c := refConcept{Anchor: camel("concept", id)}
		if c.Title, err = plain("concept "+id+" title", str(m, "title"), true); err != nil {
			return err
		}
		if c.Body, err = b.prose("concept "+id, mdConceptBody, str(m, kwDescription), 3); err != nil {
			return err
		}
		if err := b.claim(c.Anchor, "concept "+id); err != nil {
			return err
		}
		b.page.Concepts = append(b.page.Concepts, c)
	}
	if len(b.page.Concepts) > 0 {
		b.page.anchors["concepts"] = true
	}
	return nil
}

func (b *refBuilder) areas(root map[string]any) error {
	byName, err := b.tags(root)
	if err != nil {
		return err
	}
	paths, _ := root["paths"].(map[string]any)
	for _, path := range sortedKeys(paths) {
		at := pointer("#/paths", path)
		item, err := object(paths[path], at, httpMethods...)
		if err != nil {
			return err
		}
		for _, method := range sortedKeys(item) {
			if err := b.addOperation(path, method, item[method], byName); err != nil {
				return err
			}
		}
	}
	slices.SortFunc(b.page.Areas, func(x, y refArea) int { return strings.Compare(x.Name, y.Name) })
	for i := range b.page.Areas {
		slices.SortFunc(b.page.Areas[i].Ops, func(x, y refOp) int { return strings.Compare(x.Name, y.Name) })
	}
	return nil
}

// tags builds one area per root tag, answering each one's index by name.
func (b *refBuilder) tags(root map[string]any) (map[string]int, error) {
	byName := map[string]int{}
	for i, v := range list(root, "tags") {
		m, err := object(v, pointer("#/tags", strconv.Itoa(i)), kwDescription, kwName)
		if err != nil {
			return nil, err
		}
		a := refArea{Name: str(m, kwName), Anchor: camel("area", str(m, kwName))}
		if a.Description, err = b.prose("area "+a.Name+" Description", mdAreaDescription, str(m, kwDescription), 2); err != nil {
			return nil, err
		}
		err = b.claim(a.Anchor, "area "+a.Name)
		if err != nil {
			return nil, err
		}
		byName[a.Name] = len(b.page.Areas)
		b.page.Areas = append(b.page.Areas, a)
	}
	return byName, nil
}

func (b *refBuilder) addOperation(path, method string, v any, byName map[string]int) error {
	at := pointer(pointer("#/paths", path), method)
	op, err := b.operation(path, method, v, at)
	if err != nil {
		return err
	}
	m, _ := v.(map[string]any)
	tags := list(m, "tags")
	if len(tags) != 1 {
		return fmt.Errorf("wiregen: the reference needs one tag on the operation at %s, and it holds %d", at, len(tags))
	}
	tag, _ := tags[0].(string)
	i, ok := byName[tag]
	if !ok {
		return fmt.Errorf("wiregen: the reference finds operation %s in tag %q, which the document's tags do not list", op.Name, tag)
	}
	b.page.Areas[i].Ops = append(b.page.Areas[i].Ops, op)
	return nil
}

func (b *refBuilder) operation(path, method string, v any, at string) (refOp, error) {
	m, err := object(v, at, operationMembers...)
	if err != nil {
		return refOp{}, err
	}
	name := str(m, "operationId")
	op := refOp{Anchor: camel("op", name), Method: strings.ToUpper(method), Path: path, Name: name}
	err = b.claim(op.Anchor, "row "+name)
	if err != nil {
		return refOp{}, err
	}
	if op.Summary, err = plain("row "+name+" Summary", str(m, "summary"), true); err != nil {
		return refOp{}, err
	}
	if op.Description, err = b.prose("row "+name+" Description", mdRowDescription, str(m, kwDescription), 3); err != nil {
		return refOp{}, err
	}
	steps := []func(*refOp, map[string]any, string) error{b.access, b.security, b.personOnly, b.rowFlags, b.idempotency, b.resend, b.check, b.requestBody, b.parameters, b.responses, b.reasons}
	for _, step := range steps {
		if err := step(&op, m, at); err != nil {
			return refOp{}, err
		}
	}
	return op, nil
}

var classText = map[string]string{
	classNames[httpwire.Public]: "public: no credential", classNames[httpwire.Session]: "a signed-in session",
	classNames[httpwire.Key]: "an API key", classNames[httpwire.Scoped]: "an API key",
}

var recencyText = map[string]string{
	recencyNames[httpwire.RecentStepUp]: ", after a recent step-up", recencyNames[httpwire.RecentFullSignIn]: ", after a recent full sign-in",
}

func (*refBuilder) access(op *refOp, m map[string]any, at string) error {
	a, err := object(m["x-access"], at+"/x-access", "class", "or", "passive", "person_only", "recent_auth", "scope")
	if err != nil {
		return err
	}
	desc, ok := classText[str(a, "class")]
	if !ok {
		return noRendering(str(a, "class"), at+"/x-access/class")
	}
	runs := []refInline{text(desc)}
	if s := str(a, "scope"); s != "" {
		runs = append(runs, text(" with scope "), code(s))
		for _, v := range list(a, "or") {
			runs = append(runs, text(" or "), code(fmt.Sprint(v)))
		}
	}
	if v, ok := a["recent_auth"]; ok {
		s, _ := v.(string)
		phrase, ok := recencyText[s]
		if !ok {
			return noRendering(fmt.Sprint(v), at+"/x-access/recent_auth")
		}
		runs = append(runs, text(phrase))
	}
	for _, f := range []struct{ key, text string }{
		{"person_only", ", a person's own session and never an API key"},
		{"passive", ", not counted as session activity"},
	} {
		if a[f.key] == true {
			runs = append(runs, text(f.text))
		}
	}
	op.Facts = append(op.Facts, refFact{"Access", runs})
	return nil
}

func (b *refBuilder) security(op *refOp, m map[string]any, at string) error {
	var alts [][]refInline
	before := ""
	for i, v := range list(m, "security") {
		req, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("wiregen: the reference reads %s/security/%d as an object", at, i)
		}
		if len(req) == 0 {
			alts = append(alts, []refInline{text("no credential")})
		}
		scheme, scope := oneScope(req)
		if scheme != "" && scheme == before {
			alts[len(alts)-1] = append(alts[len(alts)-1], text(" or "), code(scope))
			continue
		}
		before = scheme
		for _, name := range sortedKeys(req) {
			run, err := b.schemeRun(name, list(req, name), at)
			if err != nil {
				return err
			}
			alts = append(alts, run)
		}
	}
	if len(alts) > 0 {
		op.Facts = append(op.Facts, refFact{"Credentials", joined(alts, " or ")})
	}
	return nil
}

// oneScope is what req asks for where that is one scheme with one scope.
func oneScope(req map[string]any) (scheme, scope string) {
	for _, name := range sortedKeys(req) {
		if roles := list(req, name); len(req) == 1 && len(roles) == 1 {
			return name, fmt.Sprint(roles[0])
		}
	}
	return "", ""
}

func (b *refBuilder) schemeRun(name string, roles []any, at string) ([]refInline, error) {
	scheme, ok := b.schemes[name].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("wiregen: the operation at %s names security scheme %q, which the document does not declare", at, name)
	}
	run := []refInline{code(name), text(" (")}
	switch str(scheme, kwType) {
	case schemeHTTP:
		run = append(run, text("HTTP "+str(scheme, "scheme")))
	case schemeMutualTLS:
		run = append(run, text("a TLS client certificate"))
	default:
		run = append(run, text(str(scheme, "in")+" "), code(str(scheme, kwName)))
	}
	run = append(run, text(")"))
	scopes := make([][]refInline, 0, len(roles))
	for _, r := range roles {
		scopes = append(scopes, []refInline{code(fmt.Sprint(r))})
	}
	if len(scopes) > 0 {
		run = append(run, text(" with scope "))
		run = append(run, joined(scopes, ", ")...)
	}
	return run, nil
}

func (*refBuilder) personOnly(op *refOp, m map[string]any, at string) error {
	v, ok := m["x-person-only"]
	if !ok {
		return nil
	}
	po, err := object(v, at+"/x-person-only", "actions", kwDescription)
	if err != nil {
		return err
	}
	desc, err := plain("row "+op.Name+" person-only description", str(po, kwDescription), false)
	if err != nil {
		return err
	}
	runs := []refInline{text(desc)}
	var actions [][]refInline
	for _, a := range list(po, "actions") {
		actions = append(actions, []refInline{code(fmt.Sprint(a))})
	}
	if len(actions) > 0 {
		runs = append(runs, text(" Actions: "))
		runs = append(runs, joined(actions, ", ")...)
		runs = append(runs, text("."))
	}
	op.Facts = append(op.Facts, refFact{"Person only", runs})
	return nil
}

func (b *refBuilder) rowFlags(op *refOp, m map[string]any, _ string) error {
	if fields := list(m, "x-searches"); len(fields) > 0 {
		names := make([][]refInline, len(fields))
		for i, f := range fields {
			names[i] = []refInline{code(fmt.Sprint(f))}
		}
		op.Facts = append(op.Facts, refFact{"Search", append([]refInline{b.conceptRef("searching", "q"), text(" finds words in ")}, joined(names, ", ")...)})
	}
	if m["x-shown-once"] == true {
		op.Facts = append(op.Facts, refFact{"Shown once", []refInline{text("the answer carries a secret shown once, which no later call answers again")}})
	}
	if a := str(m, "x-adapter"); a != "" {
		op.Facts = append(op.Facts, refFact{headAdapter, []refInline{code(a)}})
	}
	if by := str(m, "x-admitted-by"); by != "" {
		op.Facts = append(op.Facts, refFact{"Admitted by", []refInline{code(by), text(", which decides itself who may call this")}})
	}
	return nil
}

func (b *refBuilder) idempotency(op *refOp, m map[string]any, at string) error {
	v, ok := m["x-idempotency"]
	if !ok {
		return nil
	}
	p, err := object(v, at+"/x-idempotency", "window_s")
	if err != nil {
		return err
	}
	runs := []refInline{b.conceptRef("idempotency", "Idempotency-Key"), text(" required; window "), code(literal(p["window_s"])), text(" seconds")}
	op.Facts = append(op.Facts, refFact{"Idempotency", runs})
	return nil
}

// resend says how a client sends the write again by itself.
func (b *refBuilder) resend(op *refOp, m map[string]any, at string) error {
	v, ok := m["x-resend"]
	if !ok {
		return nil
	}
	r, err := object(v, at+"/x-resend", "by", "gone")
	if err != nil {
		return err
	}
	how := map[string]string{
		httpwire.ResendKey.String():   "a client sends it again by itself, with the same key",
		httpwire.ResendTag.String():   "a client sends it again by itself, with the same tag",
		httpwire.ResendNever.String(): "no client sends it again by itself",
	}[str(r, "by")]
	if how == "" {
		return noRendering(str(r, "by"), at+"/x-resend/by")
	}
	runs := []refInline{b.conceptRef("resend", "x-resend"), text(" " + how)}
	if gone := str(r, "gone"); gone != "" {
		runs = append(runs, text(", and "), code(gone), text(" then means done"))
	}
	op.Facts = append(op.Facts, refFact{"After a lost answer", runs})
	return nil
}

// check names the call that says beforehand what this one would refuse.
func (*refBuilder) check(op *refOp, m map[string]any, at string) error {
	v, ok := m["x-check"]
	if !ok {
		return nil
	}
	c, err := object(v, at+"/x-check", "operation", "warns")
	if err != nil {
		return err
	}
	name := str(c, "operation")
	runs := []refInline{anchorLink(camel("op", name), code(name)), text(" takes the same request, changes nothing and says what this call would refuse")}
	for i, w := range list(c, "warns") {
		sep := ", "
		if i == 0 {
			sep = "; it warns with "
		}
		word, unread := plain("x-check at "+at, fmt.Sprint(w), true)
		if unread != nil {
			return unread
		}
		runs = append(runs, text(sep), code(word))
	}
	op.Facts = append(op.Facts, refFact{"Check", runs})
	return nil
}

// conceptRef links label to concept id's section when the page holds it.
func (b *refBuilder) conceptRef(id, label string) refInline {
	if a := camel("concept", id); b.page.anchors[a] {
		return anchorLink(a, code(label))
	}
	return code(label)
}

func (b *refBuilder) requestBody(op *refOp, m map[string]any, at string) error {
	v, ok := m["requestBody"]
	if !ok {
		return nil
	}
	rb, err := object(v, at+"/requestBody", kwContent, kwRequired)
	if err != nil {
		return err
	}
	runs, _, err := b.content(rb[kwContent], at+"/requestBody/content")
	if err != nil {
		return err
	}
	op.Facts = append(op.Facts, refFact{"Request body", runs})
	return nil
}

// content renders a content map: a JSON body's type, else the media types
// of its bytes, and a stream's events.
func (b *refBuilder) content(v any, at string) ([]refInline, []refEvent, error) {
	c, ok := v.(map[string]any)
	if !ok {
		return nil, nil, fmt.Errorf("wiregen: the reference reads %s as an object, and the document holds %T there", at, v)
	}
	var parts [][]refInline
	var events []refEvent
	for _, media := range sortedKeys(c) {
		mat := pointer(at, media)
		mo, err := object(c[media], mat, kwSchema, "x-events")
		if err != nil {
			return nil, nil, err
		}
		if s, ok := mo[kwSchema]; ok {
			err = b.walkSchema(s, mat+"/"+kwSchema)
		}
		if err != nil {
			return nil, nil, err
		}
		switch ev, isStream := mo["x-events"].(map[string]any); {
		case media == mediaJSON:
			schema, _ := mo[kwSchema].(map[string]any)
			parts = append(parts, append([]refInline{text("JSON ")}, b.typeRuns(schema)...))
		case isStream:
			if events, err = b.streamEvents(ev, mat+"/x-events"); err != nil {
				return nil, nil, err
			}
			parts = append(parts, []refInline{text("an event stream ("), code(media), text(") of the events below")})
		default:
			parts = append(parts, []refInline{text("bytes of "), code(media)})
		}
	}
	return joined(parts, " or "), events, nil
}

func (b *refBuilder) streamEvents(ev map[string]any, at string) ([]refEvent, error) {
	events := make([]refEvent, 0, len(ev))
	for _, name := range sortedKeys(ev) {
		if err := b.walkSchema(ev[name], pointer(at, name)); err != nil {
			return nil, err
		}
		data, _ := ev[name].(map[string]any)
		events = append(events, refEvent{Name: name, Data: b.typeRuns(data)})
	}
	return events, nil
}

// sortedKeysOf answers v's member names, so object admits every one.
func sortedKeysOf(v any) []string {
	m, _ := v.(map[string]any)
	return sortedKeys(m)
}

func (b *refBuilder) parameters(op *refOp, m map[string]any, at string) error {
	for i, v := range list(m, kwParameters) {
		pat := pointer(at+"/parameters", strconv.Itoa(i))
		p, err := object(v, pat, kwDescription, "explode", "in", kwName, kwPrincipalKinds, kwRequired, kwSchema, "style")
		if err != nil {
			return err
		}
		err = b.walkSchema(p[kwSchema], pat+"/schema")
		if err != nil {
			return err
		}
		s, _ := p[kwSchema].(map[string]any)
		param := refParam{Name: str(p, kwName), In: str(p, "in"), Required: yesNo(p[kwRequired] == true), Type: b.typeRuns(s), Constraints: constraintRuns(s)}
		if str(p, "style") == "form" && p["explode"] == true {
			param.Constraints = append(param.Constraints, text("; one name=value per element"))
		}
		if kinds, ok := p[kwPrincipalKinds].(map[string]any); ok {
			param.Constraints = append(param.Constraints, text("; "+kindsText(kinds)))
		}
		if param.Description, err = plain("row "+op.Name+" parameter "+param.Name+" description", str(p, kwDescription), false); err != nil {
			return err
		}
		op.Params = append(op.Params, param)
	}
	return nil
}

func (b *refBuilder) responses(op *refOp, m map[string]any, at string) error {
	rs, err := object(m["responses"], at+"/responses", sortedKeysOf(m["responses"])...)
	if err != nil {
		return err
	}
	for _, k := range sortedKeys(rs) {
		if n, err := strconv.Atoi(k); err != nil || len(k) != 3 || n < 100 {
			return noRendering(k, at+"/responses")
		}
		if err := b.response(op, k, rs[k], pointer(at+"/responses", k)); err != nil {
			return err
		}
	}
	return nil
}

// response adds one status: its codes' rows for an error status, else its
// answer and a stream's events.
func (b *refBuilder) response(op *refOp, status string, v any, at string) error {
	r, err := object(v, at, kwContent, kwDescription, "headers", kwErrorCodes, kwFindingCodes)
	if err != nil {
		return err
	}
	if codes := list(r, kwFindingCodes); len(codes) > 0 {
		names := make([][]refInline, 0, len(codes))
		for _, c := range codes {
			names = append(names, []refInline{code(fmt.Sprint(c))})
		}
		where := []refInline{text(", each at a field of an "), code(string(httpwire.CodeInvalidBody))}
		if !strings.HasPrefix(status, "4") {
			where = []refInline{text(", each at a field or as a warning")}
		}
		op.Facts = append(op.Facts, refFact{findingsTitle, slices.Concat(joined(names, ", "), where, []refInline{text("; "), anchorLink("findings", text(findingsTitle)), text(" says what each means")})})
	}
	err = b.headers(r["headers"], at+"/headers")
	if err != nil {
		return err
	}
	n, _ := strconv.Atoi(status)
	if codes := list(r, kwErrorCodes); len(codes) > 0 {
		return b.refusal(op, r, n, codes, at)
	}
	body := []refInline{text("no body")}
	if r[kwContent] != nil {
		var events []refEvent
		if body, events, err = b.content(r[kwContent], at+"/"+kwContent); err != nil {
			return err
		}
		op.Events = append(op.Events, events...)
	}
	h, _ := r["headers"].(map[string]any)
	for _, name := range sortedKeys(h) {
		if hm, _ := h[name].(map[string]any); hm[kwRequired] == true {
			body = append(body, text("; header "), code(name))
		}
	}
	op.Answers = append(op.Answers, refAnswer{Status: status + " " + http.StatusText(n), Body: body})
	return nil
}

func (b *refBuilder) headers(v any, at string) error {
	h, _ := v.(map[string]any)
	for _, name := range sortedKeys(h) {
		hm, err := object(h[name], pointer(at, name), kwRequired, kwSchema)
		if err != nil {
			return err
		}
		if err := b.walkSchema(hm[kwSchema], pointer(at, name)+"/schema"); err != nil {
			return err
		}
	}
	return nil
}

// refusal adds one error status of op with its codes, which the page explains
// once (errors).
func (b *refBuilder) refusal(op *refOp, r map[string]any, status int, codes []any, at string) error {
	if c, ok := r[kwContent].(map[string]any); ok {
		mo, err := object(c[mediaJSON], pointer(at+"/content", mediaJSON), kwSchema)
		if err != nil {
			return err
		}
		if err := b.walkSchema(mo[kwSchema], pointer(at+"/content", mediaJSON)+"/schema"); err != nil {
			return err
		}
		schema, _ := mo[kwSchema].(map[string]any)
		if d, ok := schema[kwDiscrim].(map[string]any); ok {
			mapping, _ := d[kwMapping].(map[string]any)
			maps.Copy(b.variants, mapping)
		}
	}
	for _, c := range codes {
		op.codes = append(op.codes, refCode{strings.TrimSpace(strconv.Itoa(status) + " " + http.StatusText(status)), fmt.Sprint(c)})
	}
	return nil
}

// shared takes what calls have in common out of them. Each call still names the headers it
// takes, and says that it can answer the codes of every call.
func (b *refBuilder) shared(map[string]any) error {
	var ops []*refOp
	for i := range b.page.Areas {
		for j := range b.page.Areas[i].Ops {
			ops = append(ops, &b.page.Areas[i].Ops[j])
		}
	}
	every := codesOfEach(ops)
	s := refShared{Headers: headersOfSeveral(ops), Errors: errorRows(every)}
	for _, op := range ops {
		op.nameHeaders(s.Headers)
		op.Errors = errorRows(slices.DeleteFunc(op.codes, func(c refCode) bool { return slices.Contains(every, c) }))
		if len(every) == 0 {
			continue
		}
		said := []refInline{text("those of every call, listed under "), anchorLink("shared", text(sharedTitle))}
		if len(op.Errors) > 0 {
			said = append(said, text(", and those below"))
		}
		op.Facts = append(op.Facts, refFact{Label: "Errors", Value: said})
	}
	if len(s.Headers)+len(s.Errors) > 0 {
		b.page.Shared = &s
		b.page.anchors["shared"] = true
	}
	return nil
}

// nameHeaders leaves only the names of the headers that are among the shared ones.
func (op *refOp) nameHeaders(shared []refHeader) {
	var names [][]refInline
	op.Params = slices.DeleteFunc(op.Params, func(p refParam) bool {
		i := slices.IndexFunc(shared, func(h refHeader) bool { return h.sameHeader(p) })
		if i < 0 {
			return false
		}
		name := shared[i].title()
		if p.Required == yesNo(true) {
			name = append(name, text(" required"))
		}
		names = append(names, name)
		return true
	})
	if len(names) > 0 {
		op.Facts = append(op.Facts, refFact{Label: "Headers", Value: append(joined(names, ", "), text("; "), anchorLink("shared", text(sharedTitle)), text(" says when to send each"))})
	}
}

// title is the name of h, and which way it is.
func (h refHeader) title() []refInline {
	if h.Way == "" {
		return []refInline{code(h.Name)}
	}
	return []refInline{code(h.Name), text(h.Way)}
}

// codesOfEach are the codes that each of several calls can answer.
func codesOfEach(ops []*refOp) []refCode {
	if len(ops) < 2 {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(ops[0].codes), func(c refCode) bool {
		return slices.ContainsFunc(ops, func(op *refOp) bool { return !slices.Contains(op.codes, c) })
	})
}

// errorRows is one row for each status, with its codes.
func errorRows(codes []refCode) []refAnswer {
	var rows []refAnswer
	for _, c := range codes {
		link := anchorLink("errors", code(c.code))
		if n := len(rows); n > 0 && rows[n-1].Status == c.status {
			rows[n-1].Body = append(rows[n-1].Body, text(", "), link)
			continue
		}
		rows = append(rows, refAnswer{Status: c.status, Body: []refInline{link}})
	}
	return rows
}

// headersOfSeveral are the headers that two calls or more take in the same way, by name and
// then the way of the most calls first.
func headersOfSeveral(ops []*refOp) []refHeader {
	type way struct {
		refParam
		calls int
	}
	var ways []way
	for _, op := range ops {
		for _, p := range op.Params {
			if i := slices.IndexFunc(ways, func(w way) bool { return w.sameHeader(p) }); i >= 0 {
				ways[i].calls++
			} else if p.In == "header" {
				ways = append(ways, way{p, 1})
			}
		}
	}
	slices.SortStableFunc(ways, func(a, b way) int { return cmp.Or(strings.Compare(a.Name, b.Name), b.calls-a.calls) })
	ways = slices.DeleteFunc(ways, func(w way) bool { return w.calls < 2 })
	out := make([]refHeader, len(ways))
	nth := 1
	for i, w := range ways {
		out[i].refParam = w.refParam
		if i == 0 || ways[i-1].Name != w.Name {
			nth = 1
			continue
		}
		nth++
		out[i].Way = fmt.Sprintf(" (%d)", nth)
	}
	return out
}

// sameHeader says whether p and q are one header that two calls take in the same way, but for
// whether a call needs it.
func (p refParam) sameHeader(q refParam) bool {
	q.Required = p.Required
	return p.In == "header" && reflect.DeepEqual(p, q)
}

// errors adds one row for each code the operations answer, naming its
// envelope variant where it declares a detail.
func (b *refBuilder) errors(root map[string]any) error {
	codes, _ := root[kwErrorCodes].(map[string]any)
	for _, c := range sortedKeys(codes) {
		e, err := object(codes[c], pointer("#/"+kwErrorCodes, c), "adapter", "no_effect", "pre_lookup", "remediation", "status")
		if err != nil {
			return err
		}
		row := refError{Status: fmt.Sprint(e["status"]), Code: c, NoEffect: yesNo(e["no_effect"] == true), PreLookup: yesNo(e["pre_lookup"] == true), Adapter: str(e, "adapter")}
		if row.Remediation, err = plain("code "+c+" Remediation", str(e, "remediation"), false); err != nil {
			return err
		}
		row.Body = []refInline{b.conceptRefText("envelope", "the error envelope")}
		if ref, ok := b.variants[c].(string); ok {
			s, _ := b.schemas[strings.TrimPrefix(ref, componentsRef)].(map[string]any)
			props, _ := s[kwProperties].(map[string]any)
			if d, _ := props[envelopeDetail].(map[string]any); d[kwRef] != nil {
				row.Body = b.typeRuns(map[string]any{kwRef: ref})
			}
		}
		b.page.Errors = append(b.page.Errors, row)
	}
	if len(b.page.Errors) > 0 {
		b.page.anchors["errors"] = true
	}
	return nil
}

// findings adds one row for each code that only an answer's findings hold.
func (b *refBuilder) findings(root map[string]any) error {
	codes, _ := root[kwFindings].(map[string]any)
	for _, c := range sortedKeys(codes) {
		e, err := object(codes[c], pointer("#/"+kwFindings, c), "adapter", "remediation")
		if err != nil {
			return err
		}
		row := refFinding{Code: c, Adapter: str(e, "adapter")}
		if row.Remediation, err = plain("code "+c+" Remediation", str(e, "remediation"), false); err != nil {
			return err
		}
		b.page.Findings = append(b.page.Findings, row)
	}
	if len(b.page.Findings) > 0 {
		b.page.anchors["findings"] = true
	}
	return nil
}

func (b *refBuilder) conceptRefText(id, label string) refInline {
	if a := camel("concept", id); b.page.anchors[a] {
		return anchorLink(a, text(label))
	}
	return text(label)
}

func (*refBuilder) reasons(op *refOp, m map[string]any, at string) error {
	rs, _ := m["x-reasons"].(map[string]any)
	for _, c := range sortedKeys(rs) {
		r, err := object(rs[c], pointer(at+"/x-reasons", c), "listed", "open")
		if err != nil {
			return err
		}
		var listed [][]refInline
		for _, l := range list(r, "listed") {
			listed = append(listed, []refInline{code(fmt.Sprint(l))})
		}
		runs := joined(listed, ", ")
		if r["open"] == true {
			others := "reasons not listed here"
			if len(listed) > 0 {
				others = ", and " + others
			}
			runs = append(runs, text(others))
		}
		op.Reasons = append(op.Reasons, refReason{Code: c, Reasons: runs})
	}
	return nil
}

func (b *refBuilder) shapes(map[string]any) error {
	for _, name := range sortedKeys(b.schemas) {
		s, _ := b.schemas[name].(map[string]any)
		shape := refShape{Anchor: camel("shape", name), Name: name}
		if _, ok := s[kwProperties]; ok {
			b.members("", s, &shape.Members)
			switch s[kwAddlProps] {
			case false:
				shape.Note = "A member not listed here is refused."
			case true:
				shape.Note = "An answer may carry members not listed here; a client ignores them."
			}
		} else {
			// The label keeps the Markdown paragraph from opening with a code
			// span, whose fence of three backticks would open a code block.
			shape.Type = append([]refInline{text("Type: ")}, b.typeRuns(s)...)
		}
		b.page.Shapes = append(b.page.Shapes, shape)
	}
	if len(b.page.Shapes) > 0 {
		b.page.anchors["shapes"] = true
	}
	return nil
}

// members flattens an object's members, an inline object's under a.b and
// an array's object items under a[].b, so no table nests.
func (b *refBuilder) members(prefix string, s map[string]any, out *[]refMember) {
	props, _ := s[kwProperties].(map[string]any)
	for _, name := range sortedKeys(props) {
		ms, _ := props[name].(map[string]any)
		path := prefix + name
		required := slices.Contains(list(s, kwRequired), any(name))
		*out = append(*out, refMember{Path: path, Required: yesNo(required), Type: b.typeRuns(ms), Constraints: constraintRuns(ms)})
		inner := unwrapNull(ms)
		if _, ok := inner[kwProperties]; ok {
			b.members(path+".", inner, out)
		}
		if items, ok := inner[kwItems].(map[string]any); ok {
			if items = unwrapNull(items); items[kwProperties] != nil {
				b.members(path+"[].", items, out)
			}
		}
	}
}

// walkSchema holds a schema and every schema inside it to the keywords the
// reference renders, its $refs to declared components and its string
// literals to the character rules.
func (b *refBuilder) walkSchema(v any, at string) error {
	s, err := object(v, at, schemaKeywords...)
	if err != nil {
		return err
	}
	err = cmp.Or(b.checkRef(s, at), checkLiterals(s, at))
	if err != nil {
		return err
	}
	if d, ok := s[kwDiscrim]; ok {
		dm, err := object(d, at+"/"+kwDiscrim, kwMapping, kwPropertyName)
		if err != nil {
			return err
		}
		mapping, _ := dm[kwMapping].(map[string]any)
		for _, k := range sortedKeys(mapping) {
			if err := b.walkSchema(map[string]any{kwRef: mapping[k]}, pointer(at+"/"+kwDiscrim+"/mapping", k)); err != nil {
				return err
			}
		}
	}
	return b.walkChildren(s, at)
}

// checkRef holds a schema's reference to the document's components, and its
// not to the empty schema, which the page words as never sent.
func (b *refBuilder) checkRef(s map[string]any, at string) error {
	if never, ok := s[kwNot]; ok {
		if _, err := object(never, at+"/"+kwNot); err != nil {
			return err
		}
	}
	ref, ok := s[kwRef].(string)
	if !ok {
		return nil
	}
	name, isComponent := strings.CutPrefix(ref, componentsRef)
	if _, declared := b.schemas[name]; !isComponent || !declared {
		return fmt.Errorf("wiregen: the reference finds $ref %q at %s, which names no component", ref, at)
	}
	return nil
}

// checkLiterals holds a schema's string literals to the character rules.
func checkLiterals(s map[string]any, at string) error {
	for _, k := range []string{kwConst, kwPattern, kwFormat, kwEncoding, kwDefault} {
		if t, ok := s[k].(string); ok {
			if _, err := plain("the document at "+at+"/"+k, t, true); err != nil {
				return err
			}
		}
	}
	return cmp.Or(checkWords(s, kwEnum, at), checkWords(s, kwOpenEnum, at))
}

func checkWords(s map[string]any, k, at string) error {
	for i, e := range list(s, k) {
		if t, ok := e.(string); ok {
			if _, err := plain("the document at "+pointer(at+"/"+k, strconv.Itoa(i)), t, true); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *refBuilder) walkChildren(s map[string]any, at string) error {
	props, _ := s[kwProperties].(map[string]any)
	for _, name := range sortedKeys(props) {
		if err := b.walkSchema(props[name], pointer(at+"/properties", name)); err != nil {
			return err
		}
	}
	for _, k := range []string{kwItems, "propertyNames", kwAddlProps} {
		if sub, ok := s[k].(map[string]any); ok {
			if err := b.walkSchema(sub, at+"/"+k); err != nil {
				return err
			}
		}
	}
	for _, k := range []string{kwAnyOf, kwOneOf} {
		for i, sub := range list(s, k) {
			if err := b.walkSchema(sub, pointer(at+"/"+k, strconv.Itoa(i))); err != nil {
				return err
			}
		}
	}
	return nil
}

// nullWrapped answers X when s is wiregen's nullable wrapper, anyOf [X, null].
func nullWrapped(s map[string]any) (map[string]any, bool) {
	if alts := list(s, kwAnyOf); len(alts) == 2 {
		if n, _ := alts[1].(map[string]any); len(n) == 1 && n[kwType] == schemaNull {
			x, _ := alts[0].(map[string]any)
			return x, true
		}
	}
	return nil, false
}

func unwrapNull(s map[string]any) map[string]any {
	if x, ok := nullWrapped(s); ok {
		return x
	}
	return s
}

// typeRuns renders a walked schema's type as text, a $ref as a link to its
// shape.
func (b *refBuilder) typeRuns(s map[string]any) []refInline {
	if ref, ok := s[kwRef].(string); ok {
		name := strings.TrimPrefix(ref, componentsRef)
		return []refInline{anchorLink(camel("shape", name), code(name))}
	}
	if inner, ok := nullWrapped(s); ok {
		return append(b.typeRuns(inner), text(" or null"))
	}
	switch {
	case s[kwNot] != nil:
		return []refInline{text("never sent")}
	case s[kwConst] != nil:
		return []refInline{code(literal(s[kwConst]))}
	case s[kwEnum] != nil:
		return enumRuns(list(s, kwEnum))
	case s[kwOpenEnum] != nil:
		return append(enumRuns(list(s, kwOpenEnum)), text(", or a value a later version adds"))
	case s[kwOneOf] != nil:
		return b.alternatives(s, kwOneOf)
	case s[kwAnyOf] != nil:
		return b.alternatives(s, kwAnyOf)
	}
	switch t := s[kwType].(type) {
	case string:
		return b.namedType(t, s)
	case []any:
		parts := make([][]refInline, 0, len(t))
		for _, e := range t {
			parts = append(parts, b.namedType(fmt.Sprint(e), s))
		}
		return joined(parts, " or ")
	}
	return []refInline{text("any JSON value")}
}

func enumRuns(vals []any) []refInline {
	parts := make([][]refInline, 0, len(vals))
	for _, v := range vals {
		parts = append(parts, []refInline{code(literal(v))})
	}
	return append([]refInline{text("one of ")}, joined(parts, ", ")...)
}

func (b *refBuilder) alternatives(s map[string]any, key string) []refInline {
	alts := list(s, key)
	parts := make([][]refInline, 0, len(alts))
	for _, alt := range alts {
		m, _ := alt.(map[string]any)
		parts = append(parts, b.typeRuns(m))
	}
	runs := append([]refInline{text("one of ")}, joined(parts, ", ")...)
	if d, ok := s[kwDiscrim].(map[string]any); ok {
		runs = append(runs, text(" by "), code(str(d, kwPropertyName)))
	}
	return runs
}

func (b *refBuilder) namedType(t string, s map[string]any) []refInline {
	switch {
	case t == schemaArray:
		items, _ := s[kwItems].(map[string]any)
		return append([]refInline{text("array of ")}, b.typeRuns(items)...)
	case t == schemaObject && s[kwProperties] == nil:
		if ap, ok := s[kwAddlProps].(map[string]any); ok {
			runs := append([]refInline{text("map of string to ")}, b.typeRuns(ap)...)
			if pn, ok := s["propertyNames"].(map[string]any); ok && pn[kwPattern] != nil {
				runs = append(runs, text(", keys matching "), code(literal(pn[kwPattern])))
			}
			return runs
		}
	}
	return []refInline{text(t)}
}

// constraintRuns renders a schema's bounds and annotations as one run.
func constraintRuns(s map[string]any) []refInline {
	s = unwrapNull(s)
	var parts [][]refInline
	rng := func(lo, hi any, unit string) {
		switch {
		case lo != nil && hi != nil && literal(lo) == literal(hi):
			parts = append(parts, []refInline{text("exactly "), code(literal(lo)), text(unit)})
		case lo != nil && hi != nil:
			parts = append(parts, []refInline{code(literal(lo)), text(" to "), code(literal(hi)), text(unit)})
		case lo != nil:
			parts = append(parts, []refInline{text("at least "), code(literal(lo)), text(unit)})
		case hi != nil:
			parts = append(parts, []refInline{text("at most "), code(literal(hi)), text(unit)})
		}
	}
	rng(s["minimum"], s["maximum"], "")
	if s[maxBytesKeyword] != nil || s[minBytesKeyword] != nil {
		rng(s[minBytesKeyword], s[maxBytesKeyword], " bytes")
	} else {
		rng(s[kwMinLength], s[kwMaxLength], " characters")
	}
	rng(s["minItems"], s["maxItems"], " items")
	if s[kwUniqueItems] == true {
		parts = append(parts, []refInline{text("unique items")})
	}
	if s[kwWriteOnly] == true {
		parts = append(parts, []refInline{text("a secret, sent and never answered")})
	}
	for _, k := range []struct{ key, label string }{{kwPattern, "pattern "}, {kwFormat, "format "}, {kwEncoding, "encoding "}, {kwDefault, "default "}} {
		if v, ok := s[k.key]; ok {
			parts = append(parts, []refInline{text(k.label), code(literal(v))})
		}
	}
	return joined(parts, "; ")
}

// prose parses a description and converts it to blocks whose headings sit
// base ranks under the page's h1.
func (b *refBuilder) prose(field string, kind mdKind, src string, base int) ([]refBlock, error) {
	blocks, err := parseMarkdown(field, kind, src)
	if err != nil {
		return nil, err
	}
	src = strings.ReplaceAll(src, "\r\n", "\n")
	out := make([]refBlock, 0, len(blocks))
	for _, blk := range blocks {
		switch blk.kind {
		case mdParagraph:
			out = append(out, refBlock{Kind: "p", Inline: b.inlines(field, src, blk.inline)})
		case mdHeading:
			out = append(out, refBlock{Kind: "h", Level: base + blk.level, Inline: b.inlines(field, src, blk.inline), who: field})
		case mdBulletList, mdOrderedList:
			items := make([][]refInline, 0, len(blk.items))
			for _, it := range blk.items {
				items = append(items, b.inlines(field, src, it))
			}
			kind := "ul"
			if blk.kind == mdOrderedList {
				kind = "ol"
			}
			out = append(out, refBlock{Kind: kind, Items: items})
		case mdCodeBlock:
			out = append(out, refBlock{Kind: "pre", Code: strings.Join(blk.code, "\n"), Info: blk.info})
		}
	}
	return out, nil
}

func (b *refBuilder) inlines(field, src string, nodes []mdInline) []refInline {
	out := make([]refInline, 0, len(nodes))
	for _, n := range nodes {
		switch n.kind {
		case mdText:
			out = append(out, text(n.text))
		case mdSoftBreak:
			out = append(out, refInline{Kind: inlineBreak})
		case mdCode:
			out = append(out, code(n.text))
		case mdEmph:
			out = append(out, refInline{Kind: inlineEm, Children: b.inlines(field, src, n.children)})
		case mdStrong:
			out = append(out, refInline{Kind: inlineStrong, Children: b.inlines(field, src, n.children)})
		case mdLink:
			if anchor, ok := strings.CutPrefix(n.target, "#"); ok {
				b.links = append(b.links, refLink{field: field, src: src, anchor: anchor})
			}
			out = append(out, refInline{Kind: inlineLink, Href: n.target, Children: b.inlines(field, src, n.children)})
		case mdAutolink:
			out = append(out, refInline{Kind: inlineLink, Href: n.text, Children: []refInline{text(n.text)}})
		}
	}
	return out
}

// checkLinks refuses a prose link to an anchor the page does not hold,
// naming the link's target in the field's text.
func (b *refBuilder) checkLinks(map[string]any) error {
	for _, l := range b.links {
		if b.page.anchors[l.anchor] {
			continue
		}
		p := &mdParser{field: l.field, src: l.src}
		off := max(strings.Index(l.src, "](#"+l.anchor+")")+2, 0)
		return p.errAt(off, fmt.Sprintf("the link names #%s, which the page does not hold", l.anchor), "link to an anchor of the page, such as #conceptEnvelope")
	}
	return nil
}
