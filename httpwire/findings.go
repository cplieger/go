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
	"math"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/core/errcode"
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

// FindingsAt is the status of the answer that has the Findings of ep: 200 where
// that is a [Checked] or a struct which embeds one, else 400.
func FindingsAt(ep *Endpoint) int {
	checked, t := reflect.TypeFor[Checked](), ep.Response
	if t == checked {
		return http.StatusOK
	}
	if t != nil && t.Kind() == reflect.Struct {
		for f := range t.Fields() {
			if f.Anonymous && f.Type == checked {
				return http.StatusOK
			}
		}
	}
	return http.StatusBadRequest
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

// CheckedWarning stops no save. Field is where it stands: at what the save would refuse, had
// anything the finding rests on been changed, or at what a library warns of, such as a field
// by which the save deletes something.
type CheckedWarning struct {
	Code  errcode.Code `json:"code"`
	Field string       `json:"field,omitempty"`
	// Count is how many things the warning is about, where the rule says it, and OldestAt
	// when the oldest of them began.
	Count    int32     `json:"count,omitzero"`
	OldestAt time.Time `json:"oldest_at,omitzero"`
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
	in     *scope          // of the row, nil outside one
	ctx    context.Context // of the request, for its log lines
	stored any             // as whole leaves it, nil for something new
	sent   any
	ep     *Endpoint // the row of the request, nil outside one
	types  []reflect.Type
	faults []errcode.Field // what the types refused of a check's body
	found  []finding
	closed []closing
	warns  []CheckedWarning
	wrong  string // the rule's first mistake, for a test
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

// comparedAs writes a list or a map that was never made as an empty one, since
// a type that holds no pointer to it means the same by both.
var comparedAs = jsonv2.JoinOptions(answerOptions, jsonv2.FormatNilSliceAsNull(false), jsonv2.FormatNilMapAsNull(false))

// FindingsOf runs rule on sent, what a request asks to save. stored is what
// is stored now, nil for something new. rule is a plain function that asks
// nobody, and the save runs it in its transaction: Refusal is then its
// answer. The check runs it alone and answers Answer.
//
// On a check rule also runs while fields are still missing or wrong. It gets
// such a field as if it were empty, and what it says of it is dropped.
func FindingsOf[T any](ctx context.Context, stored *T, sent T, rule func(*Findings, T)) *Findings {
	f := &Findings{ctx: context.Background(), types: []reflect.Type{reflect.TypeFor[T]()}, isNew: stored == nil}
	if s := scopeOf(ctx); s != nil {
		f.in, f.ctx = s, ctx
		if !s.detached {
			f.ep, f.faults = s.ep, s.faults
		}
		if f.ep != nil && f.ep.Request != nil && f.ep.Request != f.types[0] {
			f.types = append(f.types, f.ep.Request)
		}
	}
	var err error
	if f.sent, err = plainOf(sent); err == nil && stored != nil {
		f.stored, err = plainOf(*stored)
	}
	f.sent, f.stored = whole(f.sent, f.types[0], false), whole(f.stored, f.types[0], true)
	if err != nil {
		f.mistake("httpwire.rule.value_unwritable", "a value of a rule cannot be written as JSON", "", "detail", "A value that a rule is to judge cannot be written as JSON, so the rule answers an error in place of its findings.", "error_type", errType(err))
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
		x, there := in[name]
		switch {
		case there:
			x = readAs(x, jsonMembers(t)[name].t, m.t)
		case m.Omittable:
			_, x, _ = memberPlace(m).asSent(reflect.Zero(m.t).Interface())
		default:
			// It stands behind an embedded pointer that is nil.
			continue
		}
		in[name] = whole(x, m.t, stored)
	}
}

// readAs is x, which a union holds in a member of type own, as its case has it
// in one of type t: held as raw JSON, one value can be written in two ways.
func readAs(x any, own, t reflect.Type) any {
	if own == t {
		return x
	}
	b, err := json.Marshal(x)
	v := reflect.New(t)
	if err != nil || json.Unmarshal(b, v.Interface()) != nil {
		return x
	}
	if y, err := plainOf(v.Elem().Interface()); err == nil {
		return y
	}
	return x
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

// mistake fails the request and logs the line name. wrong and path are for a
// test alone, since a path can hold the text of the sender.
func (f *Findings) mistake(name, wrong, path string, args ...any) {
	f.wrong = cmp.Or(f.wrong, strings.TrimSpace(wrong+" "+path))
	log := slog.Default()
	if f.in != nil {
		log, args = f.in.api.log(), append(args, attrRow, f.in.ep.Name)
	}
	log.ErrorContext(f.ctx, name, args...)
}

// Refuse refuses what stands in field, a path of the body as a refused save
// names it. What it says of an entry of a map is answered at the map, but where
// the app knows the keys, as numbers or by their Values: any other key is the
// sender's own text. So is a finding below a value of any form.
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
		f.mistake("httpwire.rule.limit_invalid", "it refuses with a limit that no answer can carry", field, "detail", "A rule refuses with a limit that no answer can carry, so the rule answers an error in place of its findings: give RefuseRange a valid errcode.Range.", "field", of.at)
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
	of, at, ok := f.finding(code, field, restsOn)
	if !ok {
		return
	}
	b, shut, err := at.asSent(value)
	switch {
	case err != nil:
		f.mistake("httpwire.rule.closed_unwritable", "a closed value cannot be written as JSON", field, "detail", "A rule closes a value that cannot be written as JSON, so the rule answers an error in place of its findings.", "field", of.at, "error_type", errType(err))
		return
	case of.at != field:
		f.mistake("httpwire.rule.closed_unnameable", "it closes a value where no answer can name it, which Refuse can refuse", field, "detail", "A rule closes a value in a place that no answer can name, so the rule answers an error in place of its findings: use Refuse there.", "field", of.at)
		return
	case !at.takes(value):
		f.mistake("httpwire.rule.closed_impossible", "it closes a value that the field cannot have", field, "detail", "A rule closes a value that the field cannot have, so the rule answers an error in place of its findings.", "field", of.at)
		return
	}
	f.closed = append(f.closed, closing{b, of})
	sent, there := valueAt(f.sent, stepsOf(field))
	entries, _ := sent.([]any)
	if there && reflect.DeepEqual(sent, shut) || slices.ContainsFunc(entries, func(e any) bool { return reflect.DeepEqual(e, shut) }) {
		f.found = append(f.found, of)
	}
}

// Unfinished reports whether a field of the request is still missing or wrong,
// which only a check gets to see. A judge that needs the whole of it, such as a
// store's own, then waits.
func (f *Findings) Unfinished() bool { return len(f.faults) > 0 }

// Warn warns of something that stops no save. code is one of the row's
// Warns.
func (f *Findings) Warn(code errcode.Code) { f.warn(CheckedWarning{Code: code}) }

// WarnCount is Warn of something that concerns n things, such as the passkeys
// that stop working. None is no warning.
func (f *Findings) WarnCount(code errcode.Code, n int) {
	if n > 0 {
		f.warn(CheckedWarning{Code: code, Count: int32(min(n, math.MaxInt32))})
	}
}

func (f *Findings) warn(w CheckedWarning) {
	if f.ep != nil && !slices.Contains(f.ep.Warns, w.Code) {
		f.mistake("httpwire.rule.warning_undeclared", "it warns with a code outside the row's Warns", string(w.Code), "detail", "A rule warns with a code that the Warns of the row do not list, so the rule answers an error in place of its findings: declare the warning you mean there.", "code_bytes", len(w.Code))
		return
	}
	f.warns = append(f.warns, w)
}

// finding is what a rule says of field, and what stands there. ok is false where
// it cannot be answered: its code is none of the row's own or of errcode's, or a
// field is none of the body. A finding left out would show an open form for a
// save that is refused.
func (f *Findings) finding(code errcode.Code, field string, restsOn []string) (of finding, p place, ok bool) {
	if f.ep != nil && !f.knows(code) {
		f.mistake("httpwire.rule.code_undeclared", "it refuses with a code that is none of the row's own", string(code), "detail", "A rule refuses with a code that it may not use, so the rule answers an error in place of its findings: use a field code of errcode, or a code from the Codes or the Owners of the row.", "code_bytes", len(code))
		return of, p, false
	}
	of = finding{code: code, restOn: slices.Clone(restsOn)}
	for i, path := range append([]string{field}, restsOn...) {
		at, to, ok := f.named(path)
		switch {
		case !ok:
			attr, value := attrCode, any(code)
			if !f.knows(code) {
				attr, value = "code_bytes", len(code)
			}
			f.mistake("httpwire.rule.field_unknown", "it names a field the body does not have", path, "detail", "A rule names a field that the body does not have, so the rule answers an error in place of its findings: below is how far its path is known.", attr, value, "below", at)
			return of, p, false
		case i == 0:
			of.at, p = at, to
		}
	}
	return of, p, true
}

// knows reports whether code is a field code or one of the row's own. Any other
// can be free text.
func (f *Findings) knows(code errcode.Code) bool {
	return slices.Contains(FieldCodes(), code) || f.ep != nil && slices.Contains(ownCodes(f.ep), code)
}

// named is path as far as the types of the body know it, and what stands there.
// It ends where the text of the sender begins, which can hold a dot or a bracket
// of its own, or a secret in the wrong place. ok is false where a type knows no
// such field.
func (f *Findings) named(path string) (at string, p place, ok bool) {
	steps := stepsOf(path)
	for i, t := range f.types {
		to, leads := placeIn(t, f.sent, steps)
		if i == 0 {
			at, p, ok = "", to, true
			if to.depth > 0 {
				at = path[:steps[to.depth-1].end]
			}
		}
		ok = ok && leads
	}
	return at, p, ok && errcode.Field{Path: at, Code: errcode.FieldRequired}.Valid()
}

// judged is the findings that stand, the first of each field, and those that
// were there before. What the types refused is not among them.
func (f *Findings) judged() (stand []finding, warn []CheckedWarning) {
	warn = slices.Clone(f.warns)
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
		at, _, _ := f.named(x.Path)
		return within(of.at, at) || slices.ContainsFunc(of.restOn, func(r string) bool { return within(r, at) || within(at, r) })
	})
}

