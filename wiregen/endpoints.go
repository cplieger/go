package wiregen

import (
	"errors"
	"fmt"
	"maps"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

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
)

// String returns json, raw, event-stream or redirect, or Kind(n) for a value
// outside the constants.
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
	Code   string
	Status int
}

// success is one success response an endpoint answers: Response as JSON at
// Status, or no body when Response is zero.
type success struct {
	Response Type // zero: no body
	Status   int  // zero on the first entry only: the kind's default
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
	// on '.' and '_' and joins the parts in camel case ("notes.read" is
	// notesRead, "session.sign_in" is sessionSignIn). The TS name names the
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
	// Security are the operation's alternatives, in order: a request must
	// satisfy one of them. nil: public.
	Security []securityRequirement
	// Successes are the success responses it answers, each status once, the
	// first the primary, which the client's decode tries first. No Successes,
	// or a zero first Status, is the kind's default: 200, 204 for
	// endpointJSON with no Response, 302 for endpointRedirect. Only
	// endpointJSON sets Response or Array; a 204 never has one, and a 202
	// may go without one for work not done when it answers.
	// An endpointRaw or endpointEventStream endpoint's later ones are a
	// bodiless 204, an endpointEventStream's first is 200, and an
	// endpointRedirect's are redirects.
	Successes []success
	// The reasons each code carries, the header parameters its fields give
	// it, and whether it takes an If-Match tag or an If-None-Match validator.
	reasons     map[string]httpwire.ReasonSet
	wireHeaders []wireHeader
	// headers are the row's Headers fields, each one client argument.
	headers []httpwire.HeaderField
	// windowMs is a Keyed row's idempotency window, which its spec carries
	// as replay, the member the transport reads keyedness from; zero on any
	// other.
	windowMs    int64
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
}

// securityRequirement is one OpenAPI Security Requirement Object
// (https://spec.openapis.org/oas/v3.1.0#security-requirement-object): every
// scheme it names must be satisfied together, each with its role list, which
// OAS 3.1 allows for the http, apiKey and mutualTLS schemes wiregen declares.
// A nil list emits []. An empty requirement makes the operation's security
// optional.
type securityRequirement map[string][]string

// successes returns e's success responses, the primary first with its
// status resolved to the kind's default when zero.
func (e *endpoint) successes() []success {
	var primary success
	if len(e.Successes) > 0 {
		primary = e.Successes[0]
	}
	if primary.Status == 0 {
		switch {
		case e.Kind == endpointRedirect:
			primary.Status = http.StatusFound
		case e.Kind == endpointJSON && primary.Response == (Type{}):
			primary.Status = http.StatusNoContent
		default:
			primary.Status = http.StatusOK
		}
	}
	out := make([]success, 0, max(1, len(e.Successes)))
	out = append(out, primary)
	if len(e.Successes) > 1 {
		out = append(out, e.Successes[1:]...)
	}
	return out
}

// Event is one named frame of an event-stream endpoint, whose data is a JSON
// Data.
type Event struct {
	Data Type
	Name string
}

// endpointMethods is the closed set of allowed endpoint.Method values.
var endpointMethods = map[string]bool{
	http.MethodGet: true, http.MethodPost: true, http.MethodPut: true, http.MethodPatch: true, http.MethodDelete: true,
}

// pathTemplate is path with each placeholder's name dropped, so two routes
// that match the same requests compare equal.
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
// each after the first with its first letter upper-cased. validateEndpoint
// refuses an empty part first.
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

// codesName is the module-private constant holding the codes of the
// endpoint whose TS name is fn, from which its error union is derived.
func codesName(fn string) string { return fn + "Codes" }

// clientReserved are the identifiers every client file binds or exports
// itself, which no endpoint-derived name may take.
var clientReserved = []string{
	"clientRequest", tsClientResult, tsEndpointSpec, "ClientOpts", "qs", "decodeBlob", "unsafeSegment", "unsafeHeader", "buildSpec", "unsendable", "noDetail", "ENDPOINTS",
	tsConditionalSpec, tsNotModified,
}

