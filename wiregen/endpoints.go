package wiregen

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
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
	entry  map[string]any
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
	// Name is the operationId and the ENDPOINTS key. Its TS name is the
	// camel join of its dot-separated parts ("notes.read" is notesRead),
	// which names the function, the <name>Endpoint descriptor and, with its
	// first letter upper-cased, the Error union and the Args interface.
	Name   string
	Method string
	Path   string
	// ContentTypes are an endpointRaw endpoint's 2xx media types, one or more,
	// required there and only there.
	ContentTypes []string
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
	// endpointJSON sets Response or Array, a 204 exactly when it has none.
	// An endpointRaw or endpointEventStream endpoint's later ones are a
	// bodiless 204, an endpointEventStream's first is 200, and an
	// endpointRedirect's are redirects.
	Successes []success
	// The reasons each code carries, the header parameters its fields give
	// it, whether its function takes an action's attempt (keyed), and
	// whether it takes an If-Match tag or an If-None-Match validator.
	reasons     map[string]httpwire.ReasonSet
	wireHeaders []wireHeader
	// windowMs is a Keyed row's idempotency window, which its descriptor
	// carries for a client resending with one key; zero on any other.
	windowMs    int64
	Kind        endpointKind
	keyed       bool
	ifMatch     bool
	conditional bool
}

// securityRequirement is one OpenAPI Security Requirement Object
// (https://spec.openapis.org/oas/v3.1.0#security-requirement-object): every
// scheme it names must be satisfied together, each with its role list, which
// OAS 3.1 allows for the http, apiKey and mutualTLS schemes wiregen declares.
// A nil list emits []. An empty requirement makes the operation's security
// optional.
type securityRequirement map[string][]string

// Server is one OpenAPI Server Object
// (https://spec.openapis.org/oas/v3.1.0#server-object), an address a
// table's listener answers on ([WithServers]). URL may hold {name}
// placeholders, each defined by one of Variables.
type Server struct {
	Variables   map[string]ServerVariable
	URL         string
	Description string
}

// ServerVariable is one OpenAPI Server Variable Object
// (https://spec.openapis.org/oas/v3.1.0#server-variable-object). Default is
// required and, when Enum is set, one of its values.
type ServerVariable struct {
	Default     string
	Description string
	Enum        []string
}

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

// tsName is e's TS name: its Name's dot-separated parts joined, each after
// the first with its first letter upper-cased. validateEndpoint refuses an
// empty part first.
func (e *endpoint) tsName() string {
	parts := strings.Split(e.Name, ".")
	for i := 1; i < len(parts); i++ {
		parts[i] = pascal(parts[i])
	}
	return strings.Join(parts, "")
}

// descriptorName is the exported descriptor constant of the endpoint whose
// TS name is fn.
func descriptorName(fn string) string { return fn + "Endpoint" }

// requestName is the module-private request function of the conditional
// endpoint whose TS name is fn, which its descriptor holds as request.
func requestName(fn string) string { return fn + "Request" }

// codesName is the module-private constant holding the codes of the
// endpoint whose TS name is fn, from which its error union is derived.
func codesName(fn string) string { return fn + "Codes" }

// clientReserved are the identifiers every client file binds or exports
// itself, which no endpoint-derived name may take.
var clientReserved = []string{
	"clientRequest", tsClientResult, tsEndpointSpec, "ClientOpts", "KeyedOpts", "qs", "decodeBlob", "unsafeSegment", "ENDPOINTS",
	tsExpect, tsKeyedResult, tsActionState, tsPrepared, tsConditionalSpec, tsNotModified,
}

// The transport module's types a client imports: the spec, a call's
// result, the expected account, a keyed call's result and its
// attempt's state and prepared request, and a conditional GET's spec and
// its 304 result.
const (
	tsClientResult    = "ClientResult"
	tsEndpointSpec    = "EndpointSpec"
	tsExpect          = "Expect"
	tsKeyedResult     = "KeyedResult"
	tsActionState     = "ActionState"
	tsPrepared        = "Prepared"
	tsConditionalSpec = "ConditionalSpec"
	tsNotModified     = "NotModified"
)

