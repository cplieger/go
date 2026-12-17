package wiregen

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sse/v3/feedwire"
)

// tableKinds maps an httpwire row kind to the endpoint kind it generates as.
var tableKinds = map[httpwire.Kind]endpointKind{
	httpwire.JSON:     endpointJSON,
	httpwire.Raw:      endpointRaw,
	httpwire.Stream:   endpointEventStream,
	httpwire.Redirect: endpointRedirect,
}

// fromTable fills g's endpoints, events and error envelope from g.Table, one
// endpoint per row.
func (g *generator) fromTable() error {
	t := g.Table
	if t == nil {
		return nil
	}
	schemes, err := g.checkTableRegistry()
	if err != nil {
		return err
	}
	g.streamEvents = map[string][]Event{}
	g.schemeDocs = map[string]any{}
	eventRows := map[string]*httpwire.Endpoint{}
	rows := tableRows(t)
	slices.SortStableFunc(rows, func(a, b *httpwire.Endpoint) int { return strings.Compare(a.Name, b.Name) })
	for _, row := range rows {
		e, err := tableEndpoint(t, schemes, row)
		if err != nil {
			return err
		}
		g.declareSchemes(schemes, e.Security)
		g.endpoints = append(g.endpoints, e)
		if err := g.addRowEvents(row, eventRows); err != nil {
			return err
		}
	}
	g.errorEnvelope = TypeRef[httpwire.Envelope]()
	if unit := StringEnum[errcode.RangeUnit](); !slices.ContainsFunc(g.Enums, func(e EnumRef) bool { return e.Type == unit.Type }) {
		g.Enums = append(g.Enums, unit)
	}
	return nil
}

// declareSchemes adds each typed scheme reqs name to g.schemeDocs.
func (g *generator) declareSchemes(schemes map[string]httpwire.Scheme, reqs []securityRequirement) {
	for _, req := range reqs {
		for name := range req {
			g.schemeDocs[name] = schemeDocument(schemes[name])
		}
	}
}

// checkTableRegistry refuses a Table Derive did not return, whose rows
// nothing has checked, events beside the Table, whose stream rows give their
// own, a run writing no document or no reference and a ClientHeader the
// client cannot send; it answers the Table's schemes by name.
func (g *generator) checkTableRegistry() (map[string]httpwire.Scheme, error) {
	switch {
	case !g.Table.Derived():
		return nil, errors.New("wiregen: the Table is not one httpwire.Derive returned; pass the table through httpwire.Derive")
	case len(g.Events) > 0:
		return nil, errors.New("wiregen: a Registry with a Table takes its events from the Table's stream rows, but it sets Events")
	case len(g.o.openAPIFiles) == 0:
		return nil, errors.New("wiregen: a Table needs WithOpenAPIFiles: the binder starts from the table's document")
	case g.o.referenceFiles == nil:
		return nil, errors.New("wiregen: a Table needs WithReferenceFiles: every document is written with its reference")
	}
	if err := checkClientHeader(g.Table.ClientHeader); err != nil {
		return nil, err
	}
	return schemesByName(g.Table.Schemes), nil
}

// checkClientHeader refuses a ClientHeader the transport sets; Derive
// refuses one httpwire owns or a browser's fetch forbids a script to set.
func checkClientHeader(name string) error {
	if transportSets(name) {
		return fmt.Errorf("wiregen: the Table's ClientHeader %q is a header the transport sets", name)
	}
	return nil
}

// transportHeaders are the request headers the transport sets itself and
// refuses in a spec's headers (docs/http-client.md "Transport module"), so
// no row header and no ClientHeader may name one.
var transportHeaders = []string{
	"Accept", "Content-Type", headerIfNoneMatch, headerIdempotencyKey, headerWireVersion,
	headerAccountExpect, "Authorization", "Proxy-Authorization", "Cookie",
}

// transportSets reports whether name is one of transportHeaders; header
// names are case-insensitive (RFC 9110 section 5.1).
func transportSets(name string) bool {
	return slices.ContainsFunc(transportHeaders, func(h string) bool { return strings.EqualFold(h, name) })
}

// rowHeaderFields are row's Headers as httpwire describes them, refusing a
// header the transport sets.
func rowHeaderFields(t *httpwire.Table, row *httpwire.Endpoint) ([]httpwire.HeaderField, error) {
	if row.Headers == nil {
		return nil, nil
	}
	fields, err := httpwire.HeaderFields(row.Headers, t.ClientHeader)
	if err != nil {
		return nil, fmt.Errorf("wiregen: row %s Headers: %w", row.Name, err)
	}
	for _, f := range fields {
		if transportSets(f.Name) {
			return nil, fmt.Errorf("wiregen: row %s Headers field %q names a header the transport sets", row.Name, f.Name)
		}
	}
	return fields, nil
}

