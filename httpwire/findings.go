package httpwire

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire/jsonshape"
)

// checkVerb ends the name of the row that Derive makes for a row with a
// Check, and its path.
const checkVerb = "check"

// Checked is what a check answers: what the save would refuse, which values
// cannot be chosen, and what it warns of.
type Checked struct {
	// Fields are by the path a refused save names them with, such as
	// sites[2].address.
	Fields   map[string]CheckedField `json:"fields"`
	Warnings []CheckedWarning        `json:"warnings"`
}

// CheckedField is one field of a check. The save would refuse exactly where
// some field has a Code.
type CheckedField struct {
	Range  *CheckedRange `json:"range,omitempty"`
	Code   errcode.Code  `json:"code,omitempty"`
	Closed []ClosedValue `json:"closed,omitempty"`
}

// CheckedRange is the limit a value with the code range is outside of, as in
// a refused save.
type CheckedRange struct {
	Min *int64            `json:"min,omitempty"`
	Max *int64            `json:"max,omitempty"`
	Of  errcode.RangeUnit `json:"of"`
}

// ClosedValue is a value of a field that cannot be chosen now, or an entry
// that a list cannot take, and why.
type ClosedValue struct {
	Value json.RawMessage `json:"value"`
	Code  errcode.Code    `json:"code"`
}

// CheckedWarning stops no save. Field is set where the save would refuse,
// had anything the finding rests on been changed.
type CheckedWarning struct {
	Code  errcode.Code `json:"code"`
	Field string       `json:"field,omitempty"`
}

// BindCheck binds the check of the row save, which sets Check. h finds the
// thing and asks whether this caller may change it as the save's handler
// does, and answers Findings.Answer of the same rule.
func BindCheck[P, Q, B, H any](save string, h Handler[P, Q, B, H, Checked]) Binding {
	return Bind(save+"."+checkVerb, h)
}

// Findings is what a rule of the app has against a request. FindingsOf hands
// one to the rule, and the save and its check each read it in their own way.
type Findings struct {
	log    func(msg string, args ...any)
	stored any // as the API writes it, nil for something new
	sent   any
	ep     *Endpoint // the row of the request, nil outside one
	types  []reflect.Type
	faults []errcode.Field // what the types refused of a check's body
	found  []finding
	closed []closing
	warns  []errcode.Code
	wrong  bool // the rule made a mistake, which is logged
	isNew  bool
}

type finding struct {
	limit  *errcode.Range // what a FieldRange is outside of
	at     string
	code   errcode.Code
	restOn []string
}

type closing struct {
	value json.RawMessage
	finding
}

// FindingsOf runs rule on sent, what a request asks to save. stored is what
// is stored now, nil for something new. rule is a plain function that asks
// nobody, and the save runs it in its transaction: Refusal is then its
// answer. The check runs it alone and answers Answer.
//
// On a check rule also runs while fields are still missing or wrong. It gets
// such a field as if it were empty, and what it says of it is dropped.
func FindingsOf[T any](ctx context.Context, stored *T, sent T, rule func(*Findings, T)) *Findings {
	f := &Findings{log: slog.Default().Error, types: []reflect.Type{reflect.TypeFor[T]()}, isNew: stored == nil}
	if s := scopeOf(ctx); s != nil {
		f.ep, f.faults = s.ep, s.faults
		f.log = func(msg string, args ...any) {
			s.api.log().ErrorContext(ctx, msg, append(args, attrRow, s.ep.Name)...)
		}
		if s.ep.Request != nil && s.ep.Request != f.types[0] {
			f.types = append(f.types, s.ep.Request)
		}
	}
	var err error
	if f.sent, err = written(sent, sentSecrets); err == nil && stored != nil {
		f.stored, err = written(*stored, storedSecrets)
	}
	if err != nil {
		f.mistake("a value of a rule cannot be written as JSON", "error_type", errType(err))
		return f
	}
	rule(f, sent)
	return f
}

// A secret counts as changed when one was sent.
var (
	sentSecrets = secretsAs(func(s secretText) string {
		if s.IsZero() {
			return jsonNull
		}
		return `"sent"`
	})
	storedSecrets = secretsAs(func(secretText) string { return jsonNull })
)

// written is v as the API writes it, read back as plain JSON.
func written(v any, secrets jsonv2.Options) (any, error) {
	var b bytes.Buffer
	if err := jsonv2.MarshalWrite(&b, v, answerOptions, secrets); err != nil {
		return nil, err
	}
	return plainJSON(b.Bytes())
}

