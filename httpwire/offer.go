package httpwire

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire/jsonshape"
)

// ErrNotOffered is what a rule answers for a call that would change nothing
// on the thing, or never applies to it: the call is left out of its offers.
var ErrNotOffered = errors.New("httpwire: the call is not offered")

// Offer says how one call stands on one thing: open, with what the page
// needs for it (T, None where that is nothing), blocked by the refusal the
// call would answer, or not offered. OfferOf makes one, and OffersOf logs a
// zero one, which nobody made, and leaves it out.
type Offer[T any] struct {
	err   error
	v     T
	block BlockedOffer
	state offerState
}

type offerState uint8

const (
	offerUnset offerState = iota // no OfferOf made it
	notOffered
	offerOpen
	offerRefused // err is the rule's refusal, which OffersOf maps to a code
	offerBlocked // block is an offer read back
)

// BlockedOffer is why a call is blocked: its refusal's code, and the reason
// and the detail that refusal carries.
type BlockedOffer struct {
	Code   errcode.Code    `json:"blocked"`
	Reason string          `json:"reason,omitempty"`
	Detail json.RawMessage `json:"detail,omitempty"`
}

// OfferEnds is embedded in an offer's type when the offer ends at a known
// time: from At on the call answers Code. The zero value ends never.
type OfferEnds struct {
	At   time.Time    `json:"blocked_from,omitzero"`
	Code errcode.Code `json:"blocked,omitempty"`
}

var endsType = reflect.TypeFor[OfferEnds]()

// endsOf is the OfferEnds whose members v, what an open offer holds, writes as
// its own (heldProblem refuses one under a name), and the zero one for none.
func endsOf(v any) OfferEnds {
	for f, fv := range reflect.ValueOf(v).Fields() {
		if f.Type != endsType || !f.Anonymous && !f.IsExported() || f.Tag.Get("json") == "-" {
			continue
		}
		// The field itself is not exported where an alias embeds it.
		at, _ := reflect.TypeAssert[time.Time](fv.FieldByName("At"))
		return OfferEnds{At: at, Code: errcode.Code(fv.FieldByName("Code").String())}
	}
	return OfferEnds{}
}

// AskOffers is embedded in the Query of a row that answers a list of things
// with Offers: the handler fills them only when Offers is true.
type AskOffers struct {
	// Offers also asks what can be done with each thing now.
	Offers bool `json:"offers,omitempty"`
}

// OfferOf makes an offer from the two answers of the app's rule, the plain
// function that the call runs too before it acts: OfferOf(mergeRule(pull)).
func OfferOf[T any](v T, err error) Offer[T] {
	switch {
	case err == nil:
		return Offer[T]{v: v, state: offerOpen}
	case notOfferedAlone(err):
		return Offer[T]{state: notOffered}
	}
	return Offer[T]{err: err, state: offerRefused}
}

// notOfferedAlone reports whether err is ErrNotOffered, wrapped or not. One
// joined with another error is that error's, so no failure is lost.
func notOfferedAlone(err error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		if err == ErrNotOffered { //nolint:errorlint // errors.Is also finds it beside another error
			return true
		}
	}
	return false
}

// Held is what an open offer holds, and false for any other.
func (o Offer[T]) Held() (T, bool) { return o.v, o.state == offerOpen }

// Blocked is why an offer that Offers.Read answers is blocked, and false for
// any other.
func (o Offer[T]) Blocked() (BlockedOffer, bool) { return o.block, o.state == offerBlocked }

func (Offer[T]) holds() reflect.Type { return reflect.TypeFor[T]() }

func (o Offer[T]) stands() (state offerState, v any, err error) { return o.state, o.v, o.err }

func (o *Offer[T]) read(b []byte) error {
	var ends OfferEnds
	if err := json.Unmarshal(b, &ends); err != nil {
		return err
	}
	if ends.Code != "" && ends.At.IsZero() {
		o.state = offerBlocked
		return json.Unmarshal(b, &o.block)
	}
	o.state = offerOpen
	return json.Unmarshal(b, &o.v)
}

// Offers is what can be done with one thing now, a field of its answer: S is
// a struct whose every field is an Offer, tagged offer:"<row>" with the
// Table's row it speaks of. OffersOf fills it. It is an answer and never the
// lock: the call checks again. The field is tagged omitzero where a list
// holds the thing, since a list has its offers only when it is asked
// (AskOffers).
type Offers[S any] struct {
	list []json.RawMessage // nil where OffersOf filled none
}

