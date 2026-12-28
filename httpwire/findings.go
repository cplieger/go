package httpwire

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire/internal/wirelink"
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
	// Range is the limit a value with the code range is outside of.
	Range  *EnvelopeRange `json:"range,omitempty"`
	Code   errcode.Code   `json:"code,omitempty"`
	Closed []ClosedValue  `json:"closed,omitempty"`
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
	stored any // as whole leaves it, nil for something new
	sent   any
	ep     *Endpoint // the row of the request, nil outside one
	types  []reflect.Type
	faults []errcode.Field // what the types refused of a check's body
	found  []finding
	closed []closing
	warns  []errcode.Code
	wrong  string // the rule's first mistake, as it is logged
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

// comparedAs writes a list that was never made as an empty one, since a type
// that holds no pointer to it means the same by both.
var comparedAs = jsonv2.JoinOptions(answerOptions, jsonv2.FormatNilSliceAsNull(false))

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
	if f.sent, err = plainOf(sent); err == nil && stored != nil {
		f.stored, err = plainOf(*stored)
	}
	f.sent, f.stored = whole(f.sent, f.types[0], false), whole(f.stored, f.types[0], true)
	if err != nil {
		f.mistake("a value of a rule cannot be written as JSON", "error_type", errType(err))
		return f
	}
	rule(f, sent)
	return f
}

// plainOf is v as the API writes it, read back.
func plainOf(v any) (any, error) {
	b, err := jsonv2.Marshal(v, comparedAs)
	if err != nil {
		return nil, err
	}
	return plainJSON(b)
}

// whole is v, a value of t as plainOf reads it, with each member that was left
// out for being empty put back, since left out and empty are one. A secret is
// only there or not: comparing its text would tell whether a guess was right.
// One that is stored counts as left out, so that sending one is a change.
func whole(v any, t reflect.Type, stored bool) any {
	if t == nil {
		return v
	}
	t, _ = through(t, jsonshape.SideWrite)
	if IsSecret(t) {
		if stored || v == nil || v == "" {
			return nil
		}
		return "sent"
	}
	switch in := v.(type) {
	case []any:
		for i := range in {
			in[i] = whole(in[i], elemOf(reachable(t, jsonshape.SideWrite)), stored)
		}
	case map[string]any:
		wholeMembers(in, reachable(t, jsonshape.SideWrite), stored)
	}
	return v
}

func wholeMembers(in map[string]any, t reflect.Type, stored bool) {
	if kindOf(t) == reflect.Map {
		for key := range in {
			in[key] = whole(in[key], t.Elem(), stored)
		}
		return
	}
	for name, m := range membersOf(t, in) {
		if _, there := in[name]; !there {
			_, in[name], _ = memberPlace(m).asSent(reflect.Zero(m.t).Interface())
		}
		in[name] = whole(in[name], m.t, stored)
	}
}

// membersOf is the members of struct t, and those of the case that in, a value
// of a union, names.
func membersOf(t reflect.Type, in map[string]any) map[string]jsonMember {
	if kindOf(t) != reflect.Struct {
		return nil
	}
	own := jsonMembers(t)
	if u, ok := methodOf[unioned](t); ok {
		tag, cases := u.Cases()
		if name, _ := in[tag].(string); kindOf(cases[name]) == reflect.Struct {
			own = maps.Clone(own)
			maps.Copy(own, jsonMembers(cases[name]))
		}
	}
	return own
}

func plainJSON(b []byte) (v any, err error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	err = dec.Decode(&v)
	return v, err
}

func (f *Findings) mistake(msg string, args ...any) {
	f.wrong = cmp.Or(f.wrong, fmt.Sprint(append([]any{msg + ": "}, args...)...))
	f.log("httpwire: a rule cannot be used, and its request fails: "+msg, args...)
}

// Refuse refuses what stands in field, a path of the body as a refused save
// names it. An entry of a map is its key in brackets, whatever the key is: one
// that no path can hold, such as /config, is answered at the map.
//
// restsOn names every field the finding rests on, field itself among them
// where it does. When none of them has changed since the thing was stored,
// the finding was there before: it then warns, so that a rule which is new
// after an update stops nobody from changing something else. A finding that
// names nothing always stands, also when nobody has touched field.
func (f *Findings) Refuse(field string, code errcode.Code, restsOn ...string) {
	if of, _, ok := f.finding(code, field, restsOn); ok {
		f.found = append(f.found, of)
	}
}