func plainJSON(b []byte) (v any, err error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	err = dec.Decode(&v)
	return v, err
}

func (f *Findings) mistake(msg string, args ...any) {
	f.wrong = true
	f.log("httpwire: a rule cannot be used, and its request fails: "+msg, args...)
}

// Refuse refuses what stands in field, a path of the body as a refused save
// names it.
//
// restsOn names every field the finding rests on, field itself among them
// where it does. When none of them has changed since the thing was stored,
// the finding was there before: it then warns, so that a rule which is new
// after an update stops nobody from changing something else. A finding that
// names nothing always stands, also when nobody has touched field.
func (f *Findings) Refuse(field string, code errcode.Code, restsOn ...string) {
	if f.takes(code, field, restsOn) {
		f.found = append(f.found, finding{at: field, code: code, restOn: restsOn})
	}
}

// RefuseRange refuses what stands in field for being outside of limit, as a
// type with a Range does. A limit that stored data may break belongs here,
// since a type is held before the rule runs.
func (f *Findings) RefuseRange(field string, limit errcode.Range, restsOn ...string) {
	switch {
	case !f.takes(errcode.FieldRange, field, restsOn):
	case !limit.Valid():
		f.mistake("it refuses with a limit that no answer can carry", "field", shape(field))
	default:
		f.found = append(f.found, finding{limit: &limit, at: field, code: errcode.FieldRange, restOn: restsOn})
	}
}

// Close closes value of field, or of field's entries where that is a list,
// so that nobody chooses it. Where it was sent, it is refused as Refuse
// does. Close only what this caller could choose from, since the answer
// names it.
func (f *Findings) Close(field string, value any, code errcode.Code, restsOn ...string) {
	if !f.takes(code, field, restsOn) {
		return
	}
	at, _ := placeIn(f.types[0], stepsOf(field))
	b, shut, err := at.asSent(value)
	sent := valueAt(f.sent, stepsOf(field))
	if err == nil && sent == nil {
		// A member that is left out where it is empty has its empty value.
		_, sent, err = at.asSent(reflect.Zero(at.t).Interface())
	}
	if err != nil {
		f.mistake("a closed value cannot be written as JSON", "field", shape(field), "error_type", errType(err))
		return
	}
	of := finding{at: field, code: code, restOn: restsOn}
	f.closed = append(f.closed, closing{b, of})
	entries, isList := sent.([]any)
	if reflect.DeepEqual(sent, shut) || isList && slices.ContainsFunc(entries, func(e any) bool { return reflect.DeepEqual(e, shut) }) {
		f.found = append(f.found, of)
	}
}

// Warn warns of something that stops no save. code is one of the row's
// Warns.
func (f *Findings) Warn(code errcode.Code) {
	if f.ep != nil && !slices.Contains(f.ep.Warns, code) {
		f.mistake("it warns with a code outside the row's Warns", "code_bytes", len(code))
		return
	}
	f.warns = append(f.warns, code)
}

// takes reports whether a finding can be answered: its code is one of the
// row's own or of errcode's, and each field is one of the body. A finding
// left out would show an open form for a save that is refused.
func (f *Findings) takes(code errcode.Code, field string, restsOn []string) bool {
	if f.ep != nil && !slices.Contains(fieldCodes, code) && !slices.Contains(ownCodes(f.ep), code) {
		f.mistake("it refuses with a code that is none of the row's own", "field", shape(field))
		return false
	}
	for _, at := range append([]string{field}, restsOn...) {
		valid := errcode.Field{Path: at, Code: errcode.FieldRequired}.Valid()
		if !valid || slices.ContainsFunc(f.types, func(t reflect.Type) bool { _, ok := placeIn(t, stepsOf(at)); return !ok }) {
			f.mistake("it names a field the body does not have", "field", shape(at))
			return false
		}
	}
	return true
}

// shape is path for a log line: a key of a map is the sender's own text, which
// may be a secret in the wrong place, so its entry has no name.
func shape(path string) string {
	var b strings.Builder
	for _, s := range stepsOf(path) {
		_, err := strconv.Atoi(s.name)
		switch {
		case s.entry && err == nil:
			b.WriteString("[" + s.name + "]")
		case s.entry:
			b.WriteString("[]")
		case b.Len() > 0:
			b.WriteString("." + s.name)
		default:
			b.WriteString(s.name)
		}
	}
	return b.String()
}