func (Offers[S]) offersOf() reflect.Type { return reflect.TypeFor[S]() }

// IsZero reports whether o was never filled, for the omitzero option.
func (o Offers[S]) IsZero() bool { return o.list == nil }

// MarshalJSON writes o as a list of objects, each with the call's row name
// as its call. It refuses one that OffersOf never filled.
func (o Offers[S]) MarshalJSON() ([]byte, error) {
	if o.list == nil {
		return nil, errors.New("httpwire: Offers that OffersOf never filled; fill them, or leave them out with omitzero")
	}
	return json.Marshal(o.list)
}

// UnmarshalJSON keeps an answer's offers for Read.
func (o *Offers[S]) UnmarshalJSON(b []byte) error {
	list := []json.RawMessage{}
	if err := json.Unmarshal(b, &list); err != nil {
		return err
	}
	o.list = list
	return nil
}

// Read answers o's offers as S, a field for a call that is not offered at
// its zero value. It passes over a call S does not name, which a later
// version of the API may offer.
func (o Offers[S]) Read() (S, error) {
	var s S
	rows, err := offerRowsOf(reflect.TypeFor[Offers[S]]())
	if err != nil {
		return s, err
	}
	v := reflect.ValueOf(&s).Elem()
	for _, b := range o.list {
		var of struct {
			Call string `json:"call"`
		}
		if err := json.Unmarshal(b, &of); err != nil {
			return s, fmt.Errorf("httpwire: an offer: %w", err)
		}
		i := slices.IndexFunc(rows, func(r OfferRow) bool { return r.Call == of.Call })
		if i < 0 {
			continue
		}
		f, _ := reflect.TypeAssert[interface{ read(b []byte) error }](v.Field(i).Addr())
		if err := f.read(b); err != nil {
			return s, fmt.Errorf("httpwire: the offer of %s: %w", of.Call, err)
		}
	}
	return s, nil
}

// OffersOf answers what can be done with one thing, for the answer of the
// request ctx belongs to. A rule's refusal becomes the code that the call
// itself would answer, through the owners and the union of its row, with its
// reason and detail. An error that is none, or whose code is a failure of
// the server, is returned: the thing is then not answered as if nothing were
// wrong. A refusal outside the call's union is logged and its offer left
// out.
func OffersOf[S any](ctx context.Context, s S) (Offers[S], error) {
	sc := scopeOf(ctx)
	if sc == nil {
		return Offers[S]{}, errors.New("httpwire: OffersOf needs the context of a request the binder serves")
	}
	rows, err := offerRowsOf(reflect.TypeFor[Offers[S]]())
	if err != nil {
		return Offers[S]{}, err
	}
	out := Offers[S]{list: make([]json.RawMessage, 0, len(rows))}
	v := reflect.ValueOf(s)
	for i := range rows {
		o, _ := reflect.TypeAssert[offered](v.Field(i))
		b, err := sc.api.offer(ctx, rows[i].Call, o)
		if err != nil {
			return Offers[S]{}, err
		}
		if b != nil {
			out.list = append(out.list, b)
		}
	}
	return out, nil
}

// offer is o, the offer of the row call, as it is answered, nil when it is
// left out.
func (a *API) offer(ctx context.Context, call string, o offered) (json.RawMessage, error) {
	i := slices.IndexFunc(a.table.Endpoints, func(ep Endpoint) bool { return ep.Name == call })
	switch {
	case i < 0 && skipped(a.table, call):
		return nil, nil
	case i < 0:
		return nil, fmt.Errorf("httpwire: the offer of %s, which is no row of the table", call)
	}
	ep := &a.table.Endpoints[i]
	state, v, err := o.stands()
	switch state {
	case offerOpen:
		if end := endsOf(v); end.At.IsZero() != (end.Code == "") || end.Code != "" && (!slices.Contains(ep.Errors, end.Code) || !blocks(a.table.Catalog, ep, end.Code)) {
			a.log().ErrorContext(ctx, "httpwire: an offer is left out: it ends with no time, no code or a code its call does not answer", attrRow, call)
			return nil, nil
		}
	case offerUnset:
		a.log().ErrorContext(ctx, "httpwire: an offer is left out: no OfferOf made it; a call that is not offered has a rule answering ErrNotOffered", attrRow, call)
		return nil, nil
	case offerRefused:
		b, failed := a.blocked(ctx, ep, err)
		if b == nil || failed != nil {
			return nil, failed
		}
		v = b
	default:
		return nil, nil
	}
	return offerJSON(call, v)
}