func schemesByName(schemes []httpwire.Scheme) map[string]httpwire.Scheme {
	byName := make(map[string]httpwire.Scheme, len(schemes))
	for _, s := range schemes {
		byName[s.Name] = s
	}
	return byName
}

// schemeDocument is s as its components.securitySchemes entry (OAS 3.1.0
// section 4.8.27), nil for a kind OpenAPI has no type for.
func schemeDocument(s httpwire.Scheme) map[string]any {
	switch s.Kind {
	case httpwire.SchemeAPIKeyCookie:
		return map[string]any{kwType: schemeParam, "in": "cookie", kwName: s.Param}
	case httpwire.SchemeAPIKeyHeader:
		return map[string]any{kwType: schemeParam, "in": inHeader, kwName: s.Param}
	case httpwire.SchemeBearer:
		return map[string]any{kwType: schemeHTTP, "scheme": "bearer"}
	case httpwire.SchemeMutualTLS:
		return map[string]any{kwType: schemeMutualTLS}
	default:
		return nil
	}
}

// tableRows is every row of t.
func tableRows(t *httpwire.Table) []*httpwire.Endpoint {
	rows := make([]*httpwire.Endpoint, 0, len(t.Endpoints))
	for i := range t.Endpoints {
		rows = append(rows, &t.Endpoints[i])
	}
	return rows
}

// addRowEvents records row's events, by name, as its stream's own and, the
// first time a name appears, as a registered event; eventRows holds that
// first row.
func (g *generator) addRowEvents(row *httpwire.Endpoint, eventRows map[string]*httpwire.Endpoint) error {
	events := slices.SortedStableFunc(slices.Values(row.Events), func(a, b httpwire.Event) int { return strings.Compare(a.Name, b.Name) })
	for _, ev := range events {
		ge := Event{Name: ev.Name, Data: TypeOf(ev.Data)}
		g.streamEvents[row.Name] = append(g.streamEvents[row.Name], ge)
		prev, ok := eventRows[ev.Name]
		if !ok {
			eventRows[ev.Name] = row
			g.Events = append(g.Events, ge)
			continue
		}
		if pd := eventData(prev, ev.Name); pd != ev.Data {
			return fmt.Errorf("wiregen: event %q is %s's %s and %s's %s; an event name has one data type", ev.Name, prev.Name, pd, row.Name, ev.Data)
		}
	}
	return nil
}

func eventData(row *httpwire.Endpoint, name string) reflect.Type {
	for _, ev := range row.Events {
		if ev.Name == name {
			return ev.Data
		}
	}
	return nil
}

// tableEndpoint converts one derived row. Its errors are the row's union in
// Derive's order, each with the catalog's entry.
func tableEndpoint(t *httpwire.Table, schemes map[string]httpwire.Scheme, row *httpwire.Endpoint) (endpoint, error) {
	headers, err := rowHeaderFields(t, row)
	if err != nil {
		return endpoint{}, err
	}
	e := endpoint{
		Name: row.Name, Method: row.Method, Path: t.Path(row), ContentTypes: row.ContentTypes, RequestTypes: row.RequestTypes,
		Summary: row.Summary, Description: row.Description, Kind: tableKinds[row.Kind],
		Params: TypeOf(row.Params), Query: TypeOf(row.Query), Request: TypeOf(row.Request),
		Successes:   []success{tableSuccess(row.Status, row.Response)},
		Security:    accessSecurity(schemes, row.Access),
		Extensions:  rowExtensions(row),
		reasons:     row.Reasons,
		wireHeaders: rowHeaders(t, row, headers),
		headers:     headers,
		windowMs:    windowMs(row),
		ifMatch:     row.IfMatch,
		conditional: row.Conditional,
		validator:   row.Conditional && row.Access.Class == httpwire.Public,
		setsAccount: row.SetsCredential,
	}
	if row.Feed {
		e.Extensions["x-feed"] = map[string]any{"version": feedwire.Version}
	}
	for _, s := range row.Successes {
		e.Successes = append(e.Successes, tableSuccess(s.Status, s.Response))
	}
	for _, code := range row.Errors {
		ref, ok := tableErrorRef(t.Catalog, code)
		if !ok {
			return endpoint{}, fmt.Errorf("wiregen: row %s: code %q is not in the table's Catalog", row.Name, code)
		}
		e.Errors = append(e.Errors, ref)
	}
	return e, nil
}