// fieldCodes are the codes of a field that errcode gives every app.
var fieldCodes = []errcode.Code{
	errcode.FieldMalformed, errcode.FieldRequired, errcode.FieldUnknown, errcode.FieldEnum,
	errcode.FieldUnion, errcode.FieldRange, errcode.FieldPattern, errcode.FieldDuplicate,
}

// judged is the findings that stand, the first of each field, and those that
// were there before. What the types refused is not among them.
func (f *Findings) judged() (stand []finding, warn []CheckedWarning) {
	for _, code := range f.warns {
		warn = append(warn, CheckedWarning{Code: code})
	}
	for _, of := range f.found {
		switch {
		case f.faulty(of):
		case f.before(of):
			warn = append(warn, CheckedWarning{Code: of.code, Field: of.at})
		case !slices.ContainsFunc(stand, func(o finding) bool { return o.at == of.at }):
			stand = append(stand, of)
		}
	}
	return stand, slices.Compact(warn)
}

// faulty reports whether of speaks of a field whose value the types refused,
// or rests on one, which the rule got as empty.
func (f *Findings) faulty(of finding) bool {
	return slices.ContainsFunc(f.faults, func(x errcode.Field) bool {
		return within(of.at, x.Path) || slices.ContainsFunc(of.restOn, func(r string) bool { return within(r, x.Path) || within(x.Path, r) })
	})
}

// within reports whether at is the field at outer or one inside it.
func within(at, outer string) bool {
	rest, ok := strings.CutPrefix(at, outer)
	return ok && (rest == "" || rest[0] == '.' || rest[0] == '[')
}

// before reports whether nothing of rests on has changed. A list counts as
// one value, so what rests on an entry rests on its list.
func (f *Findings) before(of finding) bool {
	return !f.isNew && len(of.restOn) > 0 && !slices.ContainsFunc(of.restOn, func(at string) bool {
		steps := stepsOf(at)
		if i := slices.IndexFunc(steps, func(s step) bool { return s.entry }); i >= 0 {
			steps = steps[:i]
		}
		return !reflect.DeepEqual(filled(valueAt(f.stored, steps)), filled(valueAt(f.sent, steps)))
	})
}