// skipped reports whether call is a row of one of t's adapters that t does
// not serve, whose offers are left out.
func skipped(t *Table, call string) bool {
	return slices.ContainsFunc(t.Adapters, func(u AdapterUse) bool { return slices.Contains(u.Skip, call) })
}

// offerJSON is v's JSON object with call as its first member.
func offerJSON(call string, v any) (json.RawMessage, error) {
	head, err := json.Marshal(call)
	if err != nil {
		return nil, err
	}
	var held bytes.Buffer
	if err := jsonv2.MarshalWrite(&held, v, answerOptions); err != nil {
		return nil, fmt.Errorf("httpwire: the offer of %s: %w", call, err)
	}
	out := append([]byte(`{"call":`), head...)
	if held.Len() > len("{}") {
		out = append(out, ',')
	}
	return append(out, held.Bytes()[1:]...), nil
}

// blocked is why ep, whose rule answered err, is blocked: the code, reason
// and detail its own answer to err would carry. It is nil, logged, where that
// answer would be internal_error for a mistake of the app, and an error where
// err is no refusal or one of the server's failures.
func (a *API) blocked(ctx context.Context, ep *Endpoint, err error) (*BlockedOffer, error) {
	failed := fmt.Errorf("httpwire: the offer of %s: %w", ep.Name, err)
	c := a.table.Catalog
	leftOut := func(msg string, code errcode.Code) (*BlockedOffer, error) {
		a.log().ErrorContext(ctx, "httpwire: an offer is left out: "+msg, append([]any{attrRow, ep.Name}, c.codeAttr(code)...)...)
		return nil, nil
	}
	e, isErr := errors.AsType[*Error](err)
	if isErr && e == nil {
		return nil, fmt.Errorf("httpwire: the offer of %s: its rule refused with a nil *Error; declare the rule to return error", ep.Name)
	}
	if !isErr || !slices.Contains(ep.Errors, e.Code) {
		var own errcode.Code
		if isErr {
			own = e.Code
		}
		owned, outside := a.ownerError(ctx, markIn(ctx), ep, err)
		if owned == nil {
			wrong := c.graver(outside, own)
			if wrong == "" || c.serverFault(wrong) {
				return nil, failed
			}
			return leftOut("its rule refused with a code outside its row's union", wrong)
		}
		e = owned
	}
	if c.serverFault(e.Code) {
		return nil, failed
	}
	if !blocks(c, ep, e.Code) {
		return leftOut("its rule refused with a code that is not its handler's to answer", e.Code)
	}
	env, _ := c.envelope((&http.Request{}).WithContext(ctx), ep, e)
	if env.Code != e.Code {
		return leftOut("its rule's refusal cannot be written, as logged before this", e.Code)
	}
	return &BlockedOffer{Code: env.Code, Reason: env.Reason, Detail: env.Detail}, nil
}

// serverFault reports whether code answers a failure of the server.
func (c *Catalog) serverFault(code errcode.Code) bool {
	spec, _ := c.Lookup(code)
	return spec.Status >= http.StatusInternalServerError
}

// graver is b where a is none, or where b alone answers a failure of the
// server, and else a.
func (c *Catalog) graver(a, b errcode.Code) errcode.Code {
	if a == "" || c.serverFault(b) && !c.serverFault(a) {
		return b
	}
	return a
}

// blocks reports whether code, one of ep's union, can block an offer of ep:
// its handler can answer it, and it is no failure of the server. Codes the
// guard or the binder answers before the handler are the handler's only where
// the row lists them, and a 401 never is.
func blocks(c *Catalog, ep *Endpoint, code errcode.Code) bool {
	spec, _ := c.Lookup(code)
	switch {
	case spec.Status >= http.StatusInternalServerError || spec.Status == http.StatusUnauthorized:
		return false
	case slices.Contains(ownCodes(ep), code):
		return true
	}
	return !c.PreLookup(code) && !slices.Contains(typedStageCodes, code) && code != CodeMethodNotAllowed
}

// OfferCodes is every code of ep, a row of derived table t, that an offer of
// it can be blocked with, in the union's order.
func OfferCodes(t *Table, ep *Endpoint) []errcode.Code {
	var out []errcode.Code
	for _, code := range ep.Errors {
		if blocks(t.Catalog, ep, code) {
			out = append(out, code)
		}
	}
	return out
}