// RefuseRange refuses what stands in field for being outside of limit, as a
// type with a Range does. A limit that stored data may break belongs here,
// since a type is held before the rule runs.
func (f *Findings) RefuseRange(field string, limit errcode.Range, restsOn ...string) {
	of, _, ok := f.finding(errcode.FieldRange, field, restsOn)
	switch {
	case !ok:
	case !limit.Valid():
		f.mistake("it refuses with a limit that no answer can carry", "field", shape(field))
	default:
		of.limit = &limit
		f.found = append(f.found, of)
	}
}

// Close closes value of field, or of field's entries where that is a list,
// so that nobody chooses it. Where it was sent, it is refused as Refuse
// does. Close only what this caller could choose from, since the answer
// names it.
func (f *Findings) Close(field string, value any, code errcode.Code, restsOn ...string) {
	of, steps, ok := f.finding(code, field, restsOn)
	if !ok {
		return
	}
	at, _ := placeIn(f.types[0], steps)
	b, shut, err := at.asSent(value)
	switch {
	case err != nil:
		f.mistake("a closed value cannot be written as JSON", "field", shape(field), "error_type", errType(err))
		return
	case !at.takes(value):
		f.mistake("it closes a value that the field cannot have", "field", shape(field))
		return
	}
	if of.at == field {
		f.closed = append(f.closed, closing{b, of})
	}
	sent, there := valueAt(f.sent, steps)
	entries, _ := sent.([]any)
	// Where a key holds brackets itself, a path can be read in two ways, so what
	// is not found may still have been sent.
	unsure := !there && of.at != field && strings.Count(field[len(of.at):], "[") > 1
	if unsure || there && reflect.DeepEqual(sent, shut) || slices.ContainsFunc(entries, func(e any) bool { return reflect.DeepEqual(e, shut) }) {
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

// finding is what a rule says of field, and the steps to it. ok is false where
// it cannot be answered: its code is none of the row's own or of errcode's, or a
// field is none of the body. A finding left out would show an open form for a
// save that is refused.
func (f *Findings) finding(code errcode.Code, field string, restsOn []string) (of finding, steps []step, ok bool) {
	if f.ep != nil && !slices.Contains(FieldCodes(), code) && !slices.Contains(ownCodes(f.ep), code) {
		f.mistake("it refuses with a code that is none of the row's own", "field", shape(field))
		return of, nil, false
	}
	of = finding{code: code, restOn: slices.Clone(restsOn)}
	for i, path := range append([]string{field}, restsOn...) {
		at, to, ok := f.named(path)
		switch {
		case !ok:
			f.mistake("it names a field the body does not have", "field", shape(path))
			return of, nil, false
		case i == 0:
			of.at, steps = at, to
		default:
			of.restOn[i-1] = at
		}
	}
	return of, steps, true
}

// named is path as an answer can name it, and the steps it says. Where the key
// of an entry is one that no path can hold, that is the entry's map, by which
// the binder names it too.
func (f *Findings) named(path string) (at string, steps []step, ok bool) {
	at, steps = path, stepsOf(path)
	for strings.Contains(at, "[#") || !(errcode.Field{Path: at, Code: errcode.FieldRequired}).Valid() || !f.leads(steps) {
		i := strings.LastIndexByte(at, '[')
		if i < 0 {
			return "", nil, false
		}
		at = at[:i]
		steps = stepsOf(at)
	}
	if at == path {
		return at, steps, true
	}
	p, _ := placeIn(f.types[0], steps)
	end := strings.LastIndexByte(path, ']')
	if t, _ := through(p.t, jsonshape.SideWrite); t.Kind() != reflect.Map || end < len(at) {
		return "", nil, false
	}
	steps = append(append(steps, step{path[len(at)+1 : end], true}), stepsOf(strings.TrimPrefix(path[end+1:], "."))...)
	return at, steps, f.leads(steps)
}

// leads reports whether steps lead to a field of the rule's value and of the
// row's Request.
func (f *Findings) leads(steps []step) bool {
	return !slices.ContainsFunc(f.types, func(t reflect.Type) bool { _, ok := placeIn(t, steps); return !ok })
}

// shape is path for a log line, up to the first entry of a map, whose key is the
// sender's own text and may be a secret in the wrong place.
func shape(path string) string {
	for at := 0; ; {
		i := strings.IndexByte(path[at:], '[')
		if i < 0 {
			return path
		}
		at += i + 1
		n := max(strings.IndexByte(path[at:], ']'), 0)
		if _, err := strconv.ParseUint(path[at:at+n], 10, 31); err != nil {
			return path[:at] + "]"
		}
		at += n
	}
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
// or rests on one, which the rule got as empty. For an entry named by its
// place, #3, it got the whole map so.
func (f *Findings) faulty(of finding) bool {
	return slices.ContainsFunc(f.faults, func(x errcode.Field) bool {
		at, _, _ := strings.Cut(x.Path, "[#")
		return within(of.at, at) || slices.ContainsFunc(of.restOn, func(r string) bool { return within(r, at) || within(at, r) })
	})
}

// within reports whether at is the field at outer or one inside it.
func within(at, outer string) bool {
	rest, ok := strings.CutPrefix(at, outer)
	return ok && (rest == "" || rest[0] == '.' || rest[0] == '[')
}

// before reports whether nothing of rests on has changed. A list or a map
// counts as one value, so what rests on an entry rests on all of them, and so
// does a value of any form.
func (f *Findings) before(of finding) bool {
	return !f.isNew && len(of.restOn) > 0 && !slices.ContainsFunc(of.restOn, func(at string) bool {
		steps := stepsOf(at)
		p, _ := placeIn(f.types[0], steps)
		steps = steps[:p.depth]
		if i := slices.IndexFunc(steps, func(s step) bool { return s.entry }); i >= 0 {
			steps = steps[:i]
		}
		was, had := valueAt(f.stored, steps)
		is, has := valueAt(f.sent, steps)
		return had != has || !reflect.DeepEqual(was, is)
	})
}

var errRule = errors.New("httpwire: a rule of the app made a mistake, as logged before this")

// Refusal is the save's answer: an invalid_body that names each field, nil
// when nothing stands against the request.
func (f *Findings) Refusal() error {
	if f.wrong != "" {
		return errRule
	}
	stand, _ := f.judged()
	if len(stand) == 0 {
		return nil
	}
	e := &Error{Code: CodeInvalidBody, Message: wirelink.BrokenRule}
	for _, of := range stand {
		e.Fields = append(e.Fields, errcode.Field{Path: of.at, Code: of.code, Range: of.limit})
	}
	return e
}

// Answer is the check's answer.
func (f *Findings) Answer() (Checked, error) {
	if f.wrong != "" {
		return Checked{}, errRule
	}
	stand, warn := f.judged()
	out := Checked{Fields: map[string]CheckedField{}, Warnings: append([]CheckedWarning{}, warn...)}
	for _, of := range stand {
		out.Fields[of.at] = CheckedField{Code: of.code, Range: envelopeRange(of.limit)}
	}
	for _, x := range f.faults {
		out.Fields[x.Path] = CheckedField{Code: x.Code, Range: envelopeRange(x.Range)}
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
			name, rest, _ := strings.Cut(path[1:], "]")
			all = append(all, step{name, true})
			path = strings.TrimPrefix(rest, ".")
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

// place is what steps lead to in a type: the value's own type, and whether
// its member writes it inside a string.
type place struct {
	t      reflect.Type
	depth  int // how many steps the types know, the rest being below a value of any form
	quoted bool
}

func memberPlace(m jsonMember) place {
	return place{t: m.t, quoted: m.QuotedOn(jsonshape.SideWrite)}
}

// asSent is v as the member at p carries it, and that to compare with what
// whole answers.
func (p place) asSent(v any) (b json.RawMessage, plain any, err error) {
	b, err = jsonv2.Marshal(v, answerOptions)
	if err == nil {
		plain, err = plainOf(v)
	}
	if err == nil && p.quoted {
		plain = string(b)
		b, err = json.Marshal(string(b))
	}
	return b, whole(plain, p.t, false), err
}

// takes reports whether v can be a value of p, or an entry of the list there.
// A secret has none that an answer may name.
func (p place) takes(v any) bool {
	b, err := jsonv2.Marshal(v, answerOptions)
	fits := func(t reflect.Type) bool {
		return t != nil && json.Unmarshal(b, reflect.New(t).Interface()) == nil
	}
	t, _ := through(p.t, jsonshape.SideWrite)
	return err == nil && !IsSecret(t) && (fits(p.t) || fits(elemOf(t)))
}

// placeIn is where steps lead to in a t, false where t has no such field.
// Below a value of any form every step leads somewhere. An entry of a set has
// no place, since the binder sorts it.
func placeIn(t reflect.Type, steps []step) (p place, ok bool) {
	if len(steps) == 0 {
		return place{t: t}, true
	}
	t, _ = through(t, jsonshape.SideWrite)
	if t.Kind() == reflect.Interface || t == rawMessageType {
		return place{t: t}, true
	}
	t = reachable(t, jsonshape.SideWrite)
	s := steps[0]
	switch {
	case !s.entry:
		for _, m := range membersNamed(t, s.name) {
			if p, ok = placeIn(m.t, steps[1:]); ok {
				p.quoted = p.quoted || len(steps) == 1 && m.QuotedOn(jsonshape.SideWrite)
				break
			}
		}
	case kindOf(t) == reflect.Map:
		p, ok = placeIn(t.Elem(), steps[1:])
	default:
		if e := entryIn(t, s.name); e != nil {
			p, ok = placeIn(e, steps[1:])
		}
	}
	p.depth++
	return p, ok
}

// membersNamed is the members of struct t of that name: those of the cases of
// a union first, which t may hold in any form, then its own.
func membersNamed(t reflect.Type, name string) (all []jsonMember) {
	if kindOf(t) != reflect.Struct {
		return nil
	}
	if u, ok := methodOf[unioned](t); ok {
		_, cases := u.Cases()
		for _, of := range slices.Sorted(maps.Keys(cases)) {
			if m, ok := jsonMembers(cases[of])[name]; ok {
				all = append(all, m)
			}
		}
	}
	if m, ok := jsonMembers(t)[name]; ok {
		all = append(all, m)
	}
	return all
}

// entryIn is the type of the entry at index in list t, nil for none.
func entryIn(t reflect.Type, index string) reflect.Type {
	i, err := strconv.ParseUint(index, 10, 31)
	if err != nil || elemOf(t) == nil || isSet(t) || t.Kind() == reflect.Array && int(i) >= t.Len() {
		return nil
	}
	return t.Elem()
}

// valueAt is the value steps lead to in v, plain JSON, and whether there is
// one.
func valueAt(v any, steps []step) (any, bool) {
	for _, s := range steps {
		switch in := v.(type) {
		case map[string]any:
			of, ok := in[s.name]
			if !ok {
				return nil, false
			}
			v = of
		case []any:
			i, err := strconv.Atoi(s.name)
			if err != nil || i < 0 || i >= len(in) {
				return nil, false
			}
			v = in[i]
		default:
			return nil, false
		}
	}
	return v, true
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
	in, _ := valueAt(v, steps[:len(steps)-1])
	switch in := in.(type) {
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
	check := Endpoint{
		Name: ep.Name + "." + checkVerb, Checks: ep.Name, Method: http.MethodPost, Path: ep.Path + "/" + checkVerb, Kind: JSON,
		Summary:     "Check " + ep.Name,
		Description: "Takes what " + ep.Name + " takes and saves nothing. It answers which fields that call would refuse, which values cannot be chosen now, and what it warns of.",
		Params:      ep.Params, Query: ep.Query, Headers: ep.Headers, Request: ep.Request, MaxBody: ep.MaxBody, Held: ep.Held,
		Response: reflect.TypeFor[Checked](), Access: access, Adapter: ep.Adapter,
		Codes: slices.Clone(ep.Codes), Owners: slices.Clone(ep.Owners), Warns: slices.Clone(ep.Warns),
	}
	own := ownCodes(&check)
	for code, set := range ep.Reasons {
		if slices.Contains(own, code) {
			if check.Reasons == nil {
				check.Reasons = map[errcode.Code]ReasonSet{}
			}
			check.Reasons[code] = set
		}
	}
	return check
}