// The transport module's types a client imports: the spec, a call's
// result, and a conditional GET's spec and its 304 result.
const (
	tsClientResult    = "ClientResult"
	tsEndpointSpec    = "EndpointSpec"
	tsConditionalSpec = "ConditionalSpec"
	tsNotModified     = "NotModified"
)

// validateEndpoints rejects a structurally invalid endpoint table before any
// package is loaded, claiming each endpoint's identifiers in taken on a
// run writing TS.
// Field-level checks that need the loaded types are validateEndpointTypes'.
func (g *generator) validateEndpoints(taken map[string]string) error {
	names, routes, paths, tsNames := map[string]bool{}, map[string]string{}, map[string]string{}, map[string]string{}
	for i := range g.endpoints {
		e := &g.endpoints[i]
		if err := validateEndpoint(e); err != nil {
			return err
		}
		if names[e.Name] {
			return fmt.Errorf("wiregen: endpoint name %s is registered twice", e.Name)
		}
		names[e.Name] = true
		if g.o.tsDir != "" {
			if err := claimTSName(e, tsNames, taken); err != nil {
				return err
			}
		}
		if err := claimRoute(e, paths, routes); err != nil {
			return err
		}
		if err := validateEndpointErrors(e); err != nil {
			return err
		}
	}
	return nil
}