type (
	// offered is an Offer whatever it holds.
	offered interface {
		holds() reflect.Type
		stands() (state offerState, v any, err error)
	}
	// offering is an Offers whatever its struct is.
	offering interface{ offersOf() reflect.Type }
)

// OfferRow is one offer of an Offers' struct: its field, the row it speaks
// of, and the type of what it holds when it is open.
type OfferRow struct {
	Holds reflect.Type
	Field string
	Call  string
}

type offerRows struct {
	err  error
	rows []OfferRow
}

var offerRowsKept sync.Map // reflect.Type to offerRows

// OfferRows is every offer of t, an Offers, in field order, or why t's
// struct cannot be one. It answers nil for a type that is no Offers.
func OfferRows(t reflect.Type) ([]OfferRow, error) {
	rows, err := offerRowsOf(t)
	return slices.Clone(rows), err
}

func offerRowsOf(t reflect.Type) ([]OfferRow, error) {
	if t == nil || t.Kind() != reflect.Struct {
		return nil, nil
	}
	if v, ok := offerRowsKept.Load(t); ok {
		got, _ := v.(offerRows)
		return got.rows, got.err
	}
	var got offerRows
	if of, ok := exactOffers(t); ok {
		got.rows, got.err = readOfferRows(of)
	}
	offerRowsKept.Store(t, got)
	return got.rows, got.err
}

// exactOffers is S where t is exactly an Offers[S]: a struct that embeds one
// has its methods too, and is none.
func exactOffers(t reflect.Type) (reflect.Type, bool) {
	o, ok := plainly[offering](t)
	if !ok {
		return nil, false
	}
	return o.offersOf(), true
}

// plainly is the I of t's zero value where t is a struct that embeds
// nothing, so that its methods are its own.
func plainly[I any](t reflect.Type) (I, bool) {
	var none I
	if t.Kind() != reflect.Struct {
		return none, false
	}
	for f := range t.Fields() {
		if f.Anonymous {
			return none, false
		}
	}
	return reflect.TypeAssert[I](reflect.Zero(t))
}

func readOfferRows(s reflect.Type) ([]OfferRow, error) {
	if s.Kind() != reflect.Struct || s.Name() == "" || s.NumField() == 0 {
		return nil, fmt.Errorf("httpwire: Offers of %v, which is no named struct with a field for each call", s)
	}
	rows := make([]OfferRow, 0, s.NumField())
	for f := range s.Fields() {
		call := f.Tag.Get("offer")
		o, ok := plainly[offered](f.Type)
		switch {
		case !ok || f.Anonymous || !f.IsExported() || call == "":
			return nil, fmt.Errorf("httpwire: field %s of %v is no exported Offer with an offer tag naming its row", f.Name, s)
		case slices.ContainsFunc(rows, func(r OfferRow) bool { return r.Call == call }):
			return nil, fmt.Errorf("httpwire: %v offers %s twice", s, call)
		}
		if err := heldProblem(o.holds()); err != nil {
			return nil, fmt.Errorf("httpwire: field %s of %v holds %w", f.Name, s, err)
		}
		rows = append(rows, OfferRow{Field: f.Name, Call: call, Holds: o.holds()})
	}
	return rows, nil
}

// offerNames are the members an offer has beside what it holds.
var offerNames = []string{"call", "blocked", "blocked_from", "reason", "detail"}

// heldProblem says why t cannot be what an offer holds: its members stand
// beside the offer's own, which an embedded OfferEnds alone may set.
func heldProblem(t reflect.Type) error {
	c := jsonshape.CodecsOf(t)
	switch {
	case t.Kind() != reflect.Struct || c.Write != jsonshape.CodecKind || c.Read != jsonshape.CodecKind:
		return fmt.Errorf("%v, which is not written and read as a struct's members", t)
	case hasMethod[unioned](t):
		return fmt.Errorf("%v, whose Cases an offer does not tell; hold it in a member", t)
	case len(offersIn(t, jsonshape.SideWrite)) > 0:
		return fmt.Errorf("%v, which has offers of its own; hold what the page needs for the call alone", t)
	}
	members := jsonshape.Members(t)
	for _, name := range slices.Sorted(maps.Keys(members)) {
		at := members[name].Path
		// encoding/json reads a member's name in any case.
		own := slices.ContainsFunc(offerNames, func(n string) bool { return strings.EqualFold(n, name) })
		switch {
		case deref(t.FieldByIndex(at).Type) == endsType:
			return fmt.Errorf("%v, whose member %q is an OfferEnds; embed it with no name", t, name)
		case own && (len(at) != 2 || t.Field(at[0]).Type != endsType):
			return fmt.Errorf("%v, whose member %q is the offer's own; give it another name", t, name)
		}
	}
	return nil
}