// within reports whether at is the field at outer or one inside it.
func within(at, outer string) bool {
	rest, ok := strings.CutPrefix(at, outer)
	return ok && (rest == "" || rest[0] == '.' || rest[0] == '[')
}

// before reports whether nothing of rests on has changed.
func (f *Findings) before(of finding) bool {
	return !f.isNew && len(of.restOn) > 0 && !slices.ContainsFunc(of.restOn, func(at string) bool { return !f.unchanged(at) })
}

// unchanged reports whether the field at path is as it is stored. A list counts
// as one value, since its entries have no name of their own, and so does a
// value of any form. An entry of a map is looked at by itself.
func (f *Findings) unchanged(path string) bool {
	steps := stepsOf(path)
	first := slices.IndexFunc(steps, func(s step) bool { return s.entry })
	if first < 0 {
		at, _, _ := f.named(path)
		steps, first = stepsOf(at), len(stepsOf(at))
	}
	was, had := valueAt(f.stored, steps[:first])
	is, has := valueAt(f.sent, steps[:first])
	if f.mapEntry(steps, first) {
		x, there := valueAt(was, steps[first:])
		y, too := valueAt(is, steps[first:])
		if there || too {
			return there == too && reflect.DeepEqual(x, y)
		}
	}
	return had == has && reflect.DeepEqual(was, is)
}