// claimRoute claims e's path template and route, refusing a path differing
// from a claimed one only in placeholder names and a route claimed twice.
func claimRoute(e *endpoint, paths, routes map[string]string) error {
	template := pathTemplate(e.Path)
	if prev, ok := paths[template]; ok && prev != e.Path {
		return fmt.Errorf("wiregen: paths %s and %s differ only in placeholder names, which OpenAPI forbids (https://spec.openapis.org/oas/v3.1.0#paths-object)", prev, e.Path)
	}
	paths[template] = e.Path
	route := e.Method + " " + template
	if prev, dup := routes[route]; dup {
		return fmt.Errorf("wiregen: endpoints %s and %s are both %s %s", prev, e.Name, e.Method, e.Path)
	}
	routes[route] = e.Name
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

// validateEndpoint checks one endpoint's own fields.
func validateEndpoint(e *endpoint) error {
	if e.Name == "" {
		return errors.New("wiregen: an endpoint has no Name")
	}
	if slices.Contains(strings.Split(e.Name, "."), "") {
		return fmt.Errorf("wiregen: endpoint name %q has an empty dot-separated part", e.Name)
	}
	for seg := range strings.SplitSeq(e.Name, ".") {
		if slices.Contains(strings.Split(seg, "_"), "") {
			return fmt.Errorf("wiregen: endpoint name %q has an empty underscore-separated part", e.Name)
		}
	}
	if e.Method == http.MethodHead {
		return fmt.Errorf("wiregen: endpoint %s is a HEAD row, which httpwire does not take: its GET row answers HEAD with no body, so declare the GET row", e.Name)
	}
	if !endpointMethods[e.Method] {
		return fmt.Errorf("wiregen: endpoint %s has unknown method %q", e.Name, e.Method)
	}
	if err := validatePath(e.Name, e.Path); err != nil {
		return err
	}
	if err := validateKind(e); err != nil {
		return err
	}
	if err := validateSuccesses(e); err != nil {
		return err
	}
	if e.Request != (Type{}) && e.Method == http.MethodGet {
		return fmt.Errorf("wiregen: endpoint %s is a GET and cannot take a Request body", e.Name)
	}
	if (len(pathParams(e.Path)) > 0) != (e.Params != (Type{})) {
		return fmt.Errorf("wiregen: endpoint %s must set Params exactly when its path has placeholders", e.Name)
	}
	return nil
}

// validateKind checks the fields each kind allows besides its successes.
func validateKind(e *endpoint) error {
	if (e.Kind == endpointRaw) != (len(e.ContentTypes) > 0) {
		return fmt.Errorf("wiregen: endpoint %s must set ContentTypes exactly when it is kind raw", e.Name)
	}
	if err := validateContentTypes(e); err != nil {
		return err
	}
	if e.Kind == endpointEventStream || e.Kind == endpointRedirect {
		if e.Method != http.MethodGet {
			return fmt.Errorf("wiregen: endpoint %s is kind %s and must be a GET", e.Name, e.Kind)
		}
	}
	return nil
}

// validateContentTypes refuses a content type that is no media type, one
// carrying parameters, and one media type listed twice, compared as
// mime.ParseMediaType lowers it. The transport matches an answer by type
// and subtype alone, so a parameter would never be checked.
func validateContentTypes(e *endpoint) error {
	seen := map[string]bool{}
	for _, ct := range e.ContentTypes {
		// ParseMediaType also takes a Content-Disposition's bare token, so the
		// type/subtype shape (RFC 9110 section 8.3.1) is checked apart.
		m, _, err := mime.ParseMediaType(ct)
		if typ, sub, ok := strings.Cut(m, "/"); err != nil || !ok || typ == "" || sub == "" {
			return fmt.Errorf("wiregen: endpoint %s content type %q is not a media type", e.Name, ct)
		}
		if strings.Contains(ct, ";") {
			return fmt.Errorf("wiregen: endpoint %s content type %q carries parameters; list it as %s", e.Name, ct, m)
		}
		if seen[m] {
			return fmt.Errorf("wiregen: endpoint %s lists content type %s twice", e.Name, ct)
		}
		seen[m] = true
	}
	return nil
}

// isRedirectStatus reports whether st is a status an endpointRedirect endpoint
// answers.
func isRedirectStatus(st int) bool {
	switch st {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// isSuccess2xx reports whether st is a success status a non-redirect kind
// answers. 205 is excluded: it carries no content and asks the user agent to reset its
// view (RFC 9110 section 15.3.6), which no generated function can act on.
func isSuccess2xx(st int) bool {
	return st >= 200 && st <= 299 && st != http.StatusResetContent
}

// validateSuccesses checks each of e's successes against its kind and its
// place, and that no status repeats.
func validateSuccesses(e *endpoint) error {
	successes := e.successes()
	seen := make(map[int]bool, len(successes))
	for i := range successes {
		s := &successes[i]
		if s.Status == 0 {
			return fmt.Errorf("wiregen: endpoint %s success %d has no Status; every success after the first states its status", e.Name, i+1)
		}
		if err := validateSuccess(e, s, i == 0); err != nil {
			return err
		}
		if seen[s.Status] {
			return fmt.Errorf("wiregen: endpoint %s lists success status %d twice; drop one", e.Name, s.Status)
		}
		seen[s.Status] = true
	}
	return nil
}

// validateSuccess checks one success's status and body against e's kind.
func validateSuccess(e *endpoint, s *success, primary bool) error {
	hasBody := s.Response != (Type{})
	if e.Kind != endpointJSON && (hasBody || s.Array) {
		return fmt.Errorf("wiregen: endpoint %s is kind %s, so its success %d cannot set Response or Array; drop them, since only kind json answers a JSON body", e.Name, e.Kind, s.Status)
	}
	if s.Array && !hasBody {
		return fmt.Errorf("wiregen: endpoint %s success %d sets Array without a Response; set Response to the element type or drop Array", e.Name, s.Status)
	}
	if e.Kind == endpointRedirect {
		if !isRedirectStatus(s.Status) {
			return fmt.Errorf("wiregen: endpoint %s is kind redirect and has success status %d, which is not a redirect; use 301, 302, 303, 307 or 308", e.Name, s.Status)
		}
		return nil
	}
	if !isSuccess2xx(s.Status) {
		return fmt.Errorf("wiregen: endpoint %s has success status %d, which is not a 2xx other than 205; list a failure in Errors instead", e.Name, s.Status)
	}
	if e.Kind == endpointEventStream && primary && s.Status != http.StatusOK {
		return fmt.Errorf("wiregen: endpoint %s is kind event-stream and answers %d first; an EventSource reads a stream only from a 200 (https://html.spec.whatwg.org/multipage/server-sent-events.html), so its first success is 200", e.Name, s.Status)
	}
	return validateSuccessBody(e, s, primary)
}

// validateSuccessBody checks a non-redirect success's body against its
// status: a 204 never has a body, and a JSON success goes without one only
// at 204, or at 202 for work not done when it answers (RFC 9110 section
// 15.3.3); the client reads either as a none answer. A raw endpoint's transport
// reads every 2xx as a Blob, so only its first success answers a body, and
// an event stream's later successes are bodiless like a raw one's.
func validateSuccessBody(e *endpoint, s *success, primary bool) error {
	hasBody := s.Response != (Type{})
	switch {
	case hasBody && s.Status == http.StatusNoContent:
		return fmt.Errorf("wiregen: endpoint %s success 204 sets a Response, but a 204 has no body; drop Response or use another 2xx", e.Name)
	case e.Kind == endpointJSON && !hasBody && s.Status != http.StatusNoContent && s.Status != http.StatusAccepted:
		return fmt.Errorf("wiregen: endpoint %s success %d has no Response, but only a 204 or a 202 has no body; set Response or use 204 or 202", e.Name, s.Status)
	case e.Kind == endpointRaw && primary && s.Status == http.StatusNoContent:
		return fmt.Errorf("wiregen: endpoint %s is kind raw and answers 204 first, but its first success answers a %s body; use another 2xx", e.Name, strings.Join(e.ContentTypes, " or "))
	case e.Kind != endpointJSON && !primary && s.Status != http.StatusNoContent:
		return fmt.Errorf("wiregen: endpoint %s is kind %s, whose only success after the first is a 204 with no body, and has success status %d; use 204", e.Name, e.Kind, s.Status)
	}
	return nil
}

// validateEndpointErrors refuses a code listed twice. Each code's grammar
// is httpwire's catalog's to check: a row's code must be in the catalog,
// which refuses one outside errcode's grammar.
func validateEndpointErrors(e *endpoint) error {
	seen := map[string]bool{}
	for _, er := range e.Errors {
		if seen[er.Code] {
			return fmt.Errorf("wiregen: endpoint %s lists error %s twice", e.Name, er.Code)
		}
		seen[er.Code] = true
	}
	return nil
}

func isAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// validatePath checks that path is absolute, holds only RFC 3986 path
// characters outside its placeholders, and that its {name} placeholders are
// balanced, unnested, unique TS identifiers. The character rule is what lets
// the client embed the path in a string or template literal unescaped.
func validatePath(epName, path string) error {
	if !strings.HasPrefix(path, "/") {
		return fmt.Errorf("wiregen: endpoint %s path %q must start with /", epName, path)
	}
	seen := map[string]bool{}
	for rest := path; rest != ""; {
		i := strings.IndexAny(rest, "{}")
		if i < 0 {
			i = len(rest)
		}
		if bad := badPathLiteral(rest[:i]); bad >= 0 {
			c, _ := utf8.DecodeRuneInString(rest[bad:])
			return fmt.Errorf("wiregen: endpoint %s path %q has %q, which is not a URL path character or a complete pct-encoding", epName, path, string(c))
		}
		if i == len(rest) {
			break
		}
		n, err := placeholderAt(epName, path, rest[i:], seen)
		if err != nil {
			return err
		}
		rest = rest[i+n:]
	}
	return nil
}

// placeholderAt checks the placeholder rest starts with, records its name in
// seen and returns its length in bytes.
func placeholderAt(epName, path, rest string, seen map[string]bool) (int, error) {
	if rest[0] == '}' {
		return 0, fmt.Errorf("wiregen: endpoint %s path %q has unbalanced '}'", epName, path)
	}
	end := strings.IndexByte(rest, '}')
	if end < 0 {
		return 0, fmt.Errorf("wiregen: endpoint %s path %q has unbalanced '{'", epName, path)
	}
	name := rest[1:end]
	switch {
	case strings.Contains(name, "{"):
		return 0, fmt.Errorf("wiregen: endpoint %s path %q has nested '{'", epName, path)
	case !isValidTSIdent(name):
		return 0, fmt.Errorf("wiregen: endpoint %s path %q placeholder {%s} is not a valid identifier", epName, path, name)
	case seen[name]:
		return 0, fmt.Errorf("wiregen: endpoint %s path %q has duplicate placeholder {%s}", epName, path, name)
	}
	seen[name] = true
	return end + 1, nil
}

// badPathLiteral returns the offset of the first byte of lit that is not an
// RFC 3986 pchar, a segment slash or the start of a "%" HEXDIG HEXDIG
// pct-encoding (https://www.rfc-editor.org/rfc/rfc3986#section-3.3), or -1.
func badPathLiteral(lit string) int {
	for i := 0; i < len(lit); i++ {
		c := lit[i]
		switch {
		case c == '%':
			if i+2 >= len(lit) || !isHexDigit(lit[i+1]) || !isHexDigit(lit[i+2]) {
				return i
			}
			i += 2
		case !isAlnum(c) && !strings.ContainsRune("-._~!$&'()*+,;=:@/", rune(c)):
			return i
		}
	}
	return -1
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// argField is one member of an endpoint's arguments object.
type argField struct {
	// check is a ,string integer's bounds, which request() checks before
	// sending; nil for any other argument.
	check    *bounds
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
	request string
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

// segmentParams are the path params a caller can set to a segment no
// request may carry; a number or boolean never spells one.
func (a *endpointArgs) segmentParams() []argField {
	var out []argField
	for _, p := range a.params {
		if p.tsType != tsNumber && p.tsType != tsBoolean {
			out = append(out, p)
		}
	}
	return out
}

// mayRefuse reports whether request() may answer no request: a formatted
// header, a path param or a text header can refuse its argument.
func (a *endpointArgs) mayRefuse() bool {
	return a.formatted() || len(a.segmentParams()) > 0 || slices.ContainsFunc(a.headers, func(f argField) bool { return f.isText() }) ||
		a.checkBody || slices.ContainsFunc(slices.Concat(a.params, a.query), func(f argField) bool { return f.check != nil })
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

// validateEndpointTypes checks what needs the loaded types: that Params
// fields match the placeholders and are required scalars, that Query fields
// are scalars, and that no two arguments of a row share a name, which its
// flattened TS arguments would merge, a check only a run writing TS makes.
// It records each endpoint's arguments for the emitter.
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
		if args.params, err = paramsFields(e, engine); err != nil {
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
		args.body, args.request = forms.name(e.Request.Name), e.Request.Name
		args.bodyNull = forms.bodyType(e.Request.Name) != args.body
		args.checkBody = newSendChecks(engine).typeChecked(e.Request.Name)
	}
	if len(e.RequestTypes) > 0 {
		args.body, args.bodyTypes = tsBlob, e.RequestTypes
	}
	for _, h := range e.headers {
		name := headerArgName(h.Name)
		if g.o.tsDir != "" && !isValidTSIdent(name) {
			return nil, fmt.Errorf("wiregen: endpoint %s Headers field %q spells no TS argument: %q is not a TS identifier", e.Name, h.Name, name)
		}
		args.headers = append(args.headers, argField{
			name: name, header: h.Name, tsType: headerTSType(h.Schema), optional: !h.Required,
			doc: jsDoc("", "Sent as the "+h.Name+" header."),
		})
	}
	return args, nil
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

// paramsFields returns e's Params fields, which must be required and name
// exactly the path's placeholders.
func paramsFields(e *endpoint, engine *astEngine) ([]argField, error) {
	fields, err := scalarFields(e, roleParams, e.Params, engine)
	if err != nil {
		return nil, err
	}
	got := make([]string, 0, len(fields))
	for _, f := range fields {
		if f.optional {
			return nil, fmt.Errorf("wiregen: endpoint %s Params field %s is optional, but a path segment is always present", e.Name, f.name)
		}
		got = append(got, f.name)
	}
	want := pathParams(e.Path)
	if !slices.Equal(slices.Sorted(slices.Values(want)), slices.Sorted(slices.Values(got))) {
		return nil, fmt.Errorf("wiregen: endpoint %s Params fields %v differ from its path placeholders %v", e.Name, got, want)
	}
	return fields, nil
}

// scalarFields returns wt's fields as arguments, refusing any that is not a
// URL scalar or, in a Query, a list of one, and, on a run writing TS, any
// whose wire name is no TS identifier, which the client's arguments spell.
func scalarFields(e *endpoint, role string, wt Type, engine *astEngine) ([]argField, error) {
	ti := engine.byName[wt.Name] // a plain struct: checkURLArguments refused the rest
	label := wt.Name
	if sp, ok := engine.gen.instances[wt.Name]; ok {
		label = sp.text()
	}
	fields := make([]argField, 0, len(ti.Fields))
	for i := range ti.Fields {
		f := &ti.Fields[i]
		at := fmt.Sprintf("wiregen: endpoint %s %s field %s.%s", e.Name, role, label, f.GoName)
		arg := argField{name: f.WireName, tsType: f.TSType, doc: f.Doc, optional: f.optionalIn()}
		switch {
		case f.Kind == kindSlice:
			if why := listRefusal(f, role); why != "" {
				return nil, errors.New(at + " " + why)
			}
			arg.tsType, arg.list, arg.check = f.Elem.TSType, true, f.Bounds
		case f.Kind == kindQuoted && f.Bounds.decimal != nil:
			arg.check = f.Bounds
		case f.Null:
			return nil, errors.New(at + " is an httpwire.Null; a URL argument is never null")
		case !urlScalar(f):
			return nil, fmt.Errorf("%s is %s; a URL argument is a string, number, boolean, enum or time, and a Query field may also be a list of one whose type declares Count", at, f.TSType)
		}
		if engine.gen.o.tsDir != "" && !isValidTSIdent(f.WireName) {
			return nil, fmt.Errorf("%s has wire name %q, which is not a valid TS identifier", at, f.WireName)
		}
		fields = append(fields, arg)
	}
	return fields, nil
}

// listRefusal returns why slice field f of a role type is no query list, or
// "": the binder decodes a list only in a query, from a slice type declaring
// Count, not behind a pointer, one URL scalar per occurrence
// (httpwire docs/binder.md "Building the API").
func listRefusal(f *fieldInfo, role string) string {
	switch {
	case role != roleQuery:
		return "is a list; a path segment holds one value, so only a Query field may be a list"
	case f.Ptrs > 0:
		return "is a list behind a pointer; omitempty makes a query list optional"
	case f.Bounds == nil || !f.Bounds.hasCount:
		return "is a list with no Count; a query list's type declares Count() (lo, hi int), the fewest and most values it takes"
	case f.Elem.Ptrs > 0:
		return "is a list of pointers; a query list's element is one value"
	case !urlScalar(f.Elem):
		return "is a list of " + f.Elem.TSType + "; a query list's element is a string, number, boolean, enum or time"
	}
	return ""
}

// urlScalar reports whether f is a string, number, boolean, enum or
// time.Time, which a URL argument carries as its text.
func urlScalar(f *fieldInfo) bool {
	switch f.Kind {
	case kindSlice, kindMap, kindStruct, kindRaw, kindBytes, kindRefused:
		return false
	}
	return true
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
	withDetail  bool // a client function decodes a typed detail
	noDetail    bool // a client function's codes declare no detail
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
		st.used.decoderRef(decoderName(d.detail.Name))
		st.used.typeRef(d.detail.Name)
	}
	w.WriteString(headerComment)
	g.emitClientImports(w, st)
	if st.functions {
		w.WriteString("/** Options of every generated client function, which it hands the transport unchanged: key is a Keyed row's Idempotency-Key, expect the Account-Expect value. */\n")
		w.WriteString("export interface ClientOpts {\n  readonly signal?: globalThis.AbortSignal;\n  readonly timeoutMs?: number;\n  readonly key?: string;\n  readonly expect?: string;\n}\n\n")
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
	if st.functions {
		// A throwing argument getter answers no spec, which the transport
		// answers invalid without sending.
		w.WriteString("function buildSpec<S>(build: () => S): S | undefined {\n")
		w.WriteString("  try {\n    return build();\n  } catch {\n    return undefined;\n  }\n}\n\n")
	}
	if st.unsendable {
		w.WriteString("function unsendable(check: () => unknown): boolean {\n")
		w.WriteString("  try {\n    check();\n    return false;\n  } catch {\n    return true;\n  }\n}\n\n")
	}
	w.WriteString(checks.String())
	if st.headerText {
		// Headers throws on a value past Latin-1, sends the rest as bytes
		// httpwire decodes otherwise and strips an edge space (Fetch
		// "normalize"); its PatternHeader is the declared text.
		w.WriteString("function unsafeHeader(v: string): boolean {\n")
		w.WriteString("  return !/^[\\x20-\\x7e]*$/.test(v) || v !== v.trim();\n")
		w.WriteString("}\n\n")
	}
	if st.segments {
		// WHATWG URL parsing drops a "." segment and pops a ".." one, and an
		// empty segment routes to another path: none can name the argument.
		// encodeURIComponent throws on a lone surrogate (ECMA-262 Encode).
		w.WriteString("function unsafeSegment(v: string): boolean {\n")
		w.WriteString("  return v === \"\" || v === \".\" || v === \"..\" || /\\p{Cs}/u.test(v);\n")
		w.WriteString("}\n\n")
	}
	if st.blob {
		w.WriteString("function decodeBlob(v: unknown): globalThis.Blob {\n")
		w.WriteString("  if (!(v instanceof globalThis.Blob)) {\n    throw new globalThis.TypeError(\"$: expected Blob\");\n  }\n")
		w.WriteString("  return v;\n")
		w.WriteString("}\n\n")
	}
	if len(details) > 0 {
		emitDetailNarrowing(w, details, st.withDetail)
	}
	if st.noDetail {
		w.WriteString(noDetailFunc)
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
		w.WriteString("\"" + er.Code + "\"")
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
	w.WriteString("  statuses: " + statusList(e.successes()) + ",\n")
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
	if !e.hasFunction() {
		return
	}
	st.functions = true
	st.notModified = st.notModified || e.validator
	st.withDetail = st.withDetail || detailed(e.Errors)
	st.noDetail = st.noDetail || !detailed(e.Errors)
	w.WriteString(doc)
	emitFunction(w, e, args, param, result)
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
	} else {
		request = "noDetail(" + request + ")"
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
	for _, s := range e.successes() {
		if !isRedirectStatus(s.Status) {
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
		w.WriteString("  readonly " + tsPropName(er.Code) + ": " + strings.Join(alts, " | ") + ";\n")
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
		if p.tsType != tsNumber && p.tsType != tsBoolean {
			st.segments = true
			w.WriteString("    if (unsafeSegment(" + local + ")) {\n      return undefined;\n    }\n")
		}
		emitSendCheck(w, "", p.check.validatorCheck(local, "\"$\"", st.used), p.check != nil, st)
	}
	for i := range args.query {
		emitQueryCheck(w, &args.query[i], queryLocal(i), st)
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
	if e.windowMs > 0 {
		w.WriteString("      replay: { windowMs: " + strconv.FormatInt(e.windowMs, 10) + " },\n")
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
		emitHeaderArg(w, h, i)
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
			codes = append(codes, "\""+tsStringLiteral(er.Code)+"\"")
		}
	}
	return "[" + strings.Join(codes, ", ") + "]"
}

// answersLiteral renders the spec's answers: each 2xx success status and
// the body the document declares at it, the shape the transport reads it by.
// A redirect row's statuses stay out: the transport refuses a spec answering
// outside 2xx, and only a navigation follows one.
func answersLiteral(e *endpoint) string {
	successes := e.successes()
	parts := make([]string, 0, len(successes))
	for i, s := range successes {
		if isRedirectStatus(s.Status) {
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
func emitHeaderArg(w *strings.Builder, h *argField, i int) {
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
// once when request() checks it.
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
// expression that throws on a value the binder refuses, throws; guard
// prefixes the condition, and on false nothing is written.
func emitSendCheck(w *strings.Builder, guard, check string, on bool, st *clientState) {
	if !on {
		return
	}
	st.unsendable = true
	w.WriteString("    if (" + guard + "unsendable(() => " + strings.TrimSuffix(check, ";") + ")) {\n      return undefined;\n    }\n")
}

// emitQueryCheck writes request()'s read of query argument q into local and
// its check, for an argument with one.
func emitQueryCheck(w *strings.Builder, q *argField, local string, st *clientState) {
	if q.check == nil {
		return
	}
	w.WriteString("    const " + local + " = " + queryRead(q) + ";\n")
	guard := local + " !== undefined && "
	if q.list && q.optional {
		// An empty list sends no value, which the binder reads as absent
		// and counts against no bound.
		guard += local + ".length > 0 && "
	}
	emitSendCheck(w, guard, q.check.validatorCheck(local, "\"$\"", st.used), true, st)
}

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
		f := &args.query[i]
		read := queryRead(f)
		if f.check != nil {
			read = queryLocal(i)
		}
		entries = append(entries, "[\""+f.name+"\", "+read+"]")
	}
	return expr + " + qs([" + strings.Join(entries, ", ") + "])"
}

// endpointResult returns e's success type and its descriptor's decode, which
// takes the answer's status and decodes the body that status declares.
func endpointResult(e *endpoint, st *clientState) (tsType, decode string) {
	successes := e.successes()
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
	t := s.Response
	if t == (Type{}) {
		return successBody{tsType: tsUndefined, call: tsUndefined}
	}
	tn := t.Name
	dec := decoderName(t.Name)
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
	refuse := "throw new globalThis.TypeError(`$: expected status " + orList(statuses) + ", got ${status}`);"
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
		types = append(types, tsClientResult)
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
	if types := slices.Sorted(maps.Keys(st.used.types)); len(types) > 0 {
		w.WriteString("import type { " + strings.Join(types, ", ") + " } from \"" + moduleImport(typesFile) + "\";\n")
	}
	w.WriteString("\n")
}

// errorDetails is each code of the endpoints' unions that declares a detail
// type, once, in first-seen order: ERROR_CODES' order.
func (g *generator) errorDetails() []errorRef {
	var out []errorRef
	seen := map[string]bool{}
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
// ERROR_CODES entry's decoder and answers decode when it does not hold or
// the code declares no detail, only when a client function calls it, as
// noUnusedLocals refuses it unused.
func emitDetailNarrowing(w *strings.Builder, details []errorRef, withDetail bool) {
	w.WriteString("/** Each error code's typed detail, for the codes that declare one. */\n")
	w.WriteString("export interface ErrorDetails {\n")
	for _, d := range details {
		w.WriteString("  readonly " + tsQuotedKey(d.Code) + ": " + d.detail.Name + ";\n")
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
  const v = r as { readonly failure?: unknown; readonly code?: unknown; readonly status?: unknown; readonly headers?: unknown; readonly envelope?: { readonly detail?: unknown } };
  const entry = v.failure === "http" && typeof v.code === "string" && globalThis.Object.hasOwn(ERROR_CODES, v.code)
    ? (ERROR_CODES as globalThis.Record<string, { readonly detail?: (d: unknown) => unknown }>)[v.code]
    : undefined;
  const raw = v.envelope?.detail;
  if (entry === undefined || raw === undefined) {
    return r as unknown as Detailed<R>;
  }
  try {
    if (entry.detail === undefined) {
      throw new globalThis.TypeError("$.detail: the code declares no detail");
    }
    return { ...r, detail: entry.detail(raw) } as unknown as Detailed<R>;
  } catch {
    return { ok: false, failure: "decode", status: v.status, headers: v.headers } as unknown as Detailed<R>;
  }
}

`

// noDetailFunc answers decode for an http failure carrying a detail, which
// a row whose codes declare none never answers: httpwire writes
// internal_error in its place.
const noDetailFunc = `async function noDetail<R>(answer: globalThis.Promise<R>): globalThis.Promise<R> {
  const r = await answer;
  const v = r as { readonly failure?: unknown; readonly status?: unknown; readonly headers?: unknown; readonly envelope?: { readonly detail?: unknown } };
  return v.failure === "http" && v.envelope?.detail !== undefined
    ? ({ ok: false, failure: "decode", status: v.status, headers: v.headers } as unknown as R)
    : r;
}

`
