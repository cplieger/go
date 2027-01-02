package wiregen

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

// tableKinds maps an httpwire row kind to the endpoint kind it generates as.
var tableKinds = map[httpwire.Kind]endpointKind{
	httpwire.JSON:     endpointJSON,
	httpwire.Raw:      endpointRaw,
	httpwire.Stream:   endpointEventStream,
	httpwire.Redirect: endpointRedirect,
	httpwire.Socket:   endpointSocket,
}

// fromTable fills g's endpoints, events and error envelope from g.Table, one
// endpoint per row, a client pass's without the rows an adapter admits.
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
		if g.o.pass == passClient && t.AdmittedBy(row) != "" {
			continue
		}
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

// checkTableRegistry refuses a Table Derive did not return, Events beside
// a Table, and a run writing no document or no reference; it answers the
// Table's schemes by name.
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
	return schemesByName(g.Table.Schemes), nil
}

// rowHeaderFields are row's Headers as httpwire describes them, refusing one
// httpwire states as an instant whose type is not time.Time: it takes
// time.Time's text through an embedded field, and wiregen plans the instant
// grammar for time.Time alone.
func rowHeaderFields(row *httpwire.Endpoint) ([]httpwire.HeaderField, error) {
	if row.Headers == nil {
		return nil, nil
	}
	fields, err := httpwire.HeaderFields(row.Headers)
	if err != nil {
		return nil, fmt.Errorf("wiregen: row %s Headers: %w", row.Name, err)
	}
	for _, f := range fields {
		if f.Schema[kwPattern] == httpwire.PatternInstant && f.Type != reflect.TypeFor[time.Time]() {
			return nil, fmt.Errorf("wiregen: row %s Headers field %q takes time.Time's text through an embedded field, so httpwire's binder holds it to the instant grammar; use time.Time", row.Name, f.Name)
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
	headers, err := rowHeaderFields(row)
	if err != nil {
		return endpoint{}, err
	}
	guard := httpwire.GuardHeaderFields(t, row)
	e := endpoint{
		Name: row.Name, Method: row.Method, Path: t.Path(row), ContentTypes: row.ContentTypes, RequestTypes: row.RequestTypes,
		Summary: row.Summary, Description: row.Description, Kind: tableKinds[row.Kind],
		Params: TypeOf(row.Params), Query: TypeOf(row.Query), Request: TypeOf(row.Request),
		Successes:   []success{tableSuccess(row.Status, row.Response)},
		Security:    accessSecurity(schemes, row.Access),
		Extensions:  rowExtensions(t, row),
		reasons:     row.Reasons,
		wireHeaders: rowHeaders(t, row, headers, guard),
		headers:     headers,
		guard:       guard,
		windowMs:    windowMs(row),
		resend:      httpwire.ResendOf(row),
		gone:        string(row.Gone),
		ifMatch:     row.IfMatch,
		conditional: row.Conditional,
		validator:   row.Conditional && row.Access.Class == httpwire.Public,
		setsAccount: row.SetsCredential,
		account:     row.Kind == httpwire.Socket && takesSession(row),
		sessionOnly: row.Access.Class == httpwire.Session,
		admittedBy:  t.AdmittedBy(row),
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
	e.ownFindings = textsOf(row.Findings)
	e.findings, e.findingsAt = e.ownFindings, http.StatusBadRequest
	if row.Checks != "" {
		warns := slices.DeleteFunc(textsOf(row.Warns), func(c string) bool { return findingText(t.Catalog, c) == "" })
		e.findings, e.findingsAt = slices.Concat(e.findings, warns), http.StatusOK
	}
	slices.Sort(e.findings)
	e.findings = slices.Compact(e.findings)
	return e, nil
}

func textsOf(codes []errcode.Code) []string {
	out := make([]string, 0, len(codes))
	for _, c := range codes {
		out = append(out, string(c))
	}
	return out
}

// findingText is the remediation of code, "" for a field code of errcode's,
// which the document explains in the concept of the error envelope.
func findingText(c *httpwire.Catalog, code string) string {
	if say, ok := c.Finding(errcode.Code(code)); ok {
		return say
	}
	spec, _ := c.Lookup(errcode.Code(code))
	return spec.Remediation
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
// requirement per typed scheme the row accepts and scope that opens the row,
// since the roles of one requirement are asked for together, and an empty one
// when the row also accepts a SchemeNone scheme, whose request carries no
// credential OpenAPI names. A
// SchemeAmbient scheme asks nothing of the client, so it adds no
// requirement, not even the empty one.
func accessSecurity(schemes map[string]httpwire.Scheme, a httpwire.Access) []securityRequirement {
	roles := [][]string{nil}
	if s := a.Scopes(); len(s) > 0 {
		roles = slices.Collect(slices.Chunk(s, 1))
	}
	var out []securityRequirement
	untyped := false
	for _, name := range a.Schemes {
		switch schemes[name].Kind {
		case httpwire.SchemeNone:
			untyped = true
		case httpwire.SchemeAmbient:
		default:
			for _, r := range roles {
				out = append(out, securityRequirement{name: r})
			}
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
// and its scope, the scopes that open it as well, its recency form and each
// flag only when set.
func accessValue(a httpwire.Access) map[string]any {
	m := map[string]any{"class": classNames[a.Class]}
	if a.Scope != "" {
		m["scope"] = a.Scope
	}
	if len(a.Or) > 0 {
		m["or"] = slices.Clone(a.Or)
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

// addSearches names the fields that the row's q looks into, in the app's order.
func addSearches(ext map[string]any, row *httpwire.Endpoint) {
	if len(row.Searches) > 0 {
		ext["x-searches"] = slices.Clone(row.Searches)
	}
}

// rowExtensions are the operation's x- members a row's fields give it.
func rowExtensions(t *httpwire.Table, row *httpwire.Endpoint) map[string]any {
	ext := map[string]any{"x-access": accessValue(row.Access)}
	if row.Adapter != "" {
		ext["x-adapter"] = row.Adapter
	}
	if by := t.AdmittedBy(row); by != "" {
		ext["x-admitted-by"] = by
	}
	if row.Access.PersonOnly || len(row.PersonActions) > 0 {
		ext["x-person-only"] = map[string]any{"actions": append([]string{}, row.PersonActions...), kwDescription: httpwire.PersonOnlyDescription}
	}
	if row.ShownOnce {
		ext["x-shown-once"] = true
	}
	if (row.Request != nil || len(row.RequestTypes) > 0) && t.AdmittedBy(row) == "" {
		// An adapter that admits its own row gets the body whole.
		ext["x-max-body-bytes"] = cmp.Or(row.MaxBody, t.MaxBody)
	}
	if len(row.Changes) > 0 {
		ext["x-changes"] = slices.Sorted(slices.Values(row.Changes))
	}
	if p, ok := httpwire.PolicyOf(row); ok {
		ext["x-idempotency"] = policyValue(&p)
	}
	if row.Method != http.MethodGet && row.Method != http.MethodHead {
		ext["x-resend"] = resendValue(row)
	}
	if v := checkValue(t, row); v != nil {
		ext["x-check"] = v
	}
	if len(row.Reasons) > 0 {
		ext["x-reasons"] = reasonsValue(row)
	}
	addSearches(ext, row)
	return ext
}

// checkValue names the row Derive made for row's Check, or for row, a Socket,
// and the codes it warns with; nil for a row with no check.
func checkValue(t *httpwire.Table, row *httpwire.Endpoint) map[string]any {
	i := slices.IndexFunc(t.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Checks == row.Name })
	if i < 0 {
		return nil
	}
	v := map[string]any{"operation": t.Endpoints[i].Name}
	if len(row.Warns) > 0 {
		v["warns"] = slices.Sorted(slices.Values(row.Warns))
	}
	return v
}

func resendValue(row *httpwire.Endpoint) map[string]any {
	v := map[string]any{"by": httpwire.ResendOf(row).String()}
	if row.Gone != "" {
		v["gone"] = string(row.Gone)
	}
	return v
}

func reasonsValue(row *httpwire.Endpoint) map[string]any {
	reasons := map[string]any{}
	for code, set := range row.Reasons {
		r := map[string]any{"listed": append([]string{}, set.Listed...)}
		if set.Open {
			r["open"] = true
		}
		reasons[string(code)] = r
	}
	return reasons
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

// versionSchema is Wire-Version's, two numbers of one to six digits.
var versionSchema = map[string]any{
	kwType: schemaString, kwMinLength: len("1.0"), kwMaxLength: len("999999.999999"), kwPattern: httpwire.PatternAPIVersion,
}

// wireHeader is one header parameter of a row's operation.
type wireHeader struct {
	schema map[string]any
	// kinds is a guard header's x-principal-kinds, nil for a header every
	// caller of the row sends alike.
	kinds       map[string]any
	name        string
	description string
	required    bool
}

func accountExpectSchema() map[string]any {
	return map[string]any{kwType: schemaString, kwMinLength: 2, kwPattern: httpwire.PatternHeader}
}

// checksSocket reports whether row is the check Derive made for a Socket row.
func checksSocket(row *httpwire.Endpoint) bool { return row.Checks != "" && row.Request == nil }

// takesSession reports whether a signed-in session may call row.
func takesSession(row *httpwire.Endpoint) bool {
	return row.Access.Class == httpwire.Session || row.Access.Class == httpwire.Scoped
}

// accountExpectHeader is row's Account-Expect on a write, as httpwire's
// accountExpected reads it, or as adapter by does on a row it admits.
func accountExpectHeader(row *httpwire.Endpoint, by string) wireHeader {
	required, when := false, "Required on a write by a signed-in session; a write with no principal may omit it. A request authenticated by anything but a session must omit it. A malformed value, or one naming another account, is refused account_mismatch."
	switch {
	case by != "":
		when = "The adapter " + by + " reads it where this row acts on the session or the API key of the request: a write by a signed-in session must name its account, a key none, and another account is refused account_mismatch. Where nobody is known yet, such as at a sign-in, it is ignored."
	case row.SetsCredential:
		required, when = true, "Required on every write to this row, signed out included. Only a session or a request with no credential may call this row. A malformed value, or one naming another account, is refused account_mismatch."
	}
	return wireHeader{
		name: headerAccountExpect, required: required,
		schema: accountExpectSchema(),
		description: "The account the request was built for, as an RFC 9651 String: the Account-Hint of the answer the screen was built from, \"\" signed out. " +
			when,
	}
}

// principalKinds is h's x-principal-kinds on row: each kind the guard reads
// it from, and whether it requires it there. It is nil on a row admitting one
// kind and for a header the guard takes from both alike, where the
// parameter's own required says it.
func principalKinds(row *httpwire.Endpoint, h *httpwire.GuardHeaderField) map[string]any {
	key, fromKey := h.Kinds[kindKey]
	session, fromSession := h.Kinds[kindSession]
	if row.Access.Class != httpwire.Scoped || fromKey && fromSession && key == session {
		return nil
	}
	kinds := map[string]any{}
	for kind, required := range h.Kinds {
		kinds[kind] = map[string]any{kwRequired: required}
	}
	return kinds
}

// The principal kinds a guard header is read from, as httpwire words them.
const (
	kindKey     = "key"
	kindSession = "session"
)

// kindsText says who sends a header of x-principal-kinds kinds, such as
// "required from a key, ignored from a session".
func kindsText(kinds map[string]any) string {
	parts := make([]string, 0, 2)
	for _, kind := range []string{kindKey, kindSession} {
		how := "ignored"
		if use, ok := kinds[kind].(map[string]any); ok {
			how = "optional"
			if use[kwRequired] == true {
				how = "required"
			}
		}
		parts = append(parts, how+" from a "+kind)
	}
	return strings.Join(parts, ", ")
}

// rowHeaders are row's header parameters, in document order: its Headers
// fields, the guard's, then the headers the binder reads for row's options
// and t's ClientVersion.
func rowHeaders(t *httpwire.Table, row *httpwire.Endpoint, fields []httpwire.HeaderField, guard []httpwire.GuardHeaderField) []wireHeader {
	printable := func(lo, hi int) map[string]any {
		return map[string]any{kwType: schemaString, kwMinLength: lo, kwMaxLength: hi, kwPattern: httpwire.PatternHeader}
	}
	hs := make([]wireHeader, 0, len(fields)+len(guard))
	for _, f := range fields {
		hs = append(hs, wireHeader{name: f.Name, required: f.Required, schema: f.Schema})
	}
	for i := range guard {
		h := &guard[i]
		hs = append(hs, wireHeader{name: h.Name, required: h.Required, schema: h.Schema, description: h.Description, kinds: principalKinds(row, h)})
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
		hs = append(hs, wireHeader{name: headerWireVersion, required: row.Keyed, schema: versionSchema},
			accountExpectHeader(row, t.AdmittedBy(row)))
	}
	if checksSocket(row) && takesSession(row) {
		hs = append(hs, wireHeader{
			name: headerAccountExpect, required: row.Access.Class == httpwire.Session, schema: accountExpectSchema(),
			description: "The account the page was built for, as an RFC 9651 String: the Account-Hint of the answer it was built from. " +
				"Required from a signed-in session, as the WebSocket this call is the check of requires it in its address. An API key omits it. Another account is refused account_mismatch.",
		})
	}
	if t.ClientVersion {
		hs = append(hs, wireHeader{name: httpwire.HeaderClientVersion, schema: map[string]any{kwType: schemaString, kwPattern: httpwire.PatternHeader}})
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
