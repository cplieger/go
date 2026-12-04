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

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sse/v2/feedwire"
)

// tableKinds maps an httpwire row kind to the endpoint kind it generates as.
var tableKinds = map[httpwire.Kind]endpointKind{
	httpwire.JSON:     endpointJSON,
	httpwire.Raw:      endpointRaw,
	httpwire.Stream:   endpointEventStream,
	httpwire.Redirect: endpointRedirect,
}

// fromTable fills g's endpoints, events and error envelope from g.Table, one
// endpoint per row, mount rows included, so wiregen's own row checks run on
// every row.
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
	for _, wt := range []Type{TypeRef[httpwire.FieldError](), TypeRef[httpwire.FieldRange](), TypeRef[httpwire.Upstream]()} {
		if !slices.Contains(g.Types, wt) {
			g.Types = append(g.Types, wt)
		}
	}
	if unit := StringEnum[httpwire.RangeUnit](); !slices.ContainsFunc(g.Enums, func(e EnumRef) bool { return e.Type == unit.Type }) {
		g.Enums = append(g.Enums, unit)
	}
	return nil
}

// declareSchemes adds each typed scheme reqs name to g.schemeDocs.
func (g *generator) declareSchemes(schemes map[string]httpwire.Scheme, reqs []securityRequirement) {
	for _, req := range reqs {
		for name := range req {
			g.schemeDocs[name], _ = schemeDocument(schemes[name])
		}
	}
}

// checkTableRegistry refuses events beside the Table, whose stream rows
// give their own, and a run writing no document; it answers the Table's
// schemes by name.
func (g *generator) checkTableRegistry() (map[string]httpwire.Scheme, error) {
	switch {
	case len(g.Events) > 0:
		return nil, errors.New("wiregen: a Registry with a Table takes its events from the Table's stream rows, but it sets Events")
	case len(g.o.openAPIFiles) == 0:
		return nil, errors.New("wiregen: a Table needs WithOpenAPIFiles: the binder starts from the table's document")
	case g.Table.Catalog == nil:
		return nil, errors.New("wiregen: the Table has no Catalog; pass the table through httpwire.Derive")
	case slices.ContainsFunc(ownHeaders, func(h string) bool { return strings.EqualFold(h, g.Table.ClientHeader) }):
		return nil, fmt.Errorf("wiregen: the Table's ClientHeader %q names a header the binder or the transport sends itself", g.Table.ClientHeader)
	}
	return indexSchemes(g.Table.Schemes)
}

// indexSchemes answers schemes by name, refusing one the document cannot
// name: a name declared twice, a key outside the component name grammar
// (https://spec.openapis.org/oas/v3.1.0#components-object) or a kind
// httpwire does not define. Derive refuses all three; a Registry may be
// handed a table it did not derive.
func indexSchemes(schemes []httpwire.Scheme) (map[string]httpwire.Scheme, error) {
	byName := make(map[string]httpwire.Scheme, len(schemes))
	for _, s := range schemes {
		if _, ok := byName[s.Name]; ok {
			return nil, fmt.Errorf("wiregen: the Table declares the scheme %q twice", s.Name)
		}
		if !isComponentNamePart(s.Name) {
			return nil, fmt.Errorf("wiregen: the Table's scheme %q: the name holds a character outside ASCII letters, digits, '.', '-' and '_'", s.Name)
		}
		if _, ok := schemeDocument(s); !ok && s.Kind != httpwire.SchemeNone {
			return nil, fmt.Errorf("wiregen: the Table's scheme %q has Kind %d, which httpwire does not define", s.Name, s.Kind)
		}
		byName[s.Name] = s
	}
	return byName, nil
}

// schemeDocument is s as its components.securitySchemes entry (OAS 3.1.0
// section 4.8.27); false on SchemeNone, which OpenAPI has no type for, and
// on an unknown kind.
func schemeDocument(s httpwire.Scheme) (map[string]any, bool) {
	switch s.Kind {
	case httpwire.SchemeAPIKeyCookie:
		return map[string]any{kwType: "apiKey", "in": "cookie", kwName: s.Param}, true
	case httpwire.SchemeAPIKeyHeader:
		return map[string]any{kwType: "apiKey", "in": inHeader, kwName: s.Param}, true
	case httpwire.SchemeBearer:
		return map[string]any{kwType: "http", "scheme": "bearer"}, true
	case httpwire.SchemeMutualTLS:
		return map[string]any{kwType: "mutualTLS"}, true
	}
	return nil, false
}