// filled is v with each empty list as null, which Go writes for one that was
// never made.
func filled(v any) any {
	switch v := v.(type) {
	case []any:
		if len(v) == 0 {
			return nil
		}
		out := make([]any, len(v))
		for i := range v {
			out[i] = filled(v[i])
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for name := range v {
			out[name] = filled(v[name])
		}
		return out
	}
	return v
}

var errRule = errors.New("httpwire: a rule of the app made a mistake, as logged before this")

// Refusal is the save's answer: an invalid_body that names each field, nil
// when nothing stands against the request.
func (f *Findings) Refusal() error {
	if f.wrong {
		return errRule
	}
	stand, _ := f.judged()
	if len(stand) == 0 {
		return nil
	}
	e := &Error{Code: CodeInvalidBody, Message: "the request breaks a rule of this app"}
	for _, of := range stand {
		e.Fields = append(e.Fields, errcode.Field{Path: of.at, Code: of.code, Range: of.limit})
	}
	return e
}

// Answer is the check's answer.
func (f *Findings) Answer() (Checked, error) {
	if f.wrong {
		return Checked{}, errRule
	}
	stand, warn := f.judged()
	out := Checked{Fields: map[string]CheckedField{}, Warnings: append([]CheckedWarning{}, warn...)}
	for _, of := range stand {
		out.Fields[of.at] = checkedField(of.code, of.limit)
	}
	for _, x := range f.faults {
		out.Fields[x.Path] = checkedField(x.Code, x.Range)
	}
	for _, c := range f.closed {
		// What is closed is said also of a field that is still empty.
		if f.faulty(finding{restOn: c.restOn}) {
			continue
		}
		at := out.Fields[c.at]
		at.Closed = append(at.Closed, ClosedValue{Value: c.value, Code: c.code})
		out.Fields[c.at] = at
	}
	return out, nil
}

func checkedField(code errcode.Code, limit *errcode.Range) CheckedField {
	c := CheckedField{Code: code}
	if limit != nil {
		c.Range = &CheckedRange{Min: limit.Min, Max: limit.Max, Of: limit.Of}
	}
	return c
}

// step is one step of a field's path: a member, or an entry of a list or a
// map.
type step struct {
	name  string
	entry bool
}

// stepsOf reads path in errcode's grammar. A path that is none has steps no
// type follows.
func stepsOf(path string) (all []step) {
	for path != "" {
		if path[0] == '[' {
			end := closingBracket(path)
			all = append(all, step{path[1:end], true})
			path = strings.TrimPrefix(path[min(end+1, len(path)):], ".")
			continue
		}
		end := strings.IndexAny(path, ".[")
		if end < 0 {
			return append(all, step{name: path})
		}
		all = append(all, step{name: path[:end]})
		path = strings.TrimPrefix(path[end:], ".")
	}
	return all
}

// closingBracket is where the entry path begins with ends: at the first ]
// that a path can go on after, since a map's key may hold one.
func closingBracket(path string) int {
	for i := 1; i < len(path); i++ {
		if path[i] == ']' && (i+1 == len(path) || path[i+1] == '.' || path[i+1] == '[') {
			return i
		}
	}
	return len(path)
}

// place is what steps lead to in a type: the value's own type, and whether
// its member writes it inside a string.
type place struct {
	t      reflect.Type
	quoted bool
}

// asSent is v as the member at p carries it, and that read back.
func (p place) asSent(v any) (b json.RawMessage, plain any, err error) {
	if b, err = jsonv2.Marshal(v, answerOptions); err == nil && p.quoted {
		b, err = json.Marshal(string(b))
	}
	if err == nil {
		plain, err = plainJSON(b)
	}
	return b, plain, err
}

// placeIn is where steps lead to in a t, false where t has no such field.
// Below a value of any form every step leads somewhere. An entry of a set has
// no place, since the binder sorts it.
func placeIn(t reflect.Type, steps []step) (p place, ok bool) {
	for _, s := range steps {
		p.quoted = false
		if t, _ = through(t, jsonshape.SideWrite); t.Kind() == reflect.Interface {
			return place{t: t}, true
		}
		t = reachable(t, jsonshape.SideWrite)
		switch {
		case !s.entry:
			t, p.quoted = memberIn(t, s.name)
		case kindOf(t) == reflect.Map:
			t = t.Elem()
		default:
			t = entryIn(t, s.name)
		}
		if t == nil {
			return place{}, false
		}
	}
	p.t = t
	return p, len(steps) > 0
}

// memberIn is the member name of struct t, looked for in the cases of a union
// too, whose members t may hold as they were sent.
func memberIn(t reflect.Type, name string) (of reflect.Type, quoted bool) {
	if kindOf(t) != reflect.Struct {
		return nil, false
	}
	if u, ok := methodOf[unioned](t); ok {
		_, cases := u.Cases()
		for _, c := range cases {
			if m, ok := jsonMembers(c)[name]; ok {
				return m.t, m.QuotedOn(jsonshape.SideWrite)
			}
		}
	}
	m, ok := jsonMembers(t)[name]
	if !ok {
		return nil, false
	}
	return m.t, m.QuotedOn(jsonshape.SideWrite)
}

// entryIn is the type of the entry at index in list t, nil for none.
func entryIn(t reflect.Type, index string) reflect.Type {
	i, err := strconv.ParseUint(index, 10, 31)
	if err != nil || elemOf(t) == nil || isSet(t) || t.Kind() == reflect.Array && int(i) >= t.Len() {
		return nil
	}
	return t.Elem()
}

// valueAt is the value steps lead to in v, plain JSON, and nil where there is
// none.
func valueAt(v any, steps []step) any {
	for _, s := range steps {
		switch in := v.(type) {
		case map[string]any:
			v = in[s.name]
		case []any:
			i, err := strconv.Atoi(s.name)
			if err != nil || i < 0 || i >= len(in) {
				return nil
			}
			v = in[i]
		default:
			return nil
		}
	}
	return v
}

// withoutFaults is b, the body of a check, read as t with every field its
// types refuse left empty, an entry of a list in its place, and those fields.
// ok is false where that cannot be: for a fault of the body as a whole, of a
// member it does not take, or of a field no answer can name, which the check
// refuses as the save does.
func withoutFaults(t reflect.Type, b []byte) (v any, faults []errcode.Field, ok bool) {
	body, err := plainJSON(b)
	_, w, _ := walkAs(t, b, jsonshape.SideRead)
	faults = writable(w.out)
	if err != nil || len(faults) != len(w.out) {
		return nil, nil, false
	}
	for _, f := range w.out {
		if f.Path == "" || f.Code == errcode.FieldUnknown {
			return nil, nil, false
		}
		empty(body, stepsOf(f.Path))
	}
	b, err = json.Marshal(body)
	ptr := reflect.New(t)
	if err != nil || json.Unmarshal(b, ptr.Interface()) != nil {
		return nil, nil, false
	}
	sortSets(ptr.Elem())
	return ptr.Elem().Interface(), faults, true
}

// empty takes the value steps lead to out of v. An entry that a path names by
// its place, #3, is the sender's own name, so its whole map goes.
func empty(v any, steps []step) {
	if i := slices.IndexFunc(steps, func(s step) bool { return s.entry && strings.HasPrefix(s.name, "#") }); i >= 0 {
		steps = steps[:i]
	}
	if len(steps) == 0 {
		return
	}
	last := steps[len(steps)-1]
	switch in := valueAt(v, steps[:len(steps)-1]).(type) {
	case map[string]any:
		delete(in, last.name)
	case []any:
		if i, err := strconv.Atoi(last.name); err == nil && i >= 0 && i < len(in) {
			in[i] = nil
		}
	}
}

// checks adds the check of each row that has one, after the adapters' rows
// are in, and lets the row answer invalid_body from its handler.
func (c *tableChecker) checks() {
	for i := range c.t.Endpoints {
		ep := &c.t.Endpoints[i]
		if p := c.checkProblem(ep); p != "" {
			c.fail("%s: %s", rowAt(ep), p)
			continue
		}
		if !ep.Check {
			continue
		}
		if !slices.Contains(ep.Codes, CodeInvalidBody) {
			ep.Codes = append(ep.Codes, CodeInvalidBody)
		}
		c.guardReadsOn(ep.Name, ep.Name+"."+checkVerb)
		c.t.Endpoints = append(c.t.Endpoints, checkOf(ep))
	}
}

// guardReadsOn lets each guard header the guard reads on the row from be read
// on the row also too.
func (c *tableChecker) guardReadsOn(from, also string) {
	for _, h := range c.t.GuardHeaders {
		for u := range h.Uses {
			if slices.Contains(h.Uses[u].Rows, from) {
				h.Uses[u].Rows = append(h.Uses[u].Rows, also)
			}
		}
	}
}

func (c *tableChecker) checkProblem(ep *Endpoint) string {
	switch {
	case ep.Checks != "":
		return "Checks is Derive's to set, on the row it makes for a row with a Check"
	case !ep.Check && len(ep.Warns) > 0:
		return "Warns is set only on a row with a Check"
	case !ep.Check:
		return ""
	case !isWrite(ep.Method):
		return "a Check is of a row that writes"
	case ep.Kind != JSON || ep.Request == nil:
		return "a Check is of a JSON row with a Request, whose fields it speaks of"
	case ep.SetsCredential:
		return "a row that signs a principal in or out has no Check, which would try a password"
	case c.t.AdmittedBy(ep) != "":
		return "its adapter decides who may call it, so it has no Check"
	}
	for i, code := range ep.Warns {
		if !isCode(string(code)) || slices.Contains(ep.Warns[:i], code) {
			return fmt.Sprintf("Warns names %q, which is no code or is named twice", code)
		}
	}
	return ""
}

// checkOf is the check of ep: it takes the same request from the same
// callers, with no key, no tag and no fresh sign-in, since it saves nothing.
func checkOf(ep *Endpoint) Endpoint {
	access := cloneAccess(ep.Access)
	access.RecentAuth = 0
	return Endpoint{
		Name: ep.Name + "." + checkVerb, Checks: ep.Name, Method: http.MethodPost, Path: ep.Path + "/" + checkVerb, Kind: JSON,
		Summary:     "Check " + ep.Name,
		Description: "Takes what " + ep.Name + " takes and saves nothing. It answers which fields that call would refuse, which values cannot be chosen now, and what it warns of.",
		Params:      ep.Params, Query: ep.Query, Headers: ep.Headers, Request: ep.Request, MaxBody: ep.MaxBody, Held: ep.Held,
		Response: reflect.TypeFor[Checked](), Access: access, Adapter: ep.Adapter,
		Codes: slices.Clone(ep.Codes), Owners: slices.Clone(ep.Owners), Warns: slices.Clone(ep.Warns),
	}
}