// tableErrorRef is code's catalog entry as its x-error-codes members, false
// when the catalog lacks it.
func tableErrorRef(c *httpwire.Catalog, code errcode.Code) (errorRef, bool) {
	spec, ok := c.Lookup(code)
	if !ok {
		return errorRef{}, false
	}
	entry := map[string]any{"status": spec.Status, "no_effect": spec.NoEffect, "remediation": spec.Remediation}
	// The member appears only when true, as httpwire publishes the flag.
	if c.PreLookup(code) {
		entry["pre_lookup"] = true
	}
	if by := c.Adapter(code); by != "" {
		entry["adapter"] = by
	}
	ref := errorRef{Code: code, Status: spec.Status, entry: entry}
	if dt, ok := c.Detail(code); ok {
		ref.detail = TypeOf(dt)
	}
	return ref, true
}

// windowMs is a Keyed row's published window in milliseconds, its
// x-idempotency window_s times 1000; zero on any other row.
func windowMs(row *httpwire.Endpoint) int64 {
	p, _ := httpwire.PolicyOf(row)
	return p.WindowS * int64(time.Second/time.Millisecond)
}

// hasFeed reports whether g's table serves a change feed its client reads,
// so the client exports FEED_VERSION.
func (g *generator) hasFeed() bool {
	return g.Table != nil && slices.ContainsFunc(g.Table.Endpoints, func(e httpwire.Endpoint) bool { return e.Feed })
}

// tableSuccess is one success of a row: a slice body is an array of its
// element, the shape encoding/json writes, a pointer element's nil as null.
func tableSuccess(status int, body reflect.Type) success {
	if body != nil && body.Kind() == reflect.Slice {
		return success{Status: status, Response: TypeOf(body.Elem()), Array: true, NullElem: body.Elem().Kind() == reflect.Pointer}
	}
	return success{Status: status, Response: TypeOf(body)}
}

// eventsOf is the events a stream endpoint's document lists: a table row's
// own, else every registered event.
func (g *generator) eventsOf(e *endpoint) []Event {
	if g.streamEvents != nil {
		return g.streamEvents[e.Name]
	}
	return g.Events
}

// accessSecurity is the requirement list of a row's Access: one
// requirement per typed scheme the row accepts, each with the row's Scope
// as its role, and an empty one when the row also accepts a SchemeNone
// scheme, whose request carries no credential OpenAPI names. A
// SchemeAmbient scheme asks nothing of the client, so it adds no
// requirement, not even the empty one.
func accessSecurity(schemes map[string]httpwire.Scheme, a httpwire.Access) []securityRequirement {
	var scopes []string
	if a.Scope != "" {
		scopes = []string{a.Scope}
	}
	var out []securityRequirement
	untyped := false
	for _, name := range a.Schemes {
		switch schemes[name].Kind {
		case httpwire.SchemeNone:
			untyped = true
		case httpwire.SchemeAmbient:
		default:
			out = append(out, securityRequirement{name: scopes})
		}
	}
	if untyped && len(out) > 0 {
		out = append(out, securityRequirement{})
	}
	return out
}

var classNames = map[httpwire.Class]string{
	httpwire.Public: "public", httpwire.Session: "session", httpwire.Key: "key", httpwire.Scoped: "scoped",
}

var recencyNames = map[httpwire.Recency]string{httpwire.RecentStepUp: "step_up", httpwire.RecentFullSignIn: "full_sign_in"}

// accessValue is an Access as the document's x-access object: its class,
// and its scope, its recency form and each flag only when set.
func accessValue(a httpwire.Access) map[string]any {
	m := map[string]any{"class": classNames[a.Class]}
	if a.Scope != "" {
		m["scope"] = a.Scope
	}
	if a.RecentAuth != 0 {
		m["recent_auth"] = recencyNames[a.RecentAuth]
	}
	for name, set := range map[string]bool{"person_only": a.PersonOnly, "passive": a.Passive} {
		if set {
			m[name] = true
		}
	}
	return m
}

// rowExtensions are the operation's x- members a row's fields give it.
func rowExtensions(row *httpwire.Endpoint) map[string]any {
	ext := map[string]any{"x-access": accessValue(row.Access)}
	if row.Adapter != "" {
		ext["x-adapter"] = row.Adapter
	}
	if row.Access.PersonOnly || len(row.PersonActions) > 0 {
		ext["x-person-only"] = map[string]any{"actions": append([]string{}, row.PersonActions...), kwDescription: httpwire.PersonOnlyDescription}
	}
	if row.ShownOnce {
		ext["x-shown-once"] = true
	}
	if p, ok := httpwire.PolicyOf(row); ok {
		ext["x-idempotency"] = policyValue(&p)
	}
	if len(row.Reasons) > 0 {
		reasons := map[string]any{}
		for code, set := range row.Reasons {
			r := map[string]any{"listed": append([]string{}, set.Listed...)}
			if set.Open {
				r["open"] = true
			}
			reasons[string(code)] = r
		}
		ext["x-reasons"] = reasons
	}
	return ext
}