// tableRows is every row of t, mount rows last.
func tableRows(t *httpwire.Table) []*httpwire.Endpoint {
	rows := make([]*httpwire.Endpoint, 0, len(t.Endpoints))
	for i := range t.Endpoints {
		rows = append(rows, &t.Endpoints[i])
	}
	for m := range t.Mounts {
		for i := range t.Mounts[m].Rows {
			rows = append(rows, &t.Mounts[m].Rows[i])
		}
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
			return fmt.Errorf("wiregen: event %q is %s's %s and %s's %s; an event name has one data type", ev.Name, prev.Name, typeName(pd), row.Name, typeName(ev.Data))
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

func typeName(t reflect.Type) string {
	if t == nil {
		return "nil"
	}
	return t.Name()
}

// tableEndpoint converts one derived row. Its errors are the row's union in
// Derive's order, each with the catalog's entry.
func tableEndpoint(t *httpwire.Table, schemes map[string]httpwire.Scheme, row *httpwire.Endpoint) (endpoint, error) {
	if len(row.Errors) == 0 {
		return endpoint{}, fmt.Errorf("wiregen: row %s has no Errors; pass the table through httpwire.Derive, which fills each row's union", row.Name)
	}
	kind, ok := tableKinds[row.Kind]
	if !ok {
		return endpoint{}, fmt.Errorf("wiregen: row %s has Kind %d, which httpwire does not define", row.Name, row.Kind)
	}
	// httpwire.New refuses a document missing these rows' parameters.
	if row.Headers != nil {
		return endpoint{}, fmt.Errorf("wiregen: row %s declares Headers, which this wiregen cannot write yet", row.Name)
	}
	security, err := accessSecurity(schemes, row.Access)
	if err != nil {
		return endpoint{}, fmt.Errorf("wiregen: row %s: %w", row.Name, err)
	}
	e := endpoint{
		Name: row.Name, Method: row.Method, Path: t.Prefix + row.Path, ContentTypes: row.ContentTypes,
		Summary: row.Summary, Description: row.Description, Kind: kind,
		Params: TypeOf(row.Params), Query: TypeOf(row.Query), Request: TypeOf(row.Request),
		Successes:   []success{tableSuccess(row.Status, row.Response)},
		Security:    security,
		Extensions:  rowExtensions(row),
		reasons:     rowReasons(row),
		wireHeaders: rowHeaders(t, row),
		keyed:       row.Keyed,
		windowMs:    windowMs(row),
		ifMatch:     row.IfMatch,
		conditional: row.Conditional,
	}
	if row.Name == feedRow && len(t.Sources) > 0 {
		e.Extensions["x-feed"] = map[string]any{"version": feedwire.Version}
	}
	for _, s := range row.Successes {
		e.Successes = append(e.Successes, tableSuccess(s.Status, s.Response))
	}
	for _, code := range row.Errors {
		spec, ok := t.Catalog.Lookup(code)
		if !ok {
			return endpoint{}, fmt.Errorf("wiregen: row %s: code %q is not in the table's Catalog", row.Name, code)
		}
		entry := map[string]any{"status": spec.Status, "no_effect": spec.NoEffect, "remediation": spec.Remediation}
		// The member appears only when true, as httpwire publishes the flag.
		if t.Catalog.PreLookup(code) {
			entry["pre_lookup"] = true
		}
		e.Errors = append(e.Errors, errorRef{Code: string(code), Status: spec.Status, entry: entry})
	}
	return e, nil
}

// windowMs is a Keyed row's published window in milliseconds, its
// x-idempotency window_s times 1000; zero on any other row.
func windowMs(row *httpwire.Endpoint) int64 {
	p, _ := httpwire.PolicyOf(row)
	return p.WindowS * int64(time.Second/time.Millisecond)
}

// rowReasons is row's Reasons keyed by the code's string, as an endpoint's
// Errors name it.
func rowReasons(row *httpwire.Endpoint) map[string]httpwire.ReasonSet {
	if len(row.Reasons) == 0 {
		return nil
	}
	out := make(map[string]httpwire.ReasonSet, len(row.Reasons))
	for code, set := range row.Reasons {
		out[string(code)] = set
	}
	return out
}

// feedRow is the change feed's stream row, the name changefeed gives it: the
// row whose x-feed names the frame format a page's feed parser must read.
const feedRow = "events.stream"

// hasFeed reports whether g's table serves a change feed its client reads,
// so the client exports FEED_VERSION.
func (g *generator) hasFeed() bool {
	return g.Table != nil && len(g.Table.Sources) > 0 &&
		slices.ContainsFunc(g.clientEndpoints(), func(e *endpoint) bool { return e.Name == feedRow })
}

// tableSuccess is one success of a row: a slice body is an array of its
// element, the shape encoding/json writes, a pointer element's nil as null.
func tableSuccess(status int, body reflect.Type) success {
	if body != nil && body.Kind() == reflect.Slice {
		return success{Status: status, Response: TypeOf(body.Elem()), Array: true, NullElem: body.Elem().Kind() == reflect.Pointer}
	}
	return success{Status: status, Response: TypeOf(body)}
}

// clientEvents is the events the events module writes: those of a table's
// client stream rows, by name, else every registered event.
func (g *generator) clientEvents() []Event {
	if g.streamEvents == nil {
		return g.Events
	}
	carried := map[string]bool{}
	for _, e := range g.clientEndpoints() {
		for _, ev := range g.streamEvents[e.Name] {
			carried[ev.Name] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(g.Events), func(ev Event) bool { return !carried[ev.Name] })
}

// eventsOf is the events a stream endpoint's document lists: a table row's
// own, else every registered event.
func (g *generator) eventsOf(e *endpoint) []Event {
	if g.streamEvents != nil {
		return g.streamEvents[e.Name]
	}
	return g.Events
}

// accessSecurity is the requirement list of a row's Access, the one
// httpwire.New holds the document to: one requirement per typed scheme the
// row accepts, each with the row's Scope as its role, and an empty one when
// the row also accepts a SchemeNone scheme, whose request carries no
// credential OpenAPI names. A name schemes lacks is refused.
func accessSecurity(schemes map[string]httpwire.Scheme, a httpwire.Access) ([]securityRequirement, error) {
	var scopes []string
	if a.Scope != "" {
		scopes = []string{a.Scope}
	}
	var out []securityRequirement
	untyped := false
	for _, name := range a.Schemes {
		s, ok := schemes[name]
		switch {
		case !ok:
			return nil, fmt.Errorf("Access.Schemes names %q, which the Table's Schemes do not declare", name)
		case s.Kind == httpwire.SchemeNone:
			untyped = true
			continue
		}
		out = append(out, securityRequirement{name: scopes})
	}
	if untyped && len(out) > 0 {
		out = append(out, securityRequirement{})
	}
	return out, nil
}

var classNames = map[httpwire.Class]string{
	httpwire.Public: "public", httpwire.Session: "session", httpwire.Key: "key", httpwire.Scoped: "scoped",
}

// accessValue is an Access as the document's x-access object: its class,
// and its scope and each flag only when set.
func accessValue(a httpwire.Access) map[string]any {
	m := map[string]any{"class": classNames[a.Class]}
	if a.Scope != "" {
		m["scope"] = a.Scope
	}
	for name, set := range map[string]bool{"recent_auth": a.RecentAuth, "person_only": a.PersonOnly, "https": a.HTTPS, "passive": a.Passive} {
		if set {
			m[name] = true
		}
	}
	return m
}

// personOnlyText is the reach of every person-only action.
const personOnlyText = "Reachable only by a person's session, stepped up where the row asks for recent authentication or the action steps up, or by the owner over the app's admin socket; never by an API key."

// rowExtensions are the operation's x- members a row's fields give it.
func rowExtensions(row *httpwire.Endpoint) map[string]any {
	ext := map[string]any{"x-access": accessValue(row.Access)}
	if row.Access.PersonOnly || len(row.PersonActions) > 0 {
		ext["x-person-only"] = map[string]any{"actions": append([]string{}, row.PersonActions...), kwDescription: personOnlyText}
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

// ownHeaders are the request headers the binder reads or the transport
// sends itself.
var ownHeaders = []string{headerIdempotencyKey, headerIfMatch, headerIfNoneMatch, headerWireVersion}

const (
	headerIdempotencyKey = "Idempotency-Key"
	headerIfMatch        = "If-Match"
	headerIfNoneMatch    = "If-None-Match"
	headerWireVersion    = "Wire-Version"
	// maxIdempotencyKey is the longest key httpwire takes (its
	// idempotencyKeyOf): the header holds it as an RFC 9651 String, two
	// quotes around it and each quote or backslash escaped.
	maxIdempotencyKey = 255
)

// wireVersionLen is the length of every Wire-Version, the hash's.
var wireVersionLen = len(httpwire.WireVersion([]byte("{}")))

// wireHeader is a header parameter a row's fields give its operation, which
// the client function never takes as its own argument.
type wireHeader struct {
	schema   map[string]any
	name     string
	required bool
}

// rowHeaders are row's header parameters: the Idempotency-Key a Keyed row
// takes, the If-Match an IfMatch row takes, the If-None-Match a Conditional
// row may carry, the Wire-Version a write may carry and a Keyed write must,
// and t's client floor header.
func rowHeaders(t *httpwire.Table, row *httpwire.Endpoint) []wireHeader {
	printable := func(lo, hi int) map[string]any {
		return map[string]any{kwType: schemaString, "minLength": lo, "maxLength": hi, kwPattern: httpwire.PatternHeader}
	}
	var hs []wireHeader
	if row.Keyed {
		hs = append(hs, wireHeader{name: headerIdempotencyKey, required: true, schema: printable(1+2, 2*maxIdempotencyKey+2)})
	}
	if row.IfMatch {
		hs = append(hs, wireHeader{name: headerIfMatch, required: true, schema: map[string]any{kwType: schemaString}})
	}
	if row.Conditional {
		hs = append(hs, wireHeader{name: headerIfNoneMatch, schema: map[string]any{kwType: schemaString, kwPattern: httpwire.PatternHeader}})
	}
	if row.Method != http.MethodGet {
		hs = append(hs, wireHeader{name: headerWireVersion, required: row.Keyed, schema: printable(wireVersionLen, wireVersionLen)})
	}
	if t.ClientHeader != "" {
		hs = append(hs, wireHeader{name: t.ClientHeader, schema: map[string]any{kwType: schemaString, kwPattern: httpwire.PatternHeader}})
	}
	return hs
}