// mapEntry reports whether steps lead at first into an entry of a map, and from
// there, through further maps, to a field that its type has. A key can hold what
// a path reads as further steps, and those lead nowhere.
func (f *Findings) mapEntry(steps []step, first int) bool {
	t, v := f.types[0], f.sent
	if first == len(steps) {
		return false
	}
	for {
		of, ok := placeIn(t, v, steps[:first])
		if !ok || of.depth != first {
			return false
		}
		if first == len(steps) {
			return true
		}
		if t, _ = through(of.t, jsonshape.SideWrite); t.Kind() != reflect.Map {
			return false
		}
		t, v, steps = t.Elem(), nil, steps[first+1:]
		if first = slices.IndexFunc(steps, func(s step) bool { return s.entry }); first < 0 {
			first = len(steps)
		}
	}
}

// FieldsRefused is the fields of v that v's types refuse, nil for none: for a value that
// came to the app by another way than a request, such as a file or its own store. An entry of
// a map has the name of its key, as in "[nas].hours", which an answer cannot always carry
// ([errcode.Field.Valid]). A pointer that is nil counts as left out. The error says that no
// request could have v at all.
func FieldsRefused(v any) (errcode.FieldErrors, error) {
	b, err := jsonv2.Marshal(v, comparedAs)
	if err != nil {
		return nil, err
	}
	w := &boundWalk{side: jsonshape.SideRead, apps: true}
	if _, err = walkWith(w, reflect.TypeOf(v), b); len(w.out) == 0 {
		return nil, err
	}
	if slices.ContainsFunc(w.out, func(f errcode.Field) bool { return f.Path == "" }) {
		return nil, cmp.Or(err, errNoField)
	}
	return w.out, nil
}

var errNoField = errors.New("httpwire: the value as a whole is not what its type takes")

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
// map, and where it ends in the path.
type step struct {
	name  string
	end   int
	entry bool
}

// stepsOf reads path in errcode's grammar. A path that is none has steps no
// type follows.
func stepsOf(path string) (all []step) {
	for at := 0; at < len(path); {
		s := step{entry: path[at] == '['}
		if s.entry {
			s.name, _, _ = strings.Cut(path[at+1:], "]")
			s.end = min(at+len(s.name)+2, len(path))
		} else {
			s.name = path[at:]
			if n := strings.IndexAny(s.name, ".["); n >= 0 {
				s.name = s.name[:n]
			}
			s.end = at + len(s.name)
		}
		all = append(all, s)
		at = s.end
		if at < len(path) && path[at] == '.' {
			at++
		}
	}
	return all
}