// policyValue is p as the JSON object its tags spell, so every member name
// and constant value is httpwire's. Its integers stay json.Number, since
// New compares them exactly.
func policyValue(p *httpwire.IdempotencyPolicy) map[string]any {
	// A struct of strings and integers always marshals and decodes.
	b, _ := json.Marshal(p)
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v map[string]any
	_ = dec.Decode(&v)
	return v
}

const (
	headerAccountExpect  = "Account-Expect"
	headerIdempotencyKey = "Idempotency-Key"
	headerIfMatch        = "If-Match"
	headerIfNoneMatch    = "If-None-Match"
	headerWireVersion    = "Wire-Version"
)

// wireVersionLen is the length of every Wire-Version, the hash's.
var wireVersionLen = len(httpwire.WireVersion([]byte("{}")))

// wireHeader is one header parameter of a row's operation.
type wireHeader struct {
	schema      map[string]any
	name        string
	description string
	required    bool
}

// accountExpectHeader is a write's Account-Expect, as httpwire's
// accountExpected reads it.
func accountExpectHeader(setsCredential bool) wireHeader {
	when := "Required on a write by a signed-in session; a write with no principal may omit it. A request authenticated by anything but a session must omit it."
	if setsCredential {
		when = "Required on every write to this row, signed out included. Only a session or a request with no credential may call this row."
	}
	return wireHeader{
		name: headerAccountExpect, required: setsCredential,
		schema: map[string]any{kwType: schemaString, kwMinLength: 2, kwPattern: httpwire.PatternHeader},
		description: "The account the request was built for, as an RFC 9651 String: the Account-Hint of the answer the screen was built from, \"\" signed out. " +
			when + " A malformed value, or one naming another account, is refused account_mismatch.",
	}
}

// rowHeaders are row's header parameters: its Headers fields, the
// Idempotency-Key a Keyed row takes, the If-Match an IfMatch row takes, the
// If-None-Match a Conditional row may carry, the Wire-Version a write may
// carry and a Keyed write must, a write's Account-Expect, and t's client
// floor header.
func rowHeaders(t *httpwire.Table, row *httpwire.Endpoint, fields []httpwire.HeaderField) []wireHeader {
	printable := func(lo, hi int) map[string]any {
		return map[string]any{kwType: schemaString, kwMinLength: lo, "maxLength": hi, kwPattern: httpwire.PatternHeader}
	}
	hs := make([]wireHeader, 0, len(fields))
	for _, f := range fields {
		hs = append(hs, wireHeader{name: f.Name, required: f.Required, schema: f.Schema})
	}
	if row.Keyed {
		// The header holds the key as an RFC 9651 String, and a base64url
		// key needs no escape: the key and two quotes.
		hs = append(hs, wireHeader{name: headerIdempotencyKey, required: true, schema: printable(httpwire.IdempotencyKeyMin+2, httpwire.IdempotencyKeyMax+2)})
	}
	if row.IfMatch {
		hs = append(hs, wireHeader{name: headerIfMatch, required: true, schema: map[string]any{kwType: schemaString}})
	}
	if row.Conditional {
		hs = append(hs, wireHeader{name: headerIfNoneMatch, schema: map[string]any{kwType: schemaString, kwPattern: httpwire.PatternHeader}})
	}
	if row.Method != http.MethodGet {
		hs = append(hs, wireHeader{name: headerWireVersion, required: row.Keyed, schema: printable(wireVersionLen, wireVersionLen)},
			accountExpectHeader(row.SetsCredential))
	}
	if t.ClientHeader != "" {
		hs = append(hs, wireHeader{name: t.ClientHeader, schema: map[string]any{kwType: schemaString, kwPattern: httpwire.PatternHeader}})
	}
	return hs
}

// tableTopics is every stream topic family t's adapters declare, in
// Adapters then declaration order, each with its adapter: a per-receiver
// family's name ends in ":{receiver}".
func tableTopics(t *httpwire.Table) []any {
	if t == nil {
		return nil
	}
	var out []any
	for _, u := range t.Adapters {
		if u.Adapter == nil {
			continue
		}
		for _, topic := range u.Adapter.Topics {
			name := topic.Name
			if topic.PerReceiver {
				name += ":{receiver}"
			}
			out = append(out, map[string]any{"name": name, "adapter": u.Adapter.Name})
		}
	}
	return out
}