// offers holds the Offers of ep's answers to the table: each names rows of
// it, one below a list is left out unless the Query asks (AskOffers), and a
// request and an event carry none.
func (c *tableChecker) offers(ep *Endpoint, at string) {
	c.noOffers(ep, at)
	listed := false
	for _, t := range append([]reflect.Type{ep.Response}, successTypes(ep)...) {
		if t == nil {
			continue
		}
		if _, ok := exactOffers(deref(t)); ok {
			c.fail("%s: %v is a whole answer; hold it in a field of the thing it is of", at, t)
			continue
		}
		for _, f := range offersIn(t, jsonshape.SideWrite) {
			listed = listed || f.listed
			c.offersOf(ep, at, f)
		}
	}
	switch _, asks := embedIndex(ep.Query, askType); {
	case listed && !asks:
		c.fail("%s: its answer lists things with an httpwire.Offers; embed httpwire.AskOffers in its Query, and fill them only when the caller asks", at)
	case asks && !listed:
		c.fail("%s: its Query embeds httpwire.AskOffers and its answer lists nothing with an httpwire.Offers", at)
	}
}

// noOffers refuses an Offers in ep's request and events.
func (c *tableChecker) noOffers(ep *Endpoint, at string) {
	for _, part := range []reflect.Type{ep.Request, ep.Query} {
		if len(offersIn(part, jsonshape.SideRead)) > 0 {
			c.fail("%s: %v holds an httpwire.Offers, which only an answer carries; give the request a type of its own", at, part)
		}
	}
	for i := range ep.Events {
		if len(offersIn(ep.Events[i].Data, jsonshape.SideWrite)) > 0 {
			c.fail("%s: event %q holds an httpwire.Offers, which only the answer of a request carries, since an event is sent outside one", at, ep.Events[i].Name)
		}
	}
}

// offersOf holds f, an Offers in an answer of ep, to the table's rows.
func (c *tableChecker) offersOf(ep *Endpoint, at string, f foundOffers) {
	rows, err := offerRowsOf(f.t)
	switch {
	case err != nil:
		c.fail("%s: %v", at, err)
	case f.pointed:
		c.fail("%s: %v is held by a pointer, whose nil nobody notices; hold it by value", at, f.t)
	case f.listed && !f.omits:
		c.fail("%s: %v is below a list and its field has no omitzero, so a list nobody asked for its offers does not encode", at, f.t)
	}
	if c.t.AdmittedBy(ep) != "" {
		c.fail("%s: %v is in the answer of a row its adapter admits, whose handler has no request of the binder to fill it for", at, f.t)
	}
	for _, r := range rows {
		if !slices.ContainsFunc(c.t.Endpoints, func(ep Endpoint) bool { return ep.Name == r.Call }) && !skipped(c.t, r.Call) {
			c.fail("%s: %v offers %q, which is no row of the table", at, f.t, r.Call)
		}
	}
}

var askType = reflect.TypeFor[AskOffers]()

// offerProblem refuses an Offer outside an Offers, which is written as an
// empty object, and a struct that embeds an Offers, whose JSON it then takes
// for its own.
func offerProblem(t reflect.Type) string {
	if t.Kind() != reflect.Struct {
		return ""
	}
	// Neither assertion calls a method, which a nil embedded pointer would
	// not survive.
	if _, ok := reflect.TypeAssert[offered](reflect.Zero(t)); ok {
		return fmt.Sprintf("type %s is or embeds an httpwire.Offer outside an httpwire.Offers, which no answer says; hold its struct as an Offers", t)
	}
	if _, exact := exactOffers(t); !exact {
		if _, ok := reflect.TypeAssert[offering](reflect.Zero(t)); ok {
			return fmt.Sprintf("type %s embeds an httpwire.Offers, whose JSON it takes for its own; hold it in a named field", t)
		}
	}
	return ""
}