// place is what steps lead to in a type: the value's own type, and whether
// its member writes it inside a string.
type place struct {
	t      reflect.Type
	depth  int // how many steps lead there, fewer than all where the types end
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
// Where a secret stands, none is one that an answer may name.
func (p place) takes(v any) bool {
	b, err := jsonv2.Marshal(v, answerOptions)
	fits := func(t reflect.Type) bool {
		return t != nil && json.Unmarshal(b, reflect.New(t).Interface()) == nil
	}
	t, _ := through(p.t, jsonshape.SideWrite)
	return err == nil && !holdsSecret(t) && (fits(p.t) || fits(elemOf(t)))
}

// placeIn is where steps lead to in v, a t, and false where t has no such
// field. They end early at a value of any form and at a map whose keys the app
// does not know. An entry of a set has no place, since the binder sorts it.
func placeIn(t reflect.Type, v any, steps []step) (p place, ok bool) {
	if len(steps) == 0 {
		return place{t: t}, true
	}
	to, _ := through(t, jsonshape.SideWrite)
	s := steps[0]
	if to.Kind() == reflect.Interface || to == rawMessageType || to.Kind() == reflect.Map && s.entry && !known(to.Key(), s.name) {
		return place{t: t}, true
	}
	next := membersAt(reachable(to, jsonshape.SideWrite), s, v)
	inside, _ := valueAt(v, steps[:1])
	for _, m := range next {
		if p, ok = placeIn(m.t, inside, steps[1:]); ok {
			p.quoted = p.quoted || len(steps) == 1 && m.QuotedOn(jsonshape.SideWrite)
			break
		}
	}
	if len(next) > 0 {
		p.depth++
	}
	return p, ok
}

// membersAt is what s can lead to in v, a t.
func membersAt(t reflect.Type, s step, v any) []jsonMember {
	if !s.entry {
		return membersNamed(t, s.name, v)
	}
	e := entryIn(t, s.name)
	if kindOf(t) == reflect.Map {
		e = t.Elem()
	}
	if e == nil {
		return nil
	}
	return []jsonMember{{t: e}}
}

// known reports whether the app itself words the key of a map, of type t.
func known(t reflect.Type, key string) bool {
	plan, _ := jsonshape.PlanKeyOf(t, jsonshape.SideRead)
	return ownKeys(plan, t, jsonshape.SideRead) && understood(t, jsonshape.SideRead, key)
}

// membersNamed is the members of that name in v, a struct t: those of the case
// of a union that v is, or of any while v says none, which t may hold in any
// form, then its own.
func membersNamed(t reflect.Type, name string, v any) (all []jsonMember) {
	if kindOf(t) != reflect.Struct {
		return nil
	}
	if u, ok := methodOf[unioned](t); ok {
		tag, cases := u.Cases()
		names := slices.Sorted(maps.Keys(cases))
		if in, ok := v.(map[string]any); ok {
			if of, _ := in[tag].(string); cases[of] != nil {
				names = []string{of}
			}
		}
		for _, of := range names {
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

// checks adds the check of each row that has one, as every Socket row does,
// after the adapters' rows are in, and lets a save answer invalid_body from its
// handler.
func (c *tableChecker) checks() {
	for i := range c.t.Endpoints {
		ep := &c.t.Endpoints[i]
		if p := c.checkProblem(ep); p != "" {
			c.fail("%s: %s", rowAt(ep), p)
			continue
		}
		if ep.Kind == Socket {
			ep.Access.Passive = ep.Access.Class != Public
			c.guardReadsOn(ep.Name, ep.Name+"."+checkVerb)
			c.t.Endpoints = append(c.t.Endpoints, socketCheckOf(ep))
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
	case !ep.Check && len(ep.Warns) > 0 && FindingsAt(ep) != http.StatusOK:
		return "Warns is set only on a row with a Check, or one that answers a Checked"
	case !ep.Check:
		return warnsProblem(ep)
	case !isWrite(ep.Method):
		return "a Check is of a row that writes"
	case ep.Kind != JSON || ep.Request == nil:
		return "a Check is of a JSON row with a Request, whose fields it speaks of"
	case ep.SetsCredential:
		return "a row that signs a principal in or out has no Check, which would try a password"
	case c.t.AdmittedBy(ep) != "":
		return "its adapter decides who may call it, so it has no Check"
	}
	return warnsProblem(ep)
}

func warnsProblem(ep *Endpoint) string {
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