// checkDocumentOnly records DocumentOnly as a set, refusing every name that
// is no endpoint.
func (g *generator) checkDocumentOnly() error {
	g.documentOnly = map[string]bool{}
	for _, n := range g.DocumentOnly {
		g.documentOnly[n] = true
	}
	rows := make(map[string]bool, len(g.endpoints))
	for i := range g.endpoints {
		rows[g.endpoints[i].Name] = true
	}
	var unknown []string
	for n := range g.documentOnly {
		if !rows[n] {
			unknown = append(unknown, strconv.Quote(n))
		}
	}
	slices.Sort(unknown)
	if len(unknown) > 0 {
		return fmt.Errorf("wiregen: DocumentOnly names no row %s", strings.Join(unknown, ", "))
	}
	return nil
}

// clientEndpoints is every endpoint the TS files carry, by name: all but the
// DocumentOnly rows.
func (g *generator) clientEndpoints() []*endpoint {
	var out []*endpoint
	for i := range g.endpoints {
		if !g.documentOnly[g.endpoints[i].Name] {
			out = append(out, &g.endpoints[i])
		}
	}
	return out
}

// validateEndpoints rejects a structurally invalid endpoint table before any
// package is loaded, claiming each client endpoint's identifiers in taken.
// Names, routes and paths are the document's, so every row is checked; TS
// names only the client module's rows bind. Field-level checks that need the
// loaded types are validateEndpointTypes'.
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
		if !g.documentOnly[e.Name] {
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
	ids := []string{descriptorName(fn), codesName(fn), pascal(fn) + "Error", pascal(fn) + "Args"}
	if len(e.reasons) > 0 {
		ids = append(ids, pascal(fn)+"Reasons")
	}
	if e.hasFunction() {
		ids = append(ids, fn)
	}
	if e.conditional {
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

// hasFunction reports whether the client emits a function for e.
func (e *endpoint) hasFunction() bool { return e.Kind == endpointJSON || e.Kind == endpointRaw }

// validateEndpoint checks one endpoint's own fields.
func validateEndpoint(e *endpoint) error {
	if e.Name == "" {
		return errors.New("wiregen: an endpoint has no Name")
	}
	if slices.Contains(strings.Split(e.Name, "."), "") {
		return fmt.Errorf("wiregen: endpoint name %q has an empty dot-separated part", e.Name)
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
// status: a 204 exactly when it has no body. A raw endpoint's transport
// reads every 2xx as a Blob, so only its first success answers a body, and
// an event stream's later successes are bodiless like a raw one's.
func validateSuccessBody(e *endpoint, s *success, primary bool) error {
	hasBody := s.Response != (Type{})
	switch {
	case hasBody && s.Status == http.StatusNoContent:
		return fmt.Errorf("wiregen: endpoint %s success 204 sets a Response, but a 204 has no body; drop Response or use another 2xx", e.Name)
	case e.Kind == endpointJSON && !hasBody && s.Status != http.StatusNoContent:
		return fmt.Errorf("wiregen: endpoint %s success %d has no Response, but only a 204 has no body; set Response or use 204", e.Name, s.Status)
	case e.Kind == endpointRaw && primary && s.Status == http.StatusNoContent:
		return fmt.Errorf("wiregen: endpoint %s is kind raw and answers 204 first, but its first success answers a %s body; use another 2xx", e.Name, strings.Join(e.ContentTypes, " or "))
	case e.Kind != endpointJSON && !primary && s.Status != http.StatusNoContent:
		return fmt.Errorf("wiregen: endpoint %s is kind %s, whose only success after the first is a 204 with no body, and has success status %d; use 204", e.Name, e.Kind, s.Status)
	}
	return nil
}

// validateServers checks each server WithServers names.
func validateServers(servers []Server) error {
	for i := range servers {
		if err := validateServer(&servers[i]); err != nil {
			return fmt.Errorf("wiregen: WithServers %w", err)
		}
	}
	return nil
}

// validateServer checks one server: a URL, every {name} in it a variable,
// every variable used, each default present and, beside an enum, one of its
// values, and the URL a usable reference under every combination of values
// before its path (serverExpansions).
func validateServer(sv *Server) error {
	if sv.URL == "" {
		return errors.New("has a server with no URL")
	}
	used, err := serverPlaceholders(sv)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(sv.Variables)) {
		v := sv.Variables[name]
		switch {
		case !used[name]:
			return fmt.Errorf("server %q defines variable %q, which its URL does not use", sv.URL, name)
		case v.Default == "":
			return fmt.Errorf("server %q variable %q has no Default", sv.URL, name)
		case len(v.Enum) > 0 && !slices.Contains(v.Enum, v.Default):
			return fmt.Errorf("server %q variable %q has Default %q, which is not in its Enum", sv.URL, name, v.Default)
		}
		if verr := checkServerValues(sv.URL, name, &v); verr != nil {
			return verr
		}
	}
	urls, err := serverExpansions(sv)
	if err != nil {
		return err
	}
	for _, u := range urls {
		if err := checkServerURL(sv.URL, u); err != nil {
			return err
		}
	}
	return nil
}

// checkServerValues refuses a value of variable name of server raw that the
// URL cannot hold: a value is substituted into the URL, so it obeys the
// URL's literal rules, braces included.
func checkServerValues(raw, name string, v *ServerVariable) error {
	for _, val := range append([]string{v.Default}, v.Enum...) {
		if !utf8.ValidString(val) {
			return fmt.Errorf("server %q variable %q value %q is not valid UTF-8", raw, name, val)
		}
		if r, bad := badServerValue(val); bad {
			return fmt.Errorf("server %q variable %q value %q holds %q: %s, and a value holds no brace", raw, name, val, r, serverRuneRule)
		}
	}
	return nil
}

// maxServerExpansions caps the combinations of a server's variables before
// its path that Generate checks, so many enum variables there cannot make it
// check exponentially many URLs.
const maxServerExpansions = 1024

// serverExpansions are sv's URL under each combination of the values of its
// variables before the path (serverPathStart), every later variable at its
// default: a value after the path start cannot change how the URL before it
// parses, and checkServerValues holds it to the path's characters. A variable
// without an enum keeps its default.
func serverExpansions(sv *Server) ([]string, error) {
	names, values := serverValues(sv)
	start := serverPathStart(sv.URL)
	total := 1
	for i, n := range names {
		if strings.Index(sv.URL, "{"+n+"}") > start {
			values[i] = values[i][:1]
		}
		if total > math.MaxInt/len(values[i]) {
			total = math.MaxInt
		} else {
			total *= len(values[i])
		}
	}
	if total > maxServerExpansions {
		return nil, fmt.Errorf("server %q has %d combinations of the values of its variables before the path, more than the %d wiregen checks", sv.URL, total, maxServerExpansions)
	}
	out := make([]string, 0, total)
	pairs := make([]string, 2*len(names))
	for c := range total {
		for i, n := range names {
			pairs[2*i], pairs[2*i+1] = "{"+n+"}", values[i][c%len(values[i])]
			c /= len(values[i])
		}
		out = append(out, strings.NewReplacer(pairs...).Replace(sv.URL))
	}
	return out, nil
}

// serverPathStart is the index in raw of a literal / that starts the path of
// every expansion, len(raw) when none is sure to: the first literal / right
// after a literal character other than / and :. The scheme, an authority's
// "//" and its end, and the colon rule for a relative first segment all fall
// at or before it (RFC 3986 section 3, and Go's url.Parse), and a value
// holds no ? or #. raw has passed serverPlaceholders.
func serverPathStart(raw string) int {
	for i := 0; i < len(raw); i++ {
		switch {
		case raw[i] == '{':
			i += strings.IndexByte(raw[i:], '}')
		case raw[i] == '/' && i > 0 && !strings.ContainsRune("/:}", rune(raw[i-1])):
			return i
		}
	}
	return len(raw)
}

// serverValues returns sv's variable names, sorted, and each one's distinct
// values, its default first.
func serverValues(sv *Server) (names []string, values [][]string) {
	names = slices.Sorted(maps.Keys(sv.Variables))
	values = make([][]string, len(names))
	for i, n := range names {
		v := sv.Variables[n]
		values[i] = []string{v.Default}
		for _, val := range v.Enum {
			if !slices.Contains(values[i], val) {
				values[i] = append(values[i], val)
			}
		}
	}
	return names, values
}

// checkServerURL refuses expanded, server raw's URL with its values
// substituted, unless it parses as a URL reference (OAS 3.1 Server Object:
// "a URL to the target host", relative to the document when relative) and,
// when it has an authority, names a host there: "http://:8119" has a port
// and no host.
func checkServerURL(raw, expanded string) error {
	as := ""
	if expanded != raw {
		as = fmt.Sprintf(" (as %q)", expanded)
	}
	u, err := url.Parse(expanded)
	if err != nil {
		return fmt.Errorf("server %q is not a URL reference%s: %w", raw, as, err)
	}
	if (u.Scheme != "" || strings.HasPrefix(expanded, "//")) && u.Hostname() == "" {
		return fmt.Errorf("server %q names no host%s", raw, as)
	}
	return nil
}

// serverPlaceholders returns the {name} placeholders of sv's URL, refusing
// invalid UTF-8, an unbalanced brace and a placeholder Variables does not
// define. OAS 3.1.2 says a server URL has no query or fragment; the rest
// follows OAS 3.2.0's grammar, which 3.1 leaves unstated
// (https://spec.openapis.org/oas/v3.2.0#server-variable-object): each
// variable once, named by one or more characters other than braces, and
// literals with no space, control character, double quote, any of <>\^`| or
// a % that starts no percent-encoding.
func serverPlaceholders(sv *Server) (map[string]bool, error) {
	if !utf8.ValidString(sv.URL) {
		return nil, fmt.Errorf("server %q is not valid UTF-8", sv.URL)
	}
	used := map[string]bool{}
	for rest := sv.URL; ; {
		i := strings.IndexAny(rest, "{}")
		if err := serverLiteral(sv.URL, rest, i); err != nil {
			return nil, err
		}
		if i < 0 {
			return used, nil
		}
		if rest[i] == '}' {
			return nil, fmt.Errorf("server %q has an unbalanced }", sv.URL)
		}
		end := strings.IndexAny(rest[i+1:], "{}")
		if end < 0 || rest[i+1+end] != '}' {
			return nil, fmt.Errorf("server %q has an unclosed or nested {", sv.URL)
		}
		name := rest[i+1 : i+1+end]
		switch _, ok := sv.Variables[name]; {
		case name == "":
			return nil, fmt.Errorf("server %q has an empty placeholder {}", sv.URL)
		case used[name]:
			return nil, fmt.Errorf("server %q uses {%s} twice", sv.URL, name)
		case !ok:
			return nil, fmt.Errorf("server %q uses {%s}, which Variables does not define", sv.URL, name)
		}
		used[name] = true
		rest = rest[i+1+end+1:]
	}
}

// serverLiteral refuses a character of rest before end (all of rest when end
// is negative) that a server URL's literal text cannot hold.
func serverLiteral(raw, rest string, end int) error {
	if end >= 0 {
		rest = rest[:end]
	}
	if r, bad := badServerRune(rest); bad {
		return fmt.Errorf("server %q holds %q outside a placeholder: %s", raw, r, serverRuneRule)
	}
	return nil
}

// serverRuneRule is what badServerRune refuses, for its errors.
const serverRuneRule = "a server URL has no query, fragment, space, control character, double quote, any of <>\\^`| or a % that starts no percent-encoding"

// badServerValue returns the first rune of a variable value that the URL it
// is substituted into cannot hold: a brace, or what badServerRune refuses.
func badServerValue(v string) (rune, bool) {
	if i := strings.IndexAny(v, "{}"); i >= 0 {
		return rune(v[i]), true
	}
	return badServerRune(v)
}

// badServerRune returns the first rune of s that a server URL's literal text,
// or a value substituted into it, cannot hold.
func badServerRune(s string) (rune, bool) {
	for i, r := range s {
		switch {
		case r == '%':
			if i+2 >= len(s) || !isHexDigit(s[i+1]) || !isHexDigit(s[i+2]) {
				return r, true
			}
		case r == ' ' || unicode.IsControl(r) || strings.ContainsRune("?#\"<>\\^`|", r):
			return r, true
		}
	}
	return 0, false
}

// validateEndpointErrors refuses a code that is not lower snake case or is
// listed twice; the catalog gives each code its one status.
func validateEndpointErrors(e *endpoint) error {
	seen := map[string]bool{}
	for _, er := range e.Errors {
		if !isErrorCode(er.Code) {
			return fmt.Errorf("wiregen: endpoint %s has error code %q, which must be lower snake case ([a-z][a-z0-9_]*)", e.Name, er.Code)
		}
		if seen[er.Code] {
			return fmt.Errorf("wiregen: endpoint %s lists error %s twice", e.Name, er.Code)
		}
		seen[er.Code] = true
	}
	return nil
}

// isErrorCode reports whether code is lower snake case.
func isErrorCode(code string) bool {
	if code == "" || code[0] < 'a' || code[0] > 'z' {
		return false
	}
	for i := 1; i < len(code); i++ {
		c := code[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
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
	name     string
	tsType   string // a list's element type
	doc      string // the field's JSDoc, or ""
	optional bool
	list     bool // a query list, one name=value per element
}

// endpointArgs is the arguments object of one endpoint: its path params, its
// query fields, its body and its header arguments, in that order.
type endpointArgs struct {
	body    string // the body's TS type; "" when the endpoint takes none
	params  []argField
	query   []argField
	ifMatch bool // takes ifMatch, the tag a read answered
}

// The argument names of an IfMatch row's tag and of a conditional row's
// validator, which is the parameter after the arguments object.
const (
	argIfMatch     = "ifMatch"
	argIfNoneMatch = "ifNoneMatch"
)

// argsName is the arguments object's parameter in every generated function
// and request().
const argsName = "args"

func (a *endpointArgs) empty() bool {
	return len(a.params)+len(a.query) == 0 && a.body == "" && !a.ifMatch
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
// header or a path param can refuse its argument.
func (a *endpointArgs) mayRefuse() bool { return a.formatted() || len(a.segmentParams()) > 0 }

// optional reports whether every member is optional, so the whole object may
// be omitted.
func (a *endpointArgs) optional() bool {
	if len(a.params) > 0 || a.body != "" || a.formatted() {
		return false
	}
	for _, f := range a.query {
		if !f.optional {
			return false
		}
	}
	return true
}

// validateEndpointTypes checks what needs the loaded types: that Params
// fields match the placeholders and are required scalars, that Query fields
// are scalars, and that no two arguments of a client row share a name, which
// only its flattened TS arguments would merge. It records each endpoint's
// arguments for the emitter.
func (g *generator) validateEndpointTypes(engine *astEngine) (map[string]*endpointArgs, error) {
	out := make(map[string]*endpointArgs, len(g.endpoints))
	for i := range g.endpoints {
		e := &g.endpoints[i]
		args, err := g.resolveArgs(e, engine)
		if err != nil {
			return nil, err
		}
		if !g.documentOnly[e.Name] {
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
		if args.query, err = scalarFields(e, roleQuery, e.Query, engine, !g.documentOnly[e.Name]); err != nil {
			return nil, err
		}
	}
	if e.Request != (Type{}) {
		args.body = g.tsName(e.Request.Name)
	}
	return args, nil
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
	if a.ifMatch {
		members = append(members, argMember{argIfMatch, "the If-Match tag"})
	}
	return members
}

// paramsFields returns e's Params fields, which must be required and name
// exactly the path's placeholders.
func paramsFields(e *endpoint, engine *astEngine) ([]argField, error) {
	fields, err := scalarFields(e, roleParams, e.Params, engine, true)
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
// URL scalar or, in a Query, a list of one. With spell, it also refuses a
// wire name that is no TS identifier: only a client function's arguments
// object spells one, and a DocumentOnly row's document carries any name.
func scalarFields(e *endpoint, role string, wt Type, engine *astEngine, spell bool) ([]argField, error) {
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
		if f.Kind == kindSlice {
			if why := listRefusal(f, role); why != "" {
				return nil, errors.New(at + " " + why)
			}
			arg.tsType, arg.list = f.Elem.TSType, true
		} else if !urlScalar(f) {
			return nil, fmt.Errorf("%s is %s; a URL argument is a string, number, boolean, enum or time, and a Query field may also be a list of one whose type declares MaxItems", at, f.TSType)
		}
		if spell && !isValidTSIdent(f.WireName) {
			return nil, fmt.Errorf("%s has wire name %q, which is not a valid TS identifier", at, f.WireName)
		}
		fields = append(fields, arg)
	}
	return fields, nil
}

// listRefusal returns why slice field f of a role type is no query list, or
// "": the binder decodes a list only in a query, from a slice type declaring
// MaxItems, not behind a pointer, one URL scalar per occurrence
// (httpwire docs/binder.md "Building the API").
func listRefusal(f *fieldInfo, role string) string {
	switch {
	case role != roleQuery:
		return "is a list; a path segment holds one value, so only a Query field may be a list"
	case f.Ptrs > 0:
		return "is a list behind a pointer; omitempty makes a query list optional"
	case f.Bounds == nil || !f.Bounds.list:
		return "is a list with no MaxItems; a query list's type declares MaxItems() int, the most values it takes"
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
	case kindMapped:
		return f.TSType == tsString || f.TSType == tsNumber || f.TSType == tsBoolean
	}
	return true
}

// --- client generation ---

// clientState accumulates which shared plumbing the emitted endpoints use.
type clientState struct {
	used        *usedIdents
	spec        bool
	functions   bool
	keyed       bool
	conditional bool
	qs          bool
	blob        bool
	segments    bool
}

// generateClient writes the client module: per endpoint an arguments
// interface, the error union, a descriptor whose request() builds the
// transport's EndpointSpec and whose decode reads a success by its status,
// and for JSON and raw endpoints a function returning ClientResult; then
// ENDPOINTS, every descriptor by endpoint name, and the clientConstants.
func (g *generator) generateClient(w *strings.Builder, args map[string]*endpointArgs) {
	st := &clientState{used: newUsedIdents()}
	var body strings.Builder
	for _, e := range g.clientEndpoints() {
		g.emitEndpoint(&body, e, args[e.Name], st)
	}

	w.WriteString(g.o.headerComment)
	g.emitClientImports(w, st)
	if st.functions {
		w.WriteString("/** Options accepted by every generated client function. */\n")
		w.WriteString("export interface ClientOpts {\n  readonly signal?: globalThis.AbortSignal;\n  readonly timeoutMs?: number;\n  readonly expect?: " + tsExpect + ";\n}\n\n")
	}
	if st.keyed {
		w.WriteString("/** Options of a Keyed row's function: the attempt of the action it sends, which the transport keys and stamps its result with. */\n")
		w.WriteString("export interface KeyedOpts extends ClientOpts {\n  readonly attempt: { readonly state: " + tsActionState + "; readonly request: " + tsPrepared + " };\n}\n\n")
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
	w.WriteString(body.String())
	g.emitEndpointsMap(w)
	g.emitClientConstants(w)
}

// emitEndpointsMap writes ENDPOINTS: each endpoint's descriptor keyed by its
// name, sorted by name, the rows a fake server answers from.
func (g *generator) emitEndpointsMap(w *strings.Builder) {
	w.WriteString("/** Every endpoint's descriptor, keyed by its name. */\n")
	w.WriteString("export const ENDPOINTS = {\n")
	for _, e := range g.clientEndpoints() {
		w.WriteString("  " + tsQuotedKey(e.Name) + ": " + descriptorName(e.tsName()) + ",\n")
	}
	w.WriteString("} as const;\n")
}

// emitEndpoint writes one endpoint's arguments interface, codes and error
// union, descriptor and, for JSON and raw endpoints, its function.
func (g *generator) emitEndpoint(w *strings.Builder, e *endpoint, args *endpointArgs, st *clientState) {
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
	emitReasons(w, e, pascal(fn)+"Reasons")

	param := ""
	if !args.empty() {
		param = argsName + ": " + argsType
	}
	doc := jsDoc(e.Summary, e.Description)
	if e.conditional {
		emitConditionalRequest(w, e, codes, args, argsType, st)
	}
	w.WriteString(doc)
	w.WriteString("export const " + desc + " = {\n")
	w.WriteString("  name: \"" + tsStringLiteral(e.Name) + "\",\n")
	w.WriteString("  method: \"" + e.Method + "\",\n")
	w.WriteString("  path: \"" + e.Path + "\",\n")
	w.WriteString("  codes: " + codes + ",\n")
	w.WriteString("  statuses: " + statusList(e.successes()) + ",\n")
	if e.windowMs > 0 {
		w.WriteString("  idempotencyWindowMs: " + strconv.FormatInt(e.windowMs, 10) + ",\n")
	}
	st.spec = true
	statuses := answerStatuses(e)
	spec := tsEndpointSpec + "<" + statuses + ", \"" + e.Method + "\">"
	refused := ""
	if args.mayRefuse() {
		refused = " | undefined"
	}
	if e.conditional {
		st.conditional = true
		w.WriteString("  request: " + requestName(fn) + ",\n")
	} else {
		w.WriteString("  request(" + param + "): " + spec + refused + " {\n")
		emitRequestBody(w, e, codes, args, st)
		w.WriteString("  },\n")
	}
	result, decode := g.endpointResult(e, st)
	w.WriteString("  decode: " + decode + ",\n")
	w.WriteString("} as const;\n\n")
	if !e.hasFunction() {
		return
	}
	st.functions = true
	st.keyed = st.keyed || e.keyed
	w.WriteString(doc)
	emitFunction(w, e, args, param, result)
}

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
	if e.conditional {
		sig = joinParams(slots.impl, argIfNoneMatch+"?: string")
		call = joinParams(slots.call, argIfNoneMatch)
	}
	resultType, optsParam := tsClientResult, "opts?: ClientOpts"
	if e.keyed {
		resultType, optsParam = tsKeyedResult, "opts: KeyedOpts"
	}
	sig = joinParams(sig, optsParam)
	typeArgs := result + ", " + errType + ", " + answerStatuses(e)
	plain := resultType + "<" + typeArgs + ">"
	returns := plain
	if e.conditional {
		returns += " | " + tsNotModified
		emitConditionalOverloads(w, fn, slots, plain, returns)
	}
	w.WriteString("export function " + fn + "(" + sig + "): globalThis.Promise<" + returns + "> {\n")
	// A request() that refused an argument answers undefined, which the
	// transport turns into invalid: only its result is registered as the
	// attempt's, so a Keyed action can settle from it (client-contract rule 1).
	w.WriteString("  return clientRequest<" + typeArgs + ">(" + desc + ".request(" + call + "), " + desc + ".decode, opts);\n")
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
	if args.body != "" {
		used.typeRef(args.body)
		member("", "body", args.body, false)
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
	}
	sendsHeaders := args.formatted()
	if sendsHeaders {
		w.WriteString("    const headers: globalThis.Record<string, string> = {};\n")
	}
	if args.ifMatch {
		emitFormatted(w, formatTag, argIfMatch, headerIfMatch)
	}
	w.WriteString("    return {\n")
	w.WriteString("      method: \"" + e.Method + "\",\n")
	w.WriteString("      path: " + pathExpr(e.Path, args, st) + ",\n")
	w.WriteString("      operation: \"" + tsStringLiteral(e.Name) + "\",\n")
	if sendsHeaders {
		w.WriteString("      headers,\n")
	}
	if args.body != "" {
		w.WriteString("      body: { kind: \"json\", value: args.body },\n")
	}
	w.WriteString("      answers: " + answersLiteral(e) + ",\n")
	if e.conditional {
		// The member is absent, not undefined, when the page holds no copy.
		w.WriteString("      ...(" + argIfNoneMatch + " === undefined ? {} : { " + argIfNoneMatch + " }),\n")
	}
	w.WriteString("      codes: " + codes + ",\n")
	w.WriteString("      noEffect: " + noEffectList(e) + ",\n")
	w.WriteString("    };\n")
}

// noEffectList renders the codes of e's union whose catalog entry is
// no_effect, in the union's order, as a TS array literal.
func noEffectList(e *endpoint) string {
	var codes []string
	for _, er := range e.Errors {
		if ne, _ := er.entry["no_effect"].(bool); ne {
			codes = append(codes, "\""+tsStringLiteral(er.Code)+"\"")
		}
	}
	return "[" + strings.Join(codes, ", ") + "]"
}

// answersLiteral renders the spec's answers: each 2xx success status and
// the body the document declares at it, the shape the transport reads it by.
// A redirect row's statuses stay out: the transport refuses a spec answering
// outside 2xx (client-contract rule 1), and only a navigation follows one.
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
func formatterImports(endpoints []*endpoint) []string {
	var out []string
	if slices.ContainsFunc(endpoints, func(e *endpoint) bool { return e.ifMatch }) {
		out = append(out, formatTag)
	}
	return out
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
	for _, f := range args.query {
		read := argsName + "." + f.name
		if f.optional {
			// An omitted __proto__ or constructor would read the inherited
			// prototype or Object, which qs then iterates or stringifies.
			read = "globalThis.Object.hasOwn(" + argsName + ", \"" + f.name + "\") ? " + read + " : undefined"
		}
		entries = append(entries, "[\""+f.name+"\", "+read+"]")
	}
	return expr + " + qs([" + strings.Join(entries, ", ") + "])"
}

// endpointResult returns e's success type and its descriptor's decode, which
// takes the answer's status and decodes the body that status declares.
func (g *generator) endpointResult(e *endpoint, st *clientState) (tsType, decode string) {
	successes := e.successes()
	bodies := make([]successBody, len(successes))
	for i, s := range successes {
		if e.Kind == endpointRaw && i == 0 {
			st.blob = true
			bodies[i] = successBody{tsType: "globalThis.Blob", call: "decodeBlob(v)"}
			continue
		}
		bodies[i] = g.jsonBody(s, st)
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
func (g *generator) jsonBody(s success, st *clientState) successBody {
	t := s.Response
	if t == (Type{}) {
		return successBody{tsType: tsUndefined, call: tsUndefined}
	}
	tn := g.tsName(t.Name)
	dec := g.decoderName(t.Name)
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
	transport := tsStringLiteral(g.o.transportImport)
	var types []string
	if st.spec {
		types = append(types, tsEndpointSpec)
	}
	if st.functions {
		types = append(types, tsClientResult, tsExpect)
		w.WriteString("import { clientRequest } from \"" + transport + "\";\n")
	}
	if st.keyed {
		types = append(types, tsActionState, tsKeyedResult, tsPrepared)
	}
	if st.conditional {
		types = append(types, tsConditionalSpec, tsNotModified)
	}
	slices.Sort(types)
	if len(types) > 0 {
		w.WriteString("import type { " + strings.Join(types, ", ") + " } from \"" + transport + "\";\n")
	}
	if formatters := formatterImports(g.clientEndpoints()); len(formatters) > 0 {
		w.WriteString("import { " + strings.Join(formatters, ", ") + " } from \"@cplieger/httpwire\";\n")
	}
	if st.used.helpers[helperDecodeArray] {
		w.WriteString("import { decodeArray } from \"" + g.validatorsSpec(g.o.clientFilename) + "\";\n")
	}
	if decoders := slices.Sorted(maps.Keys(st.used.decoders)); len(decoders) > 0 {
		w.WriteString("import { " + strings.Join(decoders, ", ") + " } from \"" + g.decodersSpec(g.o.clientFilename) + "\";\n")
	}
	if types := slices.Sorted(maps.Keys(st.used.types)); len(types) > 0 {
		w.WriteString("import type { " + strings.Join(types, ", ") + " } from \"" + g.typesSpec(g.o.clientFilename) + "\";\n")
	}
	w.WriteString("\n")
}
