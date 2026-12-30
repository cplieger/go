package wiregen

import (
	"cmp"
	"fmt"
	"maps"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

// Kind classifies an endpoint's 2xx body, which decides what the client
// emits for it.
type endpointKind uint8

// The endpoint kinds; tableKinds gives every row one.
const (
	// endpointJSON answers each success's Response as JSON, or no body when it
	// is zero; the client gets a descriptor and a function.
	endpointJSON endpointKind = iota + 1
	// endpointRaw answers a body of one of ContentTypes, which the transport reads as a
	// Blob; the client gets a descriptor and a function.
	endpointRaw
	// endpointEventStream answers text/event-stream carrying Registry.Events; the
	// client gets a descriptor only, whose request names the stream's URL.
	endpointEventStream
	// endpointRedirect answers a redirect a browser navigation follows; the client
	// gets a descriptor only.
	endpointRedirect
	// endpointSocket opens a WebSocket; the client gets a descriptor and a
	// function that gives the address.
	endpointSocket
)

// String returns json, raw, event-stream, redirect or socket, or Kind(n) for a
// value outside the constants.
func (k endpointKind) String() string {
	switch k {
	case endpointJSON:
		return "json"
	case endpointRaw:
		return "raw"
	case endpointEventStream:
		return "event-stream"
	case endpointRedirect:
		return "redirect"
	case endpointSocket:
		return "socket"
	default:
		return fmt.Sprintf("Kind(%d)", uint8(k))
	}
}

// errorRef is one error an endpoint may answer. Code joins the endpoint's TS
// error union and its descriptor's codes. A code means one thing across the
// table, so every endpoint listing it gives the same Status.
type errorRef struct {
	// entry is the code's catalog entry, its x-error-codes members.
	entry map[string]any
	// detail is the code's Catalog.Detail type; zero for a code with none.
	detail Type
	Code   errcode.Code
	Status int
}

// success is one success response an endpoint answers: Response as JSON at
// Status, or no body when Response is zero.
type success struct {
	Response Type // zero: no body
	Status   int  // the first entry's is the row's Status, which Derive fills
	Array    bool // the body is a JSON array of Response
	NullElem bool // with Array: an element may be null, a []*T's nil
}

// endpoint is one table row as the generator reads it; tableEndpoint alone
// builds one.
//
// Params names the path placeholders' struct, its fields' wire names exactly
// the Path's {name} segments; Query is the query string's struct. Both hold
// only string, number, boolean or enum fields. Every non-zero Type here
// joins the registry's types.
type endpoint struct {
	Extensions map[string]any // OpenAPI x- members of the operation
	Params     Type
	Query      Type
	Request    Type
	// Name is the operationId and the ENDPOINTS key. Its TS name splits it
	// on '.' and '_' and joins the parts in camel case ("notes.get" is
	// notesGet, "session.sign_in" is sessionSignIn). The TS name names the
	// function, the <name>Endpoint descriptor and, with its first letter
	// upper-cased, the Error union, the Args interface and the FieldCode
	// union.
	Name   string
	Method string
	Path   string
	// ContentTypes are an endpointRaw endpoint's 2xx media types, one or more,
	// required there and only there.
	ContentTypes []string
	// RequestTypes are a bytes request body's media types; a row with
	// neither them nor a Request takes no body.
	RequestTypes []string
	Summary      string
	Description  string
	Errors       []errorRef
	// Security are the operation's OpenAPI security alternatives, in order,
	// as accessSecurity projects the row's schemes; empty for a row that
	// publishes none.
	Security []securityRequirement
	// Successes are the success responses it answers, each status once, the
	// first the primary, at the status Derive gives the row; the client's
	// decode dispatches on the status it receives. Only endpointJSON sets Response or Array; a 204 never has one, and a 202
	// may go without one for work not done when it answers.
	// An endpointRaw or endpointEventStream endpoint's later ones are a
	// bodiless 204, an endpointEventStream's first is 200, and an
	// endpointRedirect's are redirects.
	Successes []success
	// The reasons each code carries, the header parameters its fields give
	// it, and whether it takes an If-Match tag or an If-None-Match validator.
	reasons     map[errcode.Code]httpwire.ReasonSet
	wireHeaders []wireHeader
	// account is set on a Socket row whose address names the account of a
	// session, and sessionOnly on a row that takes nobody else.
	account, sessionOnly bool
	// headers are the row's Headers fields and guard the headers its guard
	// reads, each one client argument.
	headers []httpwire.HeaderField
	guard   []httpwire.GuardHeaderField
	// windowMs is a Keyed row's idempotency window, which its spec carries
	// as replay, the member the transport reads keyedness from; zero on any
	// other.
	windowMs int64
	// resend is how a client may send the row's write again by itself, and
	// gone the code that means done on a repeat of a DELETE under a tag.
	resend      httpwire.Resend
	gone        string
	Kind        endpointKind
	ifMatch     bool
	conditional bool
	// validator is a Public conditional GET's: only it takes ifNoneMatch
	// and answers NotModified, since every authenticated answer is
	// no-store and so has no copy to revalidate.
	validator bool
	// setsAccount is the row's SetsCredential: its answer can set or clear
	// the session, which its spec tells the transport.
	setsAccount bool
	// admittedBy is the adapter that admits the row itself, "" for the guard.
	admittedBy string
}

// securityRequirement is one OpenAPI Security Requirement Object
// (https://spec.openapis.org/oas/v3.1.0#security-requirement-object): every
// scheme it names must be satisfied together, each with its role list, which
// OAS 3.1 allows for the http, apiKey and mutualTLS schemes wiregen declares.
// A nil list emits []. An empty requirement makes the operation's security
// optional.
type securityRequirement map[string][]string

// Event is one named frame of an event-stream endpoint, whose data is a JSON
// Data.
type Event struct {
	Data Type
	Name string
}

// pathTemplate is path with each placeholder's name dropped, so two paths
// whose literal segments are spelled alike compare equal; it compares the
// spelling, never the unescaped text.
func pathTemplate(path string) string {
	var b strings.Builder
	for rest := path; rest != ""; {
		i := strings.IndexByte(rest, '{')
		end := strings.IndexByte(rest, '}')
		if i < 0 || end < i {
			b.WriteString(rest)
			break
		}
		b.WriteString(rest[:i] + "{}")
		rest = rest[end+1:]
	}
	return b.String()
}

// pathParams extracts the {name} placeholder names from a validated path in
// order.
func pathParams(path string) []string {
	var params []string
	for rest := path; ; {
		_, after, ok := strings.Cut(rest, "{")
		if !ok {
			return params
		}
		name, tail, _ := strings.Cut(after, "}")
		params = append(params, name)
		rest = tail
	}
}

// pascal upper-cases name's first letter: the prefix of an endpoint's
// exported TS types.
func pascal(name string) string {
	return strings.ToUpper(name[:1]) + name[1:]
}

// tsName is e's TS name: its Name split on "." and "_", the parts joined,
// each after the first with its first letter upper-cased. Derive refuses an
// empty part.
func (e *endpoint) tsName() string {
	parts := strings.FieldsFunc(e.Name, func(r rune) bool { return r == '.' || r == '_' })
	for i := 1; i < len(parts); i++ {
		parts[i] = pascal(parts[i])
	}
	return strings.Join(parts, "")
}

// descriptorName is the exported descriptor constant of the endpoint whose
// TS name is fn.
func descriptorName(fn string) string { return fn + "Endpoint" }

// requestName is the module-private request function of the endpoint
// taking a validator whose TS name is fn, which its descriptor holds as request.
func requestName(fn string) string { return fn + "Request" }

// addressName is the function giving the address of the Socket endpoint whose
// TS name is fn.
func addressName(fn string) string { return fn + "Address" }

// codesName is the module-private constant holding the codes of the
// endpoint whose TS name is fn, from which its error union is derived.
func codesName(fn string) string { return fn + "Codes" }

// clientReserved are the identifiers every client file binds or exports
// itself, which no endpoint-derived name may take.
var clientReserved = []string{
	"clientRequest", tsClientFailure, tsClientResult, tsEndpointSpec, "ClientOpts", "qs", "decodeBlob", "unsafeSegment", "unsafeHeader", "buildSpec", "unsendable", "sentList", "socketAddress", "ENDPOINTS",
	tsConditionalSpec, tsNotModified,
}

// The transport module's types a client imports: the spec, a call's
// result, and a conditional GET's spec and its 304 result.
const (
	tsClientFailure   = "ClientFailure"
	tsClientResult    = "ClientResult"
	tsEndpointSpec    = "EndpointSpec"
	tsConditionalSpec = "ConditionalSpec"
	tsNotModified     = "NotModified"
)

// checkEndpoints refuses what Derive takes but the document or the
// transport cannot carry, and claims each endpoint's TS names in taken on a
// run writing TS.
func (g *generator) checkEndpoints(taken map[string]string) error {
	paths, tsNames := map[string]*endpoint{}, map[string]string{}
	for i := range g.endpoints {
		e := &g.endpoints[i]
		if err := claimPath(e, paths); err != nil {
			return err
		}
		if err := checkContentTypes(e); err != nil {
			return err
		}
		if g.o.tsDir == "" {
			continue
		}
		if err := claimTSName(e, tsNames, taken); err != nil {
			return err
		}
	}
	return nil
}

// claimPath claims e's path template, refusing a path differing from a
// claimed one only in placeholder names, which OpenAPI forbids
// (https://spec.openapis.org/oas/v3.1.0#paths-object) and Derive takes on
// rows of two methods. The refusal names both rows, never a path, as
// Derive's route refusals do.
func claimPath(e *endpoint, paths map[string]*endpoint) error {
	template := pathTemplate(e.Path)
	if prev, ok := paths[template]; ok && prev.Path != e.Path {
		return fmt.Errorf("wiregen: rows %q and %q have paths that differ only in placeholder names, which OpenAPI forbids (https://spec.openapis.org/oas/v3.1.0#paths-object)", prev.Name, e.Name)
	}
	paths[template] = e
	return nil
}

// checkContentTypes refuses a content type carrying parameters, which
// Derive takes: the transport matches an answer by type and subtype alone,
// so a parameter would never be checked.
func checkContentTypes(e *endpoint) error {
	for _, ct := range e.ContentTypes {
		if strings.Contains(ct, ";") {
			m, _, _ := mime.ParseMediaType(ct)
			return fmt.Errorf("wiregen: endpoint %s content type %q carries parameters; list it as %s", e.Name, ct, m)
		}
	}
	return nil
}

// claimTSName checks the TS name client endpoint e binds and claims it and
// every identifier derived from it.
func claimTSName(e *endpoint, tsNames, taken map[string]string) error {
	fn := e.tsName()
	if !isValidTSIdent(fn) || tsReservedWords[fn] {
		return fmt.Errorf("wiregen: endpoint name %q gives the TS name %q, which is not a valid, unreserved TS identifier", e.Name, fn)
	}
	if prev, dup := tsNames[fn]; dup {
		return fmt.Errorf("wiregen: endpoints %s and %s both take the TS name %s; rename one", prev, e.Name, fn)
	}
	tsNames[fn] = e.Name
	return e.claimIdents(taken)
}

// claimIdents records the identifiers the client emits for e in taken,
// refusing one already taken.
func (e *endpoint) claimIdents(taken map[string]string) error {
	fn := e.tsName()
	ids := []string{descriptorName(fn), codesName(fn), pascal(fn) + "Error", pascal(fn) + "FieldCode", pascal(fn) + "Args"}
	if len(e.reasons) > 0 {
		ids = append(ids, pascal(fn)+"Reasons")
	}
	if e.hasFunction() {
		ids = append(ids, fn)
	}
	if e.Kind == endpointSocket {
		ids = append(ids, addressName(fn))
	}
	if e.validator {
		ids = append(ids, requestName(fn))
	}
	for _, id := range ids {
		if prev, dup := taken[id]; dup {
			return fmt.Errorf("wiregen: endpoint %s emits %s, which %s already uses", e.Name, id, prev)
		}
		taken[id] = "endpoint " + e.Name
	}
	return nil
}

// hasFunction reports whether the client emits a function for e. A
// SetsCredential GET, an OIDC callback, is reached only by a navigation.
func (e *endpoint) hasFunction() bool {
	navigated := e.setsAccount && e.Method == http.MethodGet
	return (e.Kind == endpointJSON || e.Kind == endpointRaw) && !navigated
}

// is2xx reports whether st is a 2xx, the one class beside a redirect row's
// 3xx that Derive lets a success status take.
func is2xx(st int) bool { return st >= 200 && st <= 299 }

func isAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// argField is one member of an endpoint's arguments object.
type argField struct {
	// value is what request() holds the argument to before sending, a list's
	// Elem each item; oneOf is the TS array an enum's value is one of.
	value    *fieldInfo
	oneOf    string
	name     string
	header   string // a Headers field's header name, which request() sends it as
	tsType   string // a list's element type
	doc      string // the field's JSDoc, or ""
	optional bool
	list     bool // a query list, one name=value per element
}

// endpointArgs is the arguments object of one endpoint: its path params, its
// query fields, its body and its header arguments, in that order.
type endpointArgs struct {
	body string // the body's TS type; "" when the endpoint takes none
	// request is a JSON body's registered type, whose send check request()
	// calls when checkBody.
	request Type
	// bodyTypes are a bytes body's media types; with more than one, the
	// caller names the one it sends as bodyType.
	bodyTypes []string
	params    []argField
	query     []argField
	headers   []argField
	ifMatch   bool // takes ifMatch, the tag a read answered
	checkBody bool
	bodyNull  bool // a named map body, which may be null
}

// The argument names of an IfMatch row's tag, of a conditional row's
// validator, which is the parameter after the arguments object, and of a
// bytes body's media type.
const (
	argIfMatch     = "ifMatch"
	argIfNoneMatch = "ifNoneMatch"
	argBodyType    = "bodyType"
)

// argsName is the arguments object's parameter in every generated function
// and request().
const argsName = "args"

func (a *endpointArgs) empty() bool {
	return len(a.params)+len(a.query)+len(a.headers) == 0 && a.body == "" && !a.ifMatch
}

// formatted reports whether request() formats a header that may refuse
// its argument, so it may answer no request.
func (a *endpointArgs) formatted() bool { return a.ifMatch }

// mayRefuse reports whether request() may answer no request: every
// argument in the path, the query or a header has a type at least, and a
// formatted header and a checked body can refuse theirs.
func (a *endpointArgs) mayRefuse() bool {
	return a.formatted() || a.checkBody || len(a.params)+len(a.query)+len(a.headers) > 0
}

// path is f's place in the errors of its checks, as a TS string.
func (f *argField) path() string { return "\"$." + f.name + "\"" }

// checkExpr is the TS expression that throws when local, a value of v, is
// none the document admits: v is f's own or a list's item. It is local alone
// when nothing is left to check of text, a value already known as a string.
func (f *argField) checkExpr(v *fieldInfo, local string, text bool, used *usedIdents) string {
	member := "({ " + f.name + ": " + local + " }, \"" + f.name + "\""
	switch {
	case v.Kind == kindEnum:
		used.helper("reqOneOf")
		if v.RefName != "" {
			used.enumUse(v.RefName)
		}
		return "reqOneOf" + member + ", " + f.oneOf + ")"
	case v.Kind == kindInt || v.Kind == kindUint || v.Kind == kindTime || text:
		// checkRange and checkInstant refuse a value of another type.
	default:
		used.helper(primHelpers[v.Kind])
		local = primHelpers[v.Kind] + member + ")"
	}
	return v.checkedBounds().validatorCheck(local, f.path(), used)
}

// isText reports whether f is a text header argument, whose value request()
// checks against the header grammar.
func (f *argField) isText() bool { return f.tsType == tsString }

// optional reports whether every member is optional, so the whole object may
// be omitted.
func (a *endpointArgs) optional() bool {
	if len(a.params) > 0 || a.body != "" || a.formatted() {
		return false
	}
	for _, f := range slices.Concat(a.query, a.headers) {
		if !f.optional {
			return false
		}
	}
	return true
}

// validateEndpointTypes checks what needs the loaded types: that Params and
// Query fields are scalars, and that no two arguments of a row share a name,
// which its flattened TS arguments would merge, a check only a run writing
// TS makes. It records each endpoint's arguments for the emitter.
func (g *generator) validateEndpointTypes(engine *astEngine) (map[string]*endpointArgs, error) {
	out := make(map[string]*endpointArgs, len(g.endpoints))
	for i := range g.endpoints {
		e := &g.endpoints[i]
		args, err := g.resolveArgs(e, engine)
		if err != nil {
			return nil, err
		}
		if g.o.tsDir != "" {
			if err := args.checkNames(e); err != nil {
				return nil, err
			}
		}
		out[e.Name] = args
	}
	return out, nil
}

// resolveArgs builds e's arguments object from its loaded Params and Query.
func (g *generator) resolveArgs(e *endpoint, engine *astEngine) (*endpointArgs, error) {
	args := &endpointArgs{ifMatch: e.ifMatch}
	var err error
	if e.Params != (Type{}) {
		if args.params, err = scalarFields(e, roleParams, e.Params, engine); err != nil {
			return nil, err
		}
	}
	if e.Query != (Type{}) {
		if args.query, err = scalarFields(e, roleQuery, e.Query, engine); err != nil {
			return nil, err
		}
	}
	if e.Request != (Type{}) {
		forms := engine.requestForms()
		req := e.Request.named()
		args.body, args.request = forms.name(req), req
		args.bodyNull = forms.bodyType(req) != args.body
		args.checkBody = newSendChecks(engine).typeChecked(req)
	}
	if len(e.RequestTypes) > 0 {
		args.body, args.bodyTypes = tsBlob, e.RequestTypes
	}
	if args.headers, err = g.headerArgs(e); err != nil {
		return nil, err
	}
	return args, nil
}

// headerArgs are the arguments of e's own headers and its guard's, the first
// of its header parameters.
func (g *generator) headerArgs(e *endpoint) ([]argField, error) {
	var out []argField
	for _, h := range e.wireHeaders[:len(e.headers)+len(e.guard)] {
		name := headerArgName(h.name)
		if g.o.tsDir != "" && (!isValidTSIdent(name) || name == "__proto__") {
			return nil, fmt.Errorf("wiregen: endpoint %s header %q spells no TS argument: %q is not a TS identifier", e.Name, h.name, name)
		}
		doc := "Sent as the " + h.name + " header."
		if h.kinds != nil {
			doc = "Sent as the " + h.name + " header, " + kindsText(h.kinds) + "."
		}
		arg := argField{
			name: name, header: h.name, tsType: headerTSType(h.schema), optional: !h.required,
			doc: jsDoc(h.description, doc),
		}
		arg.value, arg.oneOf = headerValue(h.schema)
		out = append(out, arg)
	}
	return out, nil
}

// headerArgName is the TS argument of a header: its name in camel case,
// split at each hyphen (Fixture-As is fixtureAs).
func headerArgName(header string) string {
	var b strings.Builder
	for i, part := range strings.Split(strings.ToLower(header), "-") {
		if i > 0 && part != "" {
			part = strings.ToUpper(part[:1]) + part[1:]
		}
		b.WriteString(part)
	}
	return b.String()
}

// headerTSType is the TS type of a header argument whose value has
// httpwire's schema s: a string, an integer or a boolean.
func headerTSType(s map[string]any) string {
	switch s[kwType] {
	case schemaInteger:
		return tsNumber
	case schemaBoolean:
		return tsBoolean
	}
	return tsString
}

// headerValue is a header's value as httpwire's schema s of it states it,
// and an enum's values as a TS array. A guard header's own pattern is left to
// the guard, which alone holds a value to it.
func headerValue(s map[string]any) (v *fieldInfo, oneOf string) {
	if values, ok := s[kwEnum].([]string); ok {
		var list strings.Builder
		writeQuoted(&list, values, ", ")
		return &fieldInfo{Kind: kindEnum}, "[" + list.String() + "]"
	}
	switch b := (bounds{}); {
	case s[kwFormat] != nil:
		return &fieldInfo{Kind: kindTime}, ""
	case s[kwType] == schemaBoolean:
		return &fieldInfo{Kind: kindBool}, ""
	case s[kwType] == schemaInteger:
		b.min, _ = s["minimum"].(int64)
		b.max, _ = s["maximum"].(int64)
		b.hasRange = true
		return &fieldInfo{Kind: kindInt, Bounds: &b}, ""
	default:
		// A guard header states maxLength alone; its text is ASCII, a byte
		// for each character.
		b.maxBytes, _ = cmp.Or(s[maxBytesKeyword], s[kwMaxLength]).(int)
		b.minBytes, _ = s[minBytesKeyword].(int)
		return &fieldInfo{Kind: kindString, Bounds: &b}, ""
	}
}

// checkNames refuses two of e's arguments of one name.
func (a *endpointArgs) checkNames(e *endpoint) error {
	used := map[string]string{}
	for _, m := range a.members() {
		if prev, dup := used[m.name]; dup {
			return fmt.Errorf("wiregen: endpoint %s has argument %s from both %s and %s", e.Name, m.name, prev, m.role)
		}
		used[m.name] = m.role
	}
	return nil
}

// argMember is one argument name and the part of its endpoint it comes from.
type argMember struct{ name, role string }

// members lists every argument of a, each with the part of its endpoint it
// comes from.
func (a *endpointArgs) members() []argMember {
	var members []argMember
	for _, f := range a.params {
		members = append(members, argMember{f.name, roleParams})
	}
	for _, f := range a.query {
		members = append(members, argMember{f.name, roleQuery})
	}
	if a.body != "" {
		members = append(members, argMember{"body", "Request"})
	}
	if len(a.bodyTypes) > 1 {
		members = append(members, argMember{argBodyType, "RequestTypes"})
	}
	for _, f := range a.headers {
		members = append(members, argMember{f.name, roleHeaders})
	}
	if a.ifMatch {
		members = append(members, argMember{argIfMatch, "the If-Match tag"})
	}
	return members
}

// scalarFields returns wt's fields as arguments, refusing a field or list
// element that is no URL scalar in wiregen's reading of its type, which
// Derive takes for a TextUnmarshaler of another shape, or whose text reader
// the binder holds to a grammar the plan misses (TextRefusal), and, on a run writing
// TS, a field whose wire name is no TS identifier, which the client's
// arguments spell.
func scalarFields(e *endpoint, role string, wt Type, engine *astEngine) ([]argField, error) {
	ti := engine.byType[wt.named()] // a plain struct: checkURLArguments refused the rest
	label := wt.Name
	if strings.Contains(wt.Name, "[") {
		label = goName(wt)
	}
	fields := make([]argField, 0, len(ti.Fields))
	for i := range ti.Fields {
		f := &ti.Fields[i]
		at := fmt.Sprintf("wiregen: endpoint %s %s field %s.%s", e.Name, role, label, f.GoName)
		arg := argField{name: f.WireName, tsType: engine.requestForms().tsType(f), doc: f.Doc, optional: f.optionalIn(), value: f.urlValue()}
		scalar := f
		switch {
		case f.Kind == kindSlice:
			scalar = f.Elem
			arg.tsType, arg.list = engine.requestForms().tsType(f.Elem), true
		case f.Kind == kindQuoted && f.Bounds.decimal != nil:
			arg.value = engine.quotedArgument(ti, f)
		case f.Kind == kindQuoted && f.Quoted.Kind == kindBool:
			arg.value = f // the text true or false
		}
		if v := cmp.Or(arg.value.Elem, arg.value); v.Kind == kindEnum {
			arg.oneOf = enumValuesIdent + "." + v.RefName
		}
		if !urlScalar(scalar) {
			return nil, fmt.Errorf("%s is %s; a URL argument is a string, number, boolean, enum or time", at, scalar.TSType)
		}
		if scalar.TextRefusal != "" {
			return nil, fmt.Errorf("%s: %s", at, scalar.TextRefusal)
		}
		if engine.gen.o.tsDir != "" && !isValidTSIdent(f.WireName) {
			return nil, fmt.Errorf("%s has wire name %q, which is not a valid TS identifier", at, f.WireName)
		}
		fields = append(fields, arg)
	}
	return fields, nil
}

// quotedArgument is ti's ,string integer f in a URL, where the binder reads
// no ,string option: the text within the number's limits. They become f's
// own where no JSON carries ti, so its draws end there too.
func (e *astEngine) quotedArgument(ti *typeInfo, f *fieldInfo) *fieldInfo {
	v, b, c := *f, *f.Bounds, f.urlValue().checkedBounds()
	b.decimal = decimalText(&[2]int64{c.min, c.max}, false)
	v.Bounds = &b
	if len(e.requestForms().used[ti.Type]) == 0 {
		f.Bounds = &b
	}
	return &v
}

// urlScalar reports whether f is a string, number, boolean, enum or
// time.Time, which a URL argument carries as its text.
func urlScalar(f *fieldInfo) bool {
	switch f.Kind {
	case kindString, kindNumber, kindInt, kindUint, kindBool, kindQuoted, kindTime, kindEnum:
		return true
	}
	return false
}

// --- client generation ---

// clientState accumulates which shared plumbing the emitted endpoints use.
type clientState struct {
	used        *usedIdents
	checks      *sendChecks
	spec        bool
	functions   bool
	conditional bool
	notModified bool
	qs          bool
	blob        bool
	segments    bool
	headerText  bool
	unsendable  bool
	sentList    bool
	withDetail  bool // a client function decodes a typed detail
	sockets     bool
}

// generateClient writes the client module: per endpoint an arguments
// interface, the error union, a descriptor whose request() builds the
// transport's EndpointSpec and whose decode reads a success by its status,
// and for JSON and raw endpoints a function returning ClientResult; then
// ENDPOINTS, every descriptor by endpoint name, and the clientConstants.
func (g *generator) generateClient(w *strings.Builder, args map[string]*endpointArgs, engine *astEngine) {
	st := &clientState{used: newUsedIdents(), checks: newSendChecks(engine)}
	var body strings.Builder
	for i := range g.endpoints {
		e := &g.endpoints[i]
		emitEndpoint(&body, e, args[e.Name], st)
	}
	var checks strings.Builder
	st.checks.emit(&checks, st.used)

	details := g.errorDetails()
	for _, d := range details {
		st.used.decoderRef(decoderName(g.nameOfType(d.detail)))
		st.used.typeRef(g.nameOfType(d.detail))
	}
	w.WriteString(headerComment)
	g.emitClientImports(w, st)
	if st.functions {
		w.WriteString("/** Options of every generated client function, which it hands the transport unchanged: expect is the Account-Expect value. */\n")
		w.WriteString("export interface ClientOpts {\n  readonly signal?: globalThis.AbortSignal;\n  readonly timeoutMs?: number;\n  readonly expect?: string;\n  /** Sends the request with fetch's keepalive, so it can outlive the page; a body over 64 KiB is refused with nothing sent. */\n  readonly keepalive?: true;\n  /** Called before each pause after which a write is sent again, with what the last sending came back with. */\n  readonly onAgain?: (failure: ClientFailure<string>) => void;\n}\n\n")
	}
	if st.qs {
		w.WriteString("function qs(entries: readonly (readonly [string, string | number | boolean | readonly (string | number | boolean)[] | undefined])[]): string {\n")
		w.WriteString("  const p = new globalThis.URLSearchParams();\n")
		w.WriteString("  for (const [k, v] of entries) {\n")
		w.WriteString("    if (v === undefined) {\n      continue;\n    }\n")
		w.WriteString("    for (const one of typeof v === \"object\" ? v : [v]) {\n      p.append(k, globalThis.String(one));\n    }\n")
		w.WriteString("  }\n")
		w.WriteString("  const s = p.toString();\n")
		w.WriteString("  return s === \"\" ? \"\" : `?${s}`;\n")
		w.WriteString("}\n\n")
	}
	if st.functions || st.sockets {
		// A throwing argument getter answers no spec, which the transport
		// answers invalid without sending, and no address of a socket.
		w.WriteString("function buildSpec<S>(build: () => S): S | undefined {\n")
		w.WriteString("  try {\n    return build();\n  } catch {\n    return undefined;\n  }\n}\n\n")
	}
	if st.sockets {
		// encodeURIComponent throws on a lone surrogate, which buildSpec takes.
		w.WriteString("function socketAddress(spec: { readonly path: string } | undefined, account?: string): string | undefined {\n")
		w.WriteString("  if (spec === undefined || account === undefined) {\n    return spec?.path;\n  }\n")
		w.WriteString("  return `${spec.path}${spec.path.includes(\"?\") ? \"&\" : \"?\"}" + httpwire.AccountParam + "=${globalThis.encodeURIComponent(account)}`;\n")
		w.WriteString("}\n\n")
	}
	if st.unsendable {
		w.WriteString("function unsendable(check: () => unknown): boolean {\n")
		w.WriteString("  try {\n    check();\n    return false;\n  } catch {\n    return true;\n  }\n}\n\n")
	}
	if st.sentList {
		// The copy qs sends, each item checked, one or more for a required
		// list, which the binder refuses with none. Array.from reads an
		// ordinary array's hole as undefined, which no item's check takes.
		w.WriteString("function sentList<T>(v: readonly T[] | undefined, required: boolean, check: (e: T) => unknown, path: string): T[] {\n")
		w.WriteString("  const list = decodeArray(globalThis.Array.from(asArray(v, path)), (e) => (check(e as T), e as T), path);\n")
		w.WriteString("  if (required && list.length === 0) {\n    throw new globalThis.TypeError(`${path}: expected an item`);\n  }\n")
		w.WriteString("  return list;\n")
		w.WriteString("}\n\n")
	}
	w.WriteString(checks.String())
	if st.headerText {
		// Headers throws on a value past Latin-1, sends the rest as bytes
		// httpwire decodes otherwise and strips an edge space (Fetch
		// "normalize"); its PatternHeader is the declared text. A value that
		// is no string, which only an untyped caller can pass, is refused.
		w.WriteString("function unsafeHeader(v: unknown): boolean {\n")
		w.WriteString("  return typeof v !== \"string\" || !/^[\\x20-\\x7e]*$/.test(v) || v !== v.trim();\n")
		w.WriteString("}\n\n")
	}
	if st.segments {
		// WHATWG URL parsing drops a "." segment and pops a ".." one, and an
		// empty value leaves an empty segment, which fills no {name}
		// wildcard: none can name the argument.
		// A "/" or "\" is encoded as %2F or %5C, which the listener's gates
		// refuse in front of every route. encodeURIComponent throws on a
		// lone surrogate (ECMA-262 Encode). A value that is no string, which
		// only an untyped caller can pass, is refused.
		w.WriteString("function unsafeSegment(v: unknown): boolean {\n")
		w.WriteString("  return typeof v !== \"string\" || v === \"\" || v === \".\" || v === \"..\" || v.includes(\"/\") || v.includes(\"\\\\\") || /\\p{Cs}/u.test(v);\n")
		w.WriteString("}\n\n")
	}
	if st.blob {
		w.WriteString("function decodeBlob(v: unknown): globalThis.Blob {\n")
		w.WriteString("  if (!(v instanceof globalThis.Blob)) {\n    throw new globalThis.TypeError(\"$: expected Blob\");\n  }\n")
		w.WriteString("  return v;\n")
		w.WriteString("}\n\n")
	}
	if len(details) > 0 {
		g.emitDetailNarrowing(w, details, st.withDetail)
	}
	w.WriteString(body.String())
	g.emitEndpointsMap(w)
	g.emitClientConstants(w)
}

// emitEndpointsMap writes ENDPOINTS: each endpoint's descriptor keyed by its
// name, sorted by name, the rows a fake server answers from.
func (g *generator) emitEndpointsMap(w *strings.Builder) {
	w.WriteString("/** Every endpoint's descriptor, keyed by its name. */\n")
	w.WriteString("export const ENDPOINTS = {\n")
	for i := range g.endpoints {
		e := &g.endpoints[i]
		w.WriteString("  " + tsQuotedKey(e.Name) + ": " + descriptorName(e.tsName()) + ",\n")
	}
	w.WriteString("} as const;\n")
}

// emitEndpoint writes one endpoint's arguments interface, codes and error
// union, descriptor and, for JSON and raw endpoints, its function.
func emitEndpoint(w *strings.Builder, e *endpoint, args *endpointArgs, st *clientState) {
	fn := e.tsName()
	argsType := pascal(fn) + "Args"
	errType := pascal(fn) + "Error"
	desc := descriptorName(fn)
	codes := codesName(fn)
	if !args.empty() {
		emitArgsInterface(w, argsType, args, st.used)
	}
	w.WriteString("const " + codes + " = [")
	for i, er := range e.Errors {
		if i > 0 {
			w.WriteString(", ")
		}
		w.WriteString("\"" + string(er.Code) + "\"")
	}
	w.WriteString("] as const;\n\n")
	w.WriteString("export type " + errType + " = (typeof " + codes + ")[number];\n\n")
	w.WriteString("export type " + pascal(fn) + "FieldCode = " + errType + fieldCodeUnion + ";\n\n")
	emitReasons(w, e, pascal(fn)+"Reasons")

	param := ""
	if !args.empty() {
		param = argsName + ": " + argsType
	}
	doc := jsDoc(e.Summary, e.Description)
	if e.validator {
		emitConditionalRequest(w, e, codes, args, argsType, st)
	}
	w.WriteString(doc)
	w.WriteString("export const " + desc + " = {\n")
	w.WriteString("  name: \"" + tsStringLiteral(e.Name) + "\",\n")
	w.WriteString("  method: \"" + e.Method + "\",\n")
	w.WriteString("  path: \"" + e.Path + "\",\n")
	w.WriteString("  codes: " + codes + ",\n")
	w.WriteString("  statuses: " + statusList(e.Successes) + ",\n")
	st.spec = true
	statuses := answerStatuses(e)
	spec := tsEndpointSpec + "<" + statuses + ", \"" + e.Method + "\">"
	refused := ""
	if args.mayRefuse() {
		refused = " | undefined"
	}
	if e.validator {
		st.conditional = true
		w.WriteString("  request: " + requestName(fn) + ",\n")
	} else {
		w.WriteString("  request(" + param + "): " + spec + refused + " {\n")
		emitRequestBody(w, e, codes, args, st)
		w.WriteString("  },\n")
	}
	result, decode := endpointResult(e, st)
	w.WriteString("  decode: " + decode + ",\n")
	w.WriteString("} as const;\n\n")
	if e.Kind == endpointSocket {
		st.sockets = true
		emitAddress(w, e, args)
	}
	if !e.hasFunction() {
		return
	}
	st.functions = true
	st.notModified = st.notModified || e.validator
	st.withDetail = st.withDetail || detailed(e.Errors)
	w.WriteString(doc)
	emitFunction(w, e, args, param, result)
}

// emitAddress writes the function that gives the address of e, a Socket: its
// path and query, and the account a page was built for, which a page can give
// a WebSocket nowhere else.
func emitAddress(w *strings.Builder, e *endpoint, args *endpointArgs) {
	fn := e.tsName()
	sig, call := argsName+": "+pascal(fn)+"Args", argsName
	switch {
	case args.empty():
		sig, call = "", ""
	case args.optional():
		sig += " = {}"
	}
	doc, account := "", ""
	if e.account {
		param := "account: string"
		if !e.sessionOnly {
			param = "account: string | undefined"
		}
		sig, account = joinParams(sig, param), ", account"
		doc = " account is the Account-Hint of the answer the page was built from"
		if !e.sessionOnly {
			doc += ", undefined for an API key"
		}
		doc += "."
	}
	w.WriteString("/** The address of " + e.Name + " for new WebSocket(), or undefined for an argument that no address holds." + doc + " */\n")
	w.WriteString("export function " + addressName(fn) + "(" + sig + "): string | undefined {\n")
	w.WriteString("  return buildSpec(() => socketAddress(" + descriptorName(fn) + ".request(" + call + ")" + account + "));\n}\n\n")
}

// fieldCodeUnion is httpwire's fixed field codes as a TS union tail, the
// codes a row's field takes beside its own union's.
var fieldCodeUnion = func() string {
	var b strings.Builder
	for _, c := range httpwire.FieldCodes() {
		b.WriteString(` | "` + string(c) + `"`)
	}
	return b.String()
}()

// emitFunction writes e's client function, whose parameter list starts with
// param and whose success type is result.
func emitFunction(w *strings.Builder, e *endpoint, args *endpointArgs, param, result string) {
	fn := e.tsName()
	argsType := pascal(fn) + "Args"
	errType := pascal(fn) + "Error"
	desc := descriptorName(fn)
	sig := param
	call := argsName
	switch {
	case args.empty():
		call = ""
	case args.optional():
		sig = argsName + ": " + argsType + " = {}"
	}
	slots := conditionalSlots(args, argsType)
	if e.validator {
		sig = joinParams(slots.impl, argIfNoneMatch+"?: string")
		call = joinParams(slots.call, argIfNoneMatch)
	}
	sig = joinParams(sig, "opts?: ClientOpts")
	typeArgs := result + ", " + errType + ", " + answerStatuses(e)
	plain := tsClientResult + "<" + typeArgs + ">"
	request := "clientRequest<" + typeArgs + ">(buildSpec(() => " + desc + ".request(" + call + ")), " + desc + ".decode, opts)"
	if detailed(e.Errors) {
		plain = "Detailed<" + plain + ">"
		request = "withDetail(" + request + ")"
	}
	returns := plain
	if e.validator {
		returns += " | " + tsNotModified
		emitConditionalOverloads(w, fn, slots, plain, returns)
	}
	w.WriteString("export function " + fn + "(" + sig + "): globalThis.Promise<" + returns + "> {\n")
	// A request() that refused an argument answers undefined, which the
	// transport answers invalid without sending.
	w.WriteString("  return " + request + ";\n")
	w.WriteString("}\n\n")
}

// emitConditionalOverloads writes a conditional GET's two signatures: called
// without a validator its result has no 304 arm, since the transport answers
// NotModified only to a request that sent If-None-Match. The validator is a
// parameter of its own, not an arguments member, so no value typed as the
// arguments object can carry one the result type does not show.
func emitConditionalOverloads(w *strings.Builder, fn string, slots argSlots, plain, returns string) {
	w.WriteString("export function " + fn + "(" + slots.untagged + ", " + argIfNoneMatch + "?: undefined, opts?: ClientOpts): globalThis.Promise<" + plain + ">;\n")
	w.WriteString("export function " + fn + "(" + slots.tagged + ", " + argIfNoneMatch + ": string | undefined, opts?: ClientOpts): globalThis.Promise<" + returns + ">;\n")
}

// emitConditionalRequest writes a conditional GET's request function, which
// its descriptor holds: given a validator it returns the ConditionalSpec the
// transport may answer NotModified for, without one the plain EndpointSpec.
func emitConditionalRequest(w *strings.Builder, e *endpoint, codes string, args *endpointArgs, argsType string, st *clientState) {
	slots := conditionalSlots(args, argsType)
	statuses := answerStatuses(e)
	plain := tsEndpointSpec + "<" + statuses + ", \"GET\">"
	cond := tsConditionalSpec + "<" + statuses + ">"
	refused := ""
	if args.mayRefuse() {
		refused = " | undefined"
	}
	name := requestName(e.tsName())
	either := "): " + cond + " | " + plain + refused
	w.WriteString("function " + name + "(" + slots.tagged + ", " + argIfNoneMatch + ": string): " + cond + refused + ";\n")
	w.WriteString("function " + name + "(" + slots.untagged + ", " + argIfNoneMatch + "?: undefined): " + plain + refused + ";\n")
	w.WriteString("function " + name + "(" + slots.untagged + ", " + argIfNoneMatch + "?: string" + either + ";\n")
	w.WriteString("function " + name + "(" + slots.impl + ", " + argIfNoneMatch + "?: string" + either + " {\n")
	var body strings.Builder
	emitRequestBody(&body, e, codes, args, st)
	for line := range strings.Lines(body.String()) {
		w.WriteString(strings.TrimPrefix(line, "  "))
	}
	w.WriteString("}\n\n")
}

// argSlots is a conditional row's arguments slot as each of its signatures
// declares it, and what its function passes on to request().
type argSlots struct {
	tagged, untagged, impl, call string
}

// conditionalSlots keeps a conditional row's arguments slot whatever args
// holds, so the validator is always the second argument: a signature taking
// one cannot leave an optional slot before it (TS1016), and an empty slot is
// still a slot. The untagged signatures let an optional or empty slot be
// omitted.
func conditionalSlots(args *endpointArgs, argsType string) argSlots {
	switch {
	case args.empty():
		return argSlots{tagged: argsName + ": undefined", untagged: argsName + "?: undefined", impl: "_" + argsName + "?: undefined", call: "undefined"}
	case args.optional():
		return argSlots{tagged: argsName + ": " + argsType + " | undefined", untagged: argsName + "?: " + argsType, impl: argsName + ": " + argsType + " = {}", call: argsName}
	}
	p := argsName + ": " + argsType
	return argSlots{tagged: p, untagged: p, impl: p, call: argsName}
}

// joinParams joins two parameter or argument lists, either of which may be
// empty.
func joinParams(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return a + ", " + b
}

// answerStatuses renders the 2xx statuses of e's spec answers as a TS union
// of literals, in order, or never when it has none: the S of its spec and of
// its success result, which a direct clientRequest call infers from answers.
func answerStatuses(e *endpoint) string {
	var statuses []string
	for _, s := range e.Successes {
		if is2xx(s.Status) {
			statuses = append(statuses, strconv.Itoa(s.Status))
		}
	}
	if len(statuses) == 0 {
		return "never"
	}
	return strings.Join(statuses, " | ")
}

// emitReasons writes the reasons each code of e's union may carry, in the
// union's order; an open set also takes any other string.
func emitReasons(w *strings.Builder, e *endpoint, name string) {
	if len(e.reasons) == 0 {
		return
	}
	w.WriteString("export interface " + name + " {\n")
	for _, er := range e.Errors {
		set, ok := e.reasons[er.Code]
		if !ok {
			continue
		}
		alts := make([]string, 0, len(set.Listed)+1)
		for _, r := range set.Listed {
			alts = append(alts, "\""+tsStringLiteral(r)+"\"")
		}
		if set.Open {
			// string & {} keeps the listed literals in an editor's completions,
			// which a bare string would absorb.
			alts = append(alts, "(string & {})")
		}
		w.WriteString("  readonly " + tsPropName(string(er.Code)) + ": " + strings.Join(alts, " | ") + ";\n")
	}
	w.WriteString("}\n\n")
}

// statusList renders successes' statuses as a TS array literal, in order.
func statusList(successes []success) string {
	statuses := make([]string, len(successes))
	for i, s := range successes {
		statuses[i] = strconv.Itoa(s.Status)
	}
	return "[" + strings.Join(statuses, ", ") + "]"
}

// emitArgsInterface writes the exported arguments interface.
func emitArgsInterface(w *strings.Builder, name string, args *endpointArgs, used *usedIdents) {
	w.WriteString("export interface " + name + " {\n")
	member := func(doc, n, ts string, optional bool) {
		writeDoc(w, doc, "  ")
		q := ""
		if optional {
			q = "?"
		}
		w.WriteString("  readonly " + n + q + ": " + ts + ";\n")
	}
	for _, group := range [][]argField{args.params, args.query} {
		for _, f := range group {
			useArgType(f.tsType, used)
			ts := f.tsType
			if f.list {
				ts = "readonly " + ts + "[]"
			}
			member(f.doc, f.name, ts, f.optional)
		}
	}
	switch {
	case len(args.bodyTypes) == 1:
		member(jsDoc("", "Sent as the request body, as "+args.bodyTypes[0]+"."), "body", args.body, false)
	case len(args.bodyTypes) > 1:
		member(jsDoc("", "Sent as the request body, as bodyType."), "body", args.body, false)
		var types strings.Builder
		writeQuoted(&types, args.bodyTypes, " | ")
		member(jsDoc("", "The body's media type."), argBodyType, types.String(), false)
	case args.bodyNull:
		used.typeRef(args.body)
		member("", "body", args.body+" | null", false)
	case args.body != "":
		used.typeRef(args.body)
		member("", "body", args.body, false)
	}
	for _, f := range args.headers {
		member(f.doc, f.name, f.tsType, f.optional)
	}
	if args.ifMatch {
		member(jsDoc("", "The tag a read of the row answered, sent as If-Match."), argIfMatch, tsString, false)
	}
	w.WriteString("}\n\n")
}

// useArgType records an enum-typed argument's import.
func useArgType(ts string, used *usedIdents) {
	if ts != tsString && ts != tsNumber && ts != tsBoolean {
		used.typeRef(ts)
	}
}

// emitRequestBody writes request()'s statements, building the EndpointSpec.
func emitRequestBody(w *strings.Builder, e *endpoint, codes string, args *endpointArgs, st *clientState) {
	// Each path argument is read once: a getter could answer a checked value
	// first and an unsafe one to the encoding read.
	for i, p := range args.params {
		local := segmentLocal(i)
		w.WriteString("    const " + local + " = args." + p.name + ";\n")
		text := p.tsType != tsNumber && p.tsType != tsBoolean
		if text {
			st.segments = true
			w.WriteString("    if (unsafeSegment(" + local + ")) {\n      return undefined;\n    }\n")
		}
		check := p.checkExpr(p.value, local, text, st.used)
		emitSendCheck(w, "", check, check != local, st)
	}
	for i := range args.query {
		emitQueryCheck(w, &args.query[i], i, st)
	}
	emitBodyCheck(w, args, st)
	sendsHeaders := emitSpecHeaders(w, args, st)
	w.WriteString("    return {\n")
	w.WriteString("      method: \"" + e.Method + "\",\n")
	w.WriteString("      path: " + pathExpr(e.Path, args, st) + ",\n")
	w.WriteString("      operation: \"" + tsStringLiteral(e.Name) + "\",\n")
	w.WriteString("      route: \"" + tsStringLiteral(e.Method+" "+e.Path) + "\",\n")
	w.WriteString("      wire: WIRE_VERSION,\n")
	if sendsHeaders {
		w.WriteString("      headers,\n")
	}
	switch {
	case len(args.bodyTypes) == 1:
		w.WriteString("      body: { kind: \"bytes\", value: args.body, type: \"" + tsStringLiteral(args.bodyTypes[0]) + "\" },\n")
	case len(args.bodyTypes) > 1:
		w.WriteString("      body: { kind: \"bytes\", value: args.body, type: args." + argBodyType + " },\n")
	case args.checkBody:
		w.WriteString("      body: { kind: \"json\", value: body },\n")
	case args.body != "":
		w.WriteString("      body: { kind: \"json\", value: args.body },\n")
	}
	w.WriteString("      answers: " + answersLiteral(e) + ",\n")
	if e.setsAccount {
		w.WriteString("      setsAccount: true,\n")
	}
	if e.validator {
		// The member is absent, not undefined, when the page holds no copy.
		w.WriteString("      ...(" + argIfNoneMatch + " === undefined ? {} : { " + argIfNoneMatch + " }),\n")
	}
	w.WriteString("      codes: " + codes + ",\n")
	w.WriteString("      noEffect: " + flaggedList(e, "no_effect") + ",\n")
	w.WriteString("      preLookup: " + flaggedList(e, "pre_lookup") + ",\n")
	switch {
	case e.windowMs > 0:
		w.WriteString("      replay: { windowMs: " + strconv.FormatInt(e.windowMs, 10) + " },\n")
	case e.gone != "":
		w.WriteString("      replay: { tag: true, gone: \"" + tsStringLiteral(e.gone) + "\" },\n")
	case e.resend == httpwire.ResendTag:
		w.WriteString("      replay: { tag: true },\n")
	}
	w.WriteString("    };\n")
}

// emitSpecHeaders writes the statements building request()'s headers
// record, reporting whether the spec carries one.
func emitSpecHeaders(w *strings.Builder, args *endpointArgs, st *clientState) bool {
	if !args.formatted() && len(args.headers) == 0 {
		return false
	}
	// No prototype, so a header named __proto__ is an own entry.
	w.WriteString("    const headers: globalThis.Record<string, string> = globalThis.Object.create(null);\n")
	for i := range args.headers {
		h := &args.headers[i]
		st.headerText = st.headerText || h.isText()
		emitHeaderArg(w, h, i, st)
	}
	if args.ifMatch {
		emitFormatted(w, formatTag, argIfMatch, headerIfMatch)
	}
	return true
}

// flaggedList renders the codes of e's union whose x-error-codes entry
// carries flag as true, in the union's order, as a TS array literal.
func flaggedList(e *endpoint, flag string) string {
	var codes []string
	for _, er := range e.Errors {
		if on, _ := er.entry[flag].(bool); on {
			codes = append(codes, "\""+tsStringLiteral(string(er.Code))+"\"")
		}
	}
	return "[" + strings.Join(codes, ", ") + "]"
}

// answersLiteral renders the spec's answers: each 2xx success status and
// the body the document declares at it, the shape the transport reads it by.
// A redirect row's statuses stay out: the transport refuses a spec answering
// outside 2xx, and only a navigation follows one.
func answersLiteral(e *endpoint) string {
	successes := e.Successes
	parts := make([]string, 0, len(successes))
	for i, s := range successes {
		if !is2xx(s.Status) {
			continue
		}
		shape := `{ body: "none" }`
		switch {
		case e.Kind == endpointRaw && i == 0:
			shape = bytesAnswer(e.ContentTypes)
		case e.Kind == endpointEventStream && i == 0:
			shape = bytesAnswer([]string{"text/event-stream"})
		case e.Kind == endpointJSON && s.Response != (Type{}):
			shape = `{ body: "json" }`
		}
		parts = append(parts, strconv.Itoa(s.Status)+": "+shape)
	}
	if len(parts) == 0 {
		return "{}"
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}

// bytesAnswer renders a bytes answer of the given media types.
func bytesAnswer(types []string) string {
	quoted := make([]string, len(types))
	for i, ct := range types {
		quoted[i] = "\"" + tsStringLiteral(ct) + "\""
	}
	return `{ body: "bytes", types: [` + strings.Join(quoted, ", ") + `] }`
}

// formatterImports are the httpwire header formatters the client of
// endpoints imports: one per header some endpoint formats.
func formatterImports(endpoints []endpoint) []string {
	for i := range endpoints {
		if endpoints[i].ifMatch {
			return []string{formatTag}
		}
	}
	return nil
}

// formatTag is the @cplieger/httpwire formatter of the If-Match value.
const formatTag = "ifMatchHeader"

// emitFormatted writes the statements that set header from args.<arg>
// through httpwire's formatter, answering no request when it refuses the
// value.
func emitFormatted(w *strings.Builder, formatter, arg, header string) {
	w.WriteString("    const " + arg + " = " + formatter + "(args." + arg + ");\n")
	w.WriteString("    if (" + arg + " === undefined) {\n      return undefined;\n    }\n")
	w.WriteString("    headers[\"" + header + "\"] = " + arg + ";\n")
}

// emitHeaderArg writes the statements that set the i-th header argument h's
// header from its text, an optional one only when it is an own property of
// the arguments, as a query field is read, and not undefined. The argument
// is read once: a getter could answer a value first and undefined after.
func emitHeaderArg(w *strings.Builder, h *argField, i int, st *clientState) {
	read := argsName + "." + h.name
	if h.optional {
		read = "globalThis.Object.hasOwn(" + argsName + ", \"" + h.name + "\") ? " + read + " : undefined"
	}
	local := "hdr" + strconv.Itoa(i)
	w.WriteString("    const " + local + " = " + read + ";\n")
	value := local
	if !h.isText() {
		value = "globalThis.String(" + local + ")"
	}
	set := "headers[\"" + tsStringLiteral(h.header) + "\"] = " + value + ";"
	if h.isText() {
		cond := "unsafeHeader(" + local + ")"
		if h.optional {
			cond = local + " !== undefined && " + cond
		}
		w.WriteString("    if (" + cond + ") {\n      return undefined;\n    }\n")
	}
	guard := ""
	if h.optional {
		guard = local + " !== undefined && "
	}
	check := h.checkExpr(h.value, local, h.isText(), st.used)
	emitSendCheck(w, guard, check, check != local, st)
	if h.optional {
		w.WriteString("    if (" + local + " !== undefined) {\n      " + set + "\n    }\n")
		return
	}
	w.WriteString("    " + set + "\n")
}

// queryRead is the expression reading query argument f.
func queryRead(f *argField) string {
	read := argsName + "." + f.name
	if f.optional {
		// An omitted __proto__ or constructor would read the inherited
		// prototype or Object, which qs then iterates or stringifies.
		read = "globalThis.Object.hasOwn(" + argsName + ", \"" + f.name + "\") ? " + read + " : undefined"
	}
	return read
}

// queryLocal names request()'s local holding the i-th query argument, read
// once.
func queryLocal(i int) string { return "qry" + strconv.Itoa(i) }

// emitBodyCheck writes request()'s check of a JSON body holding a value
// sendChecks reads; a null named map body has none to check.
func emitBodyCheck(w *strings.Builder, args *endpointArgs, st *clientState) {
	if !args.checkBody {
		return
	}
	w.WriteString("    const body = args.body;\n")
	guard := ""
	if args.bodyNull {
		guard = "body !== null && "
	}
	emitSendCheck(w, guard, st.checks.call(args.request, "body"), true, st)
}

// emitSendCheck writes the statement answering no request when check, a TS
// expression that throws on a value failing request()'s checks, throws;
// guard prefixes the condition, and on false nothing is written.
func emitSendCheck(w *strings.Builder, guard, check string, on bool, st *clientState) {
	if !on {
		return
	}
	st.unsendable = true
	w.WriteString("    if (" + guard + "unsendable(() => " + strings.TrimSuffix(check, ";") + ")) {\n      return undefined;\n    }\n")
}

// emitQueryCheck writes request()'s read of the i-th query argument q and
// its check.
func emitQueryCheck(w *strings.Builder, q *argField, i int, st *clientState) {
	local := queryLocal(i)
	w.WriteString("    const " + local + " = " + queryRead(q) + ";\n")
	guard := ""
	if q.optional {
		guard = local + " !== undefined && "
	}
	if !q.list {
		emitSendCheck(w, guard, q.checkExpr(q.value, local, false, st.used), true, st)
		return
	}
	// request() checks a copy of the list, and qs sends the copy once it is
	// checked, so a getter item is read once. The copy runs inside
	// unsendable, so a list sentList refuses answers undefined, a required
	// one left undefined included.
	sent, copied := queryListLocal(i), "qryCopy"+strconv.Itoa(i)
	st.sentList, st.unsendable = true, true
	st.used.helper("asArray")
	st.used.helper(helperDecodeArray)
	item := q.checkExpr(q.value.Elem, "e", false, st.used)
	w.WriteString("    let " + sent + ": readonly " + q.tsType + "[] | undefined;\n")
	w.WriteString("    if (" + guard + "unsendable(() => {\n")
	w.WriteString("      const " + copied + " = sentList(" + local + ", " + strconv.FormatBool(!q.optional) + ", (e) => " + item + ", " + q.path() + ");\n")
	ind := "      "
	if q.optional {
		// An empty list sends no value, which the binder reads as absent
		// and counts against no bound.
		w.WriteString("      if (" + copied + ".length > 0) {\n")
		ind += "  "
	}
	w.WriteString(ind + q.value.Bounds.validatorCheck(copied, q.path(), st.used) + ";\n")
	if q.optional {
		w.WriteString("      }\n")
	}
	w.WriteString("      " + sent + " = " + copied + ";\n")
	w.WriteString("    })) {\n      return undefined;\n    }\n")
}

// queryListLocal names request()'s local holding the copy of the i-th
// query argument, a list, that it checks and qs sends.
func queryListLocal(i int) string { return "qryList" + strconv.Itoa(i) }

// segmentLocal names request()'s local holding the i-th path argument;
// arguments are read as members of args, so no argument name collides.
func segmentLocal(i int) string { return "seg" + strconv.Itoa(i) }

// pathExpr renders the request path: the path with each placeholder
// percent-encoded from its segmentLocal, then the query folded in.
func pathExpr(path string, args *endpointArgs, st *clientState) string {
	expr := "\"" + path + "\""
	if len(args.params) > 0 {
		expr = path
		for i, p := range args.params {
			expr = strings.Replace(expr, "{"+p.name+"}", "${globalThis.encodeURIComponent(globalThis.String("+segmentLocal(i)+"))}", 1)
		}
		expr = "`" + expr + "`"
	}
	if len(args.query) == 0 {
		return expr
	}
	st.qs = true
	entries := make([]string, 0, len(args.query))
	for i := range args.query {
		f, read := &args.query[i], queryLocal(i)
		if f.list {
			read = queryListLocal(i)
		}
		entries = append(entries, "[\""+f.name+"\", "+read+"]")
	}
	return expr + " + qs([" + strings.Join(entries, ", ") + "])"
}

// endpointResult returns e's success type and its descriptor's decode, which
// takes the answer's status and decodes the body that status declares.
func endpointResult(e *endpoint, st *clientState) (tsType, decode string) {
	successes := e.Successes
	bodies := make([]successBody, len(successes))
	for i, s := range successes {
		if e.Kind == endpointRaw && i == 0 {
			st.blob = true
			bodies[i] = successBody{tsType: tsBlob, call: "decodeBlob(v)"}
			continue
		}
		bodies[i] = jsonBody(s, st)
	}
	return statusDispatch(successes, bodies)
}

// successBody is one success response's TypeScript type and its decode call
// on v.
type successBody struct {
	tsType, call string
}

// jsonBody returns the success body that decodes s's Response as JSON, an
// array of it when s.Array is set, or the value undefined when it is zero.
func jsonBody(s success, st *clientState) successBody {
	if s.Response == (Type{}) {
		return successBody{tsType: tsUndefined, call: tsUndefined}
	}
	tn := st.checks.engine.gen.nameOfType(s.Response)
	dec := decoderName(tn)
	st.used.typeRef(tn)
	st.used.decoderRef(dec)
	if s.Array {
		// encoding/json writes a nil slice as null, so an array body reads it
		// as [], as a required slice field does.
		st.used.helper(helperDecodeArray)
		if s.NullElem {
			return successBody{tsType: "(" + tn + " | null)[]", call: "v === null ? [] : decodeArray(v, (el) => el === null ? null : " + dec + "(el), \"$\")"}
		}
		return successBody{tsType: tn + "[]", call: "v === null ? [] : decodeArray(v, " + dec + ", \"$\")"}
	}
	return successBody{tsType: tn, call: dec + "(v)"}
}

// statusDispatch returns the union of the bodies successes declare and a
// decode that picks the body by status, in successes' order, and throws on
// any other status in the decoders' TypeError form, which the transport
// reports as a decode failure.
func statusDispatch(successes []success, bodies []successBody) (tsType, decode string) {
	statuses := make([]string, len(successes))
	for i, s := range successes {
		statuses[i] = strconv.Itoa(s.Status)
	}
	var union []string
	readsBody := false
	for _, b := range bodies {
		if !slices.Contains(union, b.tsType) {
			union = append(union, b.tsType)
		}
		readsBody = readsBody || b.call != tsUndefined
	}
	tsType = strings.Join(union, " | ")
	// tsc's noUnusedParameters passes a parameter named with a leading _.
	v := "_v"
	if readsBody {
		v = "v"
	}
	refuse := "throw new globalThis.TypeError(\"$: expected status " + orList(statuses) + "\");"
	head := "(" + v + ": unknown, status: number): " + tsType + " => {\n"
	if len(successes) == 1 {
		return tsType, head + "    if (status !== " + statuses[0] + ") {\n      " + refuse + "\n    }\n    return " + bodies[0].call + ";\n  }"
	}
	var sw strings.Builder
	for i, b := range bodies {
		sw.WriteString("      case " + statuses[i] + ":\n        return " + b.call + ";\n")
	}
	return tsType, head + "    switch (status) {\n" + sw.String() + "      default:\n        " + refuse + "\n    }\n  }"
}

// orList joins items as "a", "a or b" or "a, b or c".
func orList(items []string) string {
	if len(items) == 1 {
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " or " + items[len(items)-1]
}

// jsDoc renders summary and description as JSDoc, or "" when both are empty.
func jsDoc(summary, description string) string {
	text := strings.TrimSpace(strings.TrimSpace(summary) + "\n\n" + strings.TrimSpace(description))
	if text == "" {
		return ""
	}
	return linesToJSDoc(strings.Split(text, "\n"))
}

// emitClientImports writes the client's imports: the transport, the
// validators helper, the decoders and the types the endpoints use.
func (g *generator) emitClientImports(w *strings.Builder, st *clientState) {
	var types []string
	if st.spec {
		types = append(types, tsEndpointSpec)
	}
	if st.functions {
		types = append(types, tsClientFailure, tsClientResult)
		w.WriteString("import { clientRequest } from \"" + transportModule + "\";\n")
	}
	if st.conditional {
		types = append(types, tsConditionalSpec)
	}
	if st.notModified {
		types = append(types, tsNotModified)
	}
	slices.Sort(types)
	if len(types) > 0 {
		w.WriteString("import type { " + strings.Join(types, ", ") + " } from \"" + transportModule + "\";\n")
	}
	if formatters := formatterImports(g.endpoints); len(formatters) > 0 {
		w.WriteString("import { " + strings.Join(formatters, ", ") + " } from \"@cplieger/httpwire\";\n")
	}
	var helpers []string
	for _, h := range validatorsExports {
		if st.used.helpers[h] {
			helpers = append(helpers, h)
		}
	}
	if len(helpers) > 0 {
		w.WriteString("import { " + strings.Join(helpers, ", ") + " } from \"" + moduleImport(validatorsFile) + "\";\n")
	}
	if decoders := slices.Sorted(maps.Keys(st.used.decoders)); len(decoders) > 0 {
		w.WriteString("import { " + strings.Join(decoders, ", ") + " } from \"" + moduleImport(decodersFile) + "\";\n")
	}
	if len(st.used.enums) > 0 {
		w.WriteString("import { " + enumValuesIdent + " } from \"" + moduleImport(typesFile) + "\";\n")
	}
	if types := slices.Sorted(maps.Keys(st.used.types)); len(types) > 0 {
		w.WriteString("import type { " + strings.Join(types, ", ") + " } from \"" + moduleImport(typesFile) + "\";\n")
	}
	w.WriteString("\n")
}

// errorDetails is each code of the endpoints' unions that declares a detail
// type, once, in first-seen order: ERROR_CODES' order.
func (g *generator) errorDetails() []errorRef {
	var out []errorRef
	seen := map[errcode.Code]bool{}
	for i := range g.endpoints {
		for _, er := range g.endpoints[i].Errors {
			if er.detail != (Type{}) && !seen[er.Code] {
				seen[er.Code] = true
				out = append(out, er)
			}
		}
	}
	return out
}

// detailIdents are the names emitDetailNarrowing binds in the client.
var detailIdents = []string{"ErrorDetails", "DetailArm", "Detailed", "withDetail"}

// emitDetailNarrowing writes ErrorDetails, each detailed code's type; the
// Detailed result type, whose http arm carries detail as its code's type;
// and withDetail, which decodes an http failure's detail with its
// ERROR_CODES entry's decoder and answers decode when it does not hold, only
// when a client function calls it, as noUnusedLocals refuses it unused. A
// detail on a code that declares none stays in the envelope alone, since a
// later version of the API may give the code one.
func (g *generator) emitDetailNarrowing(w *strings.Builder, details []errorRef, withDetail bool) {
	w.WriteString("/** Each error code's typed detail, for the codes that declare one. */\n")
	w.WriteString("export interface ErrorDetails {\n")
	for _, d := range details {
		w.WriteString("  readonly " + tsQuotedKey(string(d.Code)) + ": " + g.nameOfType(d.detail) + ";\n")
	}
	w.WriteString("}\n\n")
	w.WriteString("type DetailArm<R, C> = C extends keyof ErrorDetails\n")
	w.WriteString("  ? globalThis.Omit<R, \"code\" | \"detail\"> & { readonly code: C; readonly detail?: ErrorDetails[C] }\n")
	w.WriteString("  : globalThis.Omit<R, \"code\"> & { readonly code: C };\n\n")
	w.WriteString("/** R with an http failure's detail typed by its code. */\n")
	w.WriteString("export type Detailed<R> = R extends { readonly failure: \"http\"; readonly code: infer C } ? DetailArm<R, C> : R;\n\n")
	if withDetail {
		w.WriteString(withDetailFunc)
	}
}

const withDetailFunc = `async function withDetail<R>(answer: globalThis.Promise<R>): globalThis.Promise<Detailed<R>> {
  const r = await answer;
  const v = r as { readonly failure?: unknown; readonly code?: unknown; readonly status?: unknown; readonly headers?: unknown; readonly mayHaveRun?: unknown; readonly envelope?: { readonly detail?: unknown } };
  const entry = v.failure === "http" && typeof v.code === "string" && globalThis.Object.hasOwn(ERROR_CODES, v.code)
    ? (ERROR_CODES as globalThis.Record<string, { readonly detail?: (d: unknown) => unknown }>)[v.code]
    : undefined;
  const raw = v.envelope?.detail;
  if (entry?.detail === undefined || raw === undefined) {
    return r as unknown as Detailed<R>;
  }
  try {
    return { ...r, detail: entry.detail(raw) } as unknown as Detailed<R>;
  } catch {
    return { ok: false, failure: "decode", status: v.status, headers: v.headers, mayHaveRun: v.mayHaveRun } as unknown as Detailed<R>;
  }
}

`