// unfilled is the type of an Offers in v, an answer, that OffersOf never
// filled though it had to: one of a thing by itself, and with asked one of a
// thing in a list; nil for none.
func unfilled(v reflect.Value, asked bool) reflect.Type {
	return (&fillWalk{asked: asked, seen: map[fillPlace]bool{}}).walk(v)
}

// fillWalk reads the values an answer writes. seen holds each reference it
// followed, since a value may lead back to itself, which the encoder refuses.
// It takes no value as an interface but where reflect says it may, since a
// member can stand in an embedded struct whose type is not exported.
type fillWalk struct {
	seen  map[fillPlace]bool
	asked bool
}

type fillPlace struct {
	at     uintptr
	t      reflect.Type
	length int
}

func (w *fillWalk) walk(v reflect.Value) reflect.Type {
	if !v.IsValid() || !holdsOffers(v.Type()) {
		return nil
	}
	switch v.Kind() {
	case reflect.Struct:
		return w.object(v)
	case reflect.Array:
	default: // a pointer, a slice or a map, as only these lead to an Offers
		if v.IsNil() || w.again(v) {
			return nil
		}
	}
	switch {
	case v.Kind() == reflect.Pointer:
		return w.walk(v.Elem())
	case w.asked:
		return w.list(v)
	}
	return nil
}

func (w *fillWalk) list(v reflect.Value) reflect.Type {
	if v.Kind() == reflect.Map {
		for each := v.MapRange(); each.Next(); {
			if t := w.walk(each.Value()); t != nil {
				return t
			}
		}
		return nil
	}
	for i := range v.Len() {
		if t := w.walk(v.Index(i)); t != nil {
			return t
		}
	}
	return nil
}

func (w *fillWalk) again(v reflect.Value) bool {
	at := fillPlace{at: v.Pointer(), t: v.Type()}
	if v.Kind() == reflect.Slice {
		at.length = v.Len()
	}
	seen := w.seen[at]
	w.seen[at] = true
	return seen
}

func (w *fillWalk) object(v reflect.Value) reflect.Type {
	p := fillPlanOf(v.Type())
	if p.offers {
		if v.Field(0).IsNil() { // its list, as IsZero reads it
			return v.Type()
		}
		return nil
	}
	for _, m := range p.written(v) {
		// An embedded nil pointer promotes nothing.
		held, err := v.FieldByIndexErr(m.path)
		if err != nil || m.omits && leftOut(held) {
			continue
		}
		if t := w.walk(held); t != nil {
			return t
		}
	}
	return nil
}

// leftOut reports whether an omitzero option leaves v out.
func leftOut(v reflect.Value) bool {
	if v.CanInterface() {
		if z, ok := reflect.TypeAssert[interface{ IsZero() bool }](v); ok && v.Kind() != reflect.Pointer {
			return z.IsZero()
		}
	}
	return v.IsZero()
}

// fillPlan is where the values of a struct type lead to an Offers, worked out
// once for the type.
type fillPlan struct {
	cases   map[string][]fillMember // by the tag's value, of a union
	tag     []int
	members []fillMember
	offers  bool // the type is an Offers
	union   bool
}

type fillMember struct {
	name  string
	path  []int
	omits bool
}

var fillPlans sync.Map // reflect.Type to *fillPlan

func fillPlanOf(t reflect.Type) *fillPlan {
	if v, ok := fillPlans.Load(t); ok {
		p, _ := v.(*fillPlan)
		return p
	}
	p := readFillPlan(t)
	fillPlans.Store(t, p)
	return p
}

func readFillPlan(t reflect.Type) *fillPlan {
	if _, ok := exactOffers(t); ok {
		return &fillPlan{offers: true}
	}
	if _, ok := nullElem(t, jsonshape.SideWrite); ok {
		return readNullPlan(t)
	}
	p := &fillPlan{}
	all := jsonshape.Members(t)
	for _, name := range slices.Sorted(maps.Keys(all)) {
		held := t.FieldByIndex(all[name].Path).Type
		if !holdsOffers(held) {
			continue
		}
		// An Offers is never left out unseen: that is what the walk looks for.
		_, own := exactOffers(held)
		p.members = append(p.members, fillMember{name: name, path: all[name].Path, omits: all[name].Omittable && !own})
	}
	u, ok := methodOf[unioned](t)
	if !ok {
		return p
	}
	tag, cases := u.Cases()
	p.union, p.tag, p.cases = true, all[tag].Path, make(map[string][]fillMember, len(cases))
	for value, ct := range cases {
		carries := jsonshape.Members(ct)
		for _, m := range p.members {
			if _, ok := carries[m.name]; ok {
				p.cases[value] = append(p.cases[value], m)
			}
		}
	}
	return p
}

// readNullPlan reads t, a Null or a struct written as the one it embeds, as a
// union told apart by Valid.
func readNullPlan(t reflect.Type) *fillPlan {
	var at []int
	if _, ok := exactNull(t); !ok {
		owner, _ := codecOwner(t, jsonshape.SideWrite)
		if at, ok = embedIndex(t, owner); !ok {
			return &fillPlan{}
		}
		t = owner
	}
	under := func(name string) []int {
		f, _ := t.FieldByName(name)
		return append(slices.Clip(at), f.Index...)
	}
	return &fillPlan{union: true, tag: under("Valid"), cases: map[string][]fillMember{"true": {{path: under("V")}}}}
}

// written are the members that lead to an Offers and that v writes: all of
// them, or those of the case a union takes.
func (p *fillPlan) written(v reflect.Value) []fillMember {
	if !p.union {
		return p.members
	}
	tag, err := v.FieldByIndexErr(p.tag)
	if err != nil {
		return nil
	}
	if tag = reflect.Indirect(tag); tag.Kind() == reflect.Bool {
		return p.cases[strconv.FormatBool(tag.Bool())]
	}
	return p.cases[tag.String()]
}

var offerHolders sync.Map // reflect.Type to bool

func holdsOffers(t reflect.Type) bool {
	if v, ok := offerHolders.Load(t); ok {
		holds, _ := v.(bool)
		return holds
	}
	holds := len(offersIn(t, jsonshape.SideWrite)) > 0
	offerHolders.Store(t, holds)
	return holds
}

// askedOffers reports whether query, a row's decoded Query, asks for the
// offers of a list's things.
func askedOffers(query any) bool {
	v := reflect.ValueOf(query)
	if !v.IsValid() {
		return false
	}
	at, ok := embedIndex(v.Type(), askType)
	if !ok {
		return false
	}
	return v.FieldByIndex(at).FieldByName("Offers").Bool()
}

// foundOffers is an Offers type met in an answer: whether it stands below a
// list, whether its field may be left out, and whether a pointer holds it.
type foundOffers struct {
	t                      reflect.Type
	listed, omits, pointed bool
}

// offersIn is every Offers that a t holds on side, each once below a list
// and once beside.
func offersIn(t reflect.Type, side jsonshape.Side) []foundOffers {
	w := offerWalk{side: side, seen: map[offerPlace]bool{}}
	w.walk(t, false, false)
	return w.out
}

type offerPlace struct {
	t      reflect.Type
	listed bool
}

type offerWalk struct {
	seen map[offerPlace]bool
	out  []foundOffers
	side jsonshape.Side
}

// walk reads t, a value below a list with listed and in a member its struct
// may leave out with omits.
func (w *offerWalk) walk(t reflect.Type, listed, omits bool) {
	if t == nil {
		return
	}
	pointed := t.Kind() == reflect.Pointer
	t = deref(t)
	if _, ok := exactOffers(t); ok {
		if f := (foundOffers{t: t, listed: listed, omits: omits, pointed: pointed}); !slices.Contains(w.out, f) {
			w.out = append(w.out, f)
		}
		return
	}
	if w.seen[offerPlace{t, listed}] {
		return
	}
	w.seen[offerPlace{t, listed}] = true
	if elem, ok := nullElem(t, w.side); ok {
		w.walk(elem, listed, false)
		return
	}
	if jsonshape.CodecsOf(t).On(w.side) != jsonshape.CodecKind || isBytes(t, w.side) {
		return
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		w.walk(t.Elem(), true, false)
	case reflect.Struct:
		w.members(t, listed)
		if u, ok := methodOf[unioned](t); ok {
			_, cases := u.Cases()
			for _, ct := range cases {
				w.members(ct, listed)
			}
		}
	default:
	}
}

func (w *offerWalk) members(t reflect.Type, listed bool) {
	if t == nil || t.Kind() != reflect.Struct {
		return
	}
	all, _ := jsonshape.Select(t, jsonshape.Fields)
	for _, m := range all {
		w.walk(t.FieldByIndex(m.Path).Type, listed, m.Omittable)
	}
}
