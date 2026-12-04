package httpwire

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"mime"
	"net/http"
	"net/textproto"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/httpserver/v2"
)

const (
	defaultMaxBody = 64 << 10
	maxKindName    = 32
	maxSourceName  = 32
	minWindow      = time.Minute
	maxWindow      = 7 * 24 * time.Hour
	defaultWindow  = 10 * time.Minute
)

// The codes the union adds for a row's features.
var (
	keyedUnion = []httpserver.ErrorCode{
		codeKeyInvalid, codeKeyRequired, codeKeyReused, codeInFlight,
		codeStoreFull, codeRecordExpired, codeRecordStale,
		codeOtherSlot, codeStoreDown, codeOutcome, codeHeld,
	}
	ifMatchUnion  = []httpserver.ErrorCode{codeIfMatchReq, codeIfMatchBad, codeStale}
	writeUnion    = []httpserver.ErrorCode{codeWire, "cross_origin_refused"}
	everyRowUnion = []httpserver.ErrorCode{codeAccounts, codeMaintenance, "host_not_allowed", codeInternal, codeNotRun, codeNotFound, codeMethod, codeAccountMismatch}
)

var (
	wholeRowActions = []string{PersonSignInMethods, PersonTrustedProxies, PersonKeyRotate}
	inRowActions    = []string{PersonAdminAccount, PersonSecretRetarget, PersonAccountsArchive}
)

// Derive runs every table check that needs no binding and returns a copy of
// t with each row's Errors filled and MaxBody defaulted. Its error lists
// every refusal at once, each naming its row, owner, source or kind.
// guardCodes answers the guard's codes for an Access; nil is no guard.
func Derive(t *Table, guardCodes func(Access) []httpserver.ErrorCode) (*Table, error) {
	if t == nil {
		return nil, errors.New("httpwire: Derive of a nil table")
	}
	d, errs := derive(t, guardCodes)
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return d, nil
}

// derive answers the derived copy beside every refusal, so New can go on
// checking the bindings and the document against it.
func derive(t *Table, guardCodes func(Access) []httpserver.ErrorCode) (*Table, []error) {
	d := cloneTable(t)
	if d.MaxBody == 0 {
		d.MaxBody = defaultMaxBody
	}
	c := &tableChecker{t: d, guard: guardCodes, owners: map[*Owner]bool{}}
	c.table()
	c.offered = c.schemes()
	c.feed()
	refs := c.rowRefs()
	names := c.names(refs)
	for _, r := range refs {
		c.row(r, names)
	}
	c.patterns(refs)
	c.feedRow(refs)
	d.Window = cmp.Or(d.Window, defaultWindow)
	for _, r := range refs {
		if r.ep.Keyed && r.ep.Window == 0 {
			r.ep.Window = d.Window
		}
	}
	return d, c.errs
}

// Union is a row's error union, deduplicated in a fixed order: the row's own
// codes and its owners', the codes its features bring, the guard's codes for
// its Access, and the codes every row may answer. A mount row, found in t by
// name, carries its own codes and the binder's wrap's instead. Derive fills
// Errors with it, so the binder and the client generator read one
// derivation.
func Union(t *Table, ep *Endpoint, guardCodes func(Access) []httpserver.ErrorCode) []httpserver.ErrorCode {
	return unionOf(t, ep, guardCodes, isMountRow(t, ep.Name))
}

func isMountRow(t *Table, name string) bool {
	for _, m := range t.Mounts {
		for i := range m.Rows {
			if m.Rows[i].Name == name {
				return true
			}
		}
	}
	return false
}

type codeSet struct {
	seen map[httpserver.ErrorCode]bool
	list []httpserver.ErrorCode
}

func (s *codeSet) add(codes ...httpserver.ErrorCode) {
	for _, c := range codes {
		if c != "" && !s.seen[c] {
			s.seen[c] = true
			s.list = append(s.list, c)
		}
	}
}

func (s *codeSet) addIf(cond bool, codes ...httpserver.ErrorCode) {
	if cond {
		s.add(codes...)
	}
}

func isWrite(method string) bool { return method != http.MethodGet && method != http.MethodHead }

func admitsKey(c Class) bool { return c == Key || c == Scoped }

func unionOf(t *Table, ep *Endpoint, guardCodes func(Access) []httpserver.ErrorCode, mount bool) []httpserver.ErrorCode {
	u := &codeSet{seen: map[httpserver.ErrorCode]bool{}}
	u.add(ep.Codes...)
	write := isWrite(ep.Method)
	if mount {
		u.add(codeKeyUnsupported)
		u.addIf(t.ClientHeader != "", codeUpgrade)
		u.addIf(write, writeUnion...)
		u.addIf(admitsKey(ep.Access.Class), "rate_limited")
		u.add(everyRowUnion...)
		return u.list
	}
	for _, o := range ep.Owners {
		if o != nil {
			for _, oc := range o.Codes {
				u.add(oc.Code)
			}
		}
	}
	u.addIf(ep.Request != nil, codeMediaType, codeBadBody, codeBodyTooLarge, codeInvalidBody)
	u.addIf(ep.Params != nil, codeInvalidPath)
	u.addIf(len(ep.RequestTypes) > 0, codeMediaType, codeBodyTooLarge, codeUploadOverCap)
	u.addIf(ep.Query != nil, "bad_query")
	u.addIf(ep.Headers != nil, codeBadHeader)
	u.addIf(ep.IfMatch, ifMatchUnion...)
	u.addIf(ep.List, codeCursor)
	u.addIf(ep.Keyed, keyedUnion...)
	u.addIf(!ep.Keyed, codeKeyUnsupported)
	u.addIf(write, writeUnion...)
	if len(ep.PersonActions) > 0 {
		u.add(codePerson)
		if guardCodes != nil && slices.ContainsFunc(ep.PersonActions, isInRowAction) {
			u.add(guardCodes(Access{Class: Session, RecentAuth: true})...)
		}
	}
	u.addIf(admitsKey(ep.Access.Class), "rate_limited")
	u.addIf(ep.Kind == Stream || ep.Held, codeHeld)
	u.addIf(t.ClientHeader != "", codeUpgrade)
	u.addIf(!ep.DuringOutage, codeStoreDown)
	if guardCodes != nil {
		u.add(guardCodes(ep.Access)...)
	}
	u.add(everyRowUnion...)
	return u.list
}

func isInRowAction(a string) bool { return slices.Contains(inRowActions, a) }

func cloneTable(t *Table) *Table {
	d := *t
	d.Endpoints = cloneRows(t.Endpoints)
	d.Sources = slices.Clone(t.Sources)
	d.Kinds = slices.Clone(t.Kinds)
	d.Mounts = slices.Clone(t.Mounts)
	d.Schemes = slices.Clone(t.Schemes)
	for i := range d.Mounts {
		d.Mounts[i].Rows = cloneRows(t.Mounts[i].Rows)
	}
	return &d
}

func cloneRows(rows []Endpoint) []Endpoint {
	out := slices.Clone(rows)
	for i := range out {
		ep := &out[i]
		ep.Successes = slices.Clone(ep.Successes)
		ep.ContentTypes = slices.Clone(ep.ContentTypes)
		ep.RequestTypes = slices.Clone(ep.RequestTypes)
		ep.Access.Schemes = slices.Clone(ep.Access.Schemes)
		ep.Codes = slices.Clone(ep.Codes)
		ep.Owners = slices.Clone(ep.Owners)
		ep.Changes = slices.Clone(ep.Changes)
		ep.Events = slices.Clone(ep.Events)
		ep.PersonActions = slices.Clone(ep.PersonActions)
		ep.Errors = slices.Clone(ep.Errors)
		if ep.Reasons != nil {
			r := make(map[httpserver.ErrorCode]ReasonSet, len(ep.Reasons))
			for code, set := range ep.Reasons {
				r[code] = ReasonSet{Listed: slices.Clone(set.Listed), Open: set.Open}
			}
			ep.Reasons = r
		}
	}
	return out
}

type rowRef struct {
	ep    *Endpoint
	mount bool
}

type tableChecker struct {
	t      *Table
	guard  func(Access) []httpserver.ErrorCode
	owners map[*Owner]bool
	kinds  map[string]bool
	// offered are the table's scheme names.
	offered map[string]bool
	errs    []error
}

func (c *tableChecker) fail(format string, args ...any) {
	c.errs = append(c.errs, fmt.Errorf("httpwire: "+format, args...))
}

func (c *tableChecker) table() {
	t := c.t
	if t.Catalog == nil {
		c.fail("the table has no Catalog")
	}
	if !validPrefix(t.Prefix) {
		c.fail("Prefix %q is neither empty nor a path of literal segments with no trailing slash", t.Prefix)
	}
	if t.MaxBody < 0 {
		c.fail("the table's MaxBody is negative: %d", t.MaxBody)
	}
	if t.Window != 0 && (t.Window < minWindow || t.Window > maxWindow) {
		c.fail("the table's Window %v is outside 1 minute to 7 days", t.Window)
	}
	switch {
	case t.ClientHeader != "" && !isToken(t.ClientHeader):
		c.fail("ClientHeader %q is not a header name", t.ClientHeader)
	case slices.Contains(ownedHeaders, textproto.CanonicalMIMEHeaderKey(t.ClientHeader)):
		c.fail("ClientHeader %q names a header httpwire or the platform owns", t.ClientHeader)
	}
	for i, m := range t.Mounts {
		if m.Handler == nil {
			c.fail("mount %d has no Handler", i)
		}
	}
}

func (c *tableChecker) feed() {
	sources := map[string]bool{}
	for _, s := range c.t.Sources {
		switch {
		case !isSourceName(s.Name):
			c.fail("source %q is not ^[a-z][a-z0-9_]{0,31}$", s.Name)
		case sources[s.Name]:
			c.fail("source %q is declared twice", s.Name)
		}
		sources[s.Name] = true
	}
	c.kinds = map[string]bool{}
	for _, k := range c.t.Kinds {
		switch {
		case !isCode(k.Name) || len(k.Name) > maxKindName:
			c.fail("kind %q is not in the code grammar of at most %d bytes", k.Name, maxKindName)
		case c.kinds[k.Name]:
			c.fail("kind %q is declared twice", k.Name)
		case !sources[k.Source]:
			c.fail("kind %q names source %q, which is not in Sources", k.Name, k.Source)
		}
		c.kinds[k.Name] = true
	}
}

// feedRow refuses a Feed mark anywhere but on one Stream row of a table
// with Sources.
func (c *tableChecker) feedRow(refs []rowRef) {
	var feed *Endpoint
	for _, r := range refs {
		ep := r.ep
		switch {
		case !ep.Feed:
			continue
		case ep.Kind != Stream:
			c.fail("row %q: only a Stream row is the Feed", ep.Name)
		case len(c.t.Sources) == 0:
			c.fail("row %q: Feed is set on a table with no Sources", ep.Name)
		}
		if feed != nil {
			c.fail("more than one row is the Feed: %q and %q", feed.Name, ep.Name)
		}
		feed = ep
	}
}

func (c *tableChecker) rowRefs() []rowRef {
	var refs []rowRef
	for i := range c.t.Endpoints {
		refs = append(refs, rowRef{ep: &c.t.Endpoints[i]})
	}
	for m := range c.t.Mounts {
		for i := range c.t.Mounts[m].Rows {
			refs = append(refs, rowRef{ep: &c.t.Mounts[m].Rows[i], mount: true})
		}
	}
	return refs
}

// names checks each name once and answers every row by name.
func (c *tableChecker) names(refs []rowRef) map[string]*Endpoint {
	byName := map[string]*Endpoint{}
	for _, r := range refs {
		name := r.ep.Name
		switch {
		case !isRowName(name):
			c.fail(`row %q: the name is not "<area>.<verb>", dot-separated segments of a lowercase letter then letters and digits`, name)
		case byName[name] != nil:
			c.fail("row %q: the name is used twice", name)
		default:
			byName[name] = r.ep
		}
	}
	return byName
}

func (c *tableChecker) row(r rowRef, names map[string]*Endpoint) {
	ep := r.ep
	at := fmt.Sprintf("row %q", ep.Name)
	c.shape(ep, at)
	c.textParts(ep, at, r.mount)
	c.kindAndStatus(ep, at)
	c.caching(ep, at, r.mount)
	for _, p := range accessProblems(ep.Access) {
		c.fail("%s: %s", at, p)
	}
	c.rowSchemes(ep.Access, at)
	c.keyed(ep, at, names, r.mount)
	if ep.Held && ep.Kind != JSON {
		c.fail("%s: a Held row is a JSON row", at)
	}
	c.changes(ep, at)
	c.events(ep, at)
	c.personActions(ep, at)
	for _, p := range listProblems(ep) {
		c.fail("%s: %s", at, p)
	}
	if r.mount && len(ep.Owners) > 0 {
		c.fail("%s: a mount row's Owners are never consulted, since its handler answers its own codes", at)
	}
	if !r.mount {
		c.rowOwners(ep, at)
	}
	ep.Errors = unionOf(c.t, ep, c.guard, r.mount)
	c.codes(ep, at, r.mount)
	c.reasons(ep, at)
}

func (c *tableChecker) shape(ep *Endpoint, at string) {
	if !isRowMethod(ep.Method) {
		c.fail("%s: method %q is not GET, POST, PUT, PATCH or DELETE", at, ep.Method)
	}
	wildcards, err := pathWildcards(ep.Path)
	if err != nil {
		c.fail("%s: %v", at, err)
	} else if (len(wildcards) > 0) != (ep.Params != nil) {
		c.fail("%s: Params is set exactly when the path has wildcards", at)
	}
	for _, f := range []struct {
		t    reflect.Type
		name string
	}{{ep.Params, partParams}, {ep.Query, partQuery}, {ep.Headers, partHeaders}, {ep.Request, "Request"}, {ep.Response, "Response"}} {
		if f.t == noneType {
			c.fail("%s: %s is httpwire.None; leave it nil to declare none", at, f.name)
		}
	}
	if ep.Request != nil && ep.Method == http.MethodGet {
		c.fail("%s: a GET takes no Request body", at)
	}
	c.requestTypes(ep, at)
	if strings.TrimSpace(ep.Summary) == "" {
		c.fail("%s: Summary is empty", at)
	}
	if strings.TrimSpace(ep.Description) == "" {
		c.fail("%s: Description is empty", at)
	}
	if ep.MaxBody < 0 {
		c.fail("%s: MaxBody is negative: %d", at, ep.MaxBody)
	}
}

// textParts holds Params to the path's wildcards, every Headers field to a
// header no other layer owns and, on a table row, every Params, Query and
// Headers field to the types the binder parses from text. A mount row's
// values are its handler's to parse.
func (c *tableChecker) textParts(ep *Endpoint, at string, mount bool) {
	if ep.Params != nil && ep.Params != noneType {
		c.pathParams(ep, at, mount)
	}
	seen := map[reflect.Type]bool{}
	if ep.Headers != nil && ep.Headers != noneType {
		c.failEach(at+": ", headerProblems(ep.Headers, c.t.ClientHeader, !mount, seen))
	}
	if mount {
		return
	}
	if ep.Query != nil && ep.Query != noneType {
		_, problems := textFields(ep.Query)
		c.failEach(at+": Query ", problems)
	}
	for _, t := range []reflect.Type{ep.Params, ep.Query, ep.Request} {
		if t != nil {
			c.failEach(at+": ", refusalProblems(t, seen))
		}
	}
}

// pathParams holds ep's Params fields to its path's wildcards, one each.
func (c *tableChecker) pathParams(ep *Endpoint, at string, mount bool) {
	wildcards, _ := pathWildcards(ep.Path)
	fields, problems := textFields(ep.Params)
	for _, name := range wildcards {
		if !slices.ContainsFunc(fields, func(f textField) bool { return f.name == name }) {
			c.fail("%s: path wildcard {%s} has no Params field", at, name)
		}
	}
	for _, f := range fields {
		switch {
		case !slices.Contains(wildcards, f.name):
			c.fail("%s: Params field %q names no path wildcard", at, f.name)
		case f.optional && !mount:
			c.fail("%s: Params field %q is optional; a path value is always present", at, f.name)
		case f.list && !mount:
			c.fail("%s: Params field %q is a list; only a query value repeats", at, f.name)
		}
	}
	if !mount {
		c.failEach(at+": Params ", problems)
	}
}

func (c *tableChecker) failEach(prefix string, problems []string) {
	for _, p := range problems {
		c.fail("%s%s", prefix, p)
	}
}

var kindNames = map[Kind]string{JSON: "JSON", Raw: "Raw", Stream: "Stream", Redirect: "Redirect"}

func (c *tableChecker) kindAndStatus(ep *Endpoint, at string) {
	kind, ok := kindNames[ep.Kind]
	if !ok {
		c.fail("%s: Kind %d is not JSON, Raw, Stream or Redirect", at, ep.Kind)
		return
	}
	if ep.Kind != JSON && ep.Response != nil {
		c.fail("%s: a %s row sets no Response", at, kind)
	}
	c.rawFields(ep, at)
	if (ep.Kind == Stream || ep.Kind == Redirect) && ep.Method != http.MethodGet {
		c.fail("%s: a %s row is a GET", at, kind)
	}
	if ep.IfMatch && ep.Kind != JSON {
		c.fail("%s: an IfMatch row is a JSON row, whose handler receives the tag in its Call", at)
	}
	primary := primaryStatus(ep)
	if p := statusProblem(ep, primary); p != "" {
		c.fail("%s: status %d %s", at, primary, p)
	}
	seen := map[int]bool{primary: true}
	for _, s := range ep.Successes {
		if p := successProblem(ep, s); p != "" {
			c.fail("%s: extra success %d %s", at, s.Status, p)
		}
		if seen[s.Status] {
			c.fail("%s: success status %d is declared twice", at, s.Status)
		}
		seen[s.Status] = true
	}
	c.bodyTypes(ep, at)
	c.pointerAnswers(ep, at)
}

func (c *tableChecker) pointerAnswers(ep *Endpoint, at string) {
	for _, t := range append([]reflect.Type{ep.Response}, successTypes(ep)...) {
		if pointerAnswer(t) {
			c.fail("%s: answer type %v reaches Checked or List through a pointer, whose bounds read the value itself; use the value type", at, t)
		}
	}
}

func successTypes(ep *Endpoint) []reflect.Type {
	out := make([]reflect.Type, 0, len(ep.Successes))
	for _, s := range ep.Successes {
		out = append(out, s.Response)
	}
	return out
}

// pointerAnswer reports a pointer to, or an embedded pointer to, an
// answer that is or embeds Checked or List.
func pointerAnswer(t reflect.Type) bool {
	if t == nil {
		return false
	}
	bounded := func(t reflect.Type) bool {
		_, checked := checkedIndex(t)
		_, list := listIndex(t)
		return checked || list
	}
	if t.Kind() == reflect.Pointer {
		return bounded(t.Elem())
	}
	if t.Kind() != reflect.Struct {
		return false
	}
	for f := range t.Fields() {
		if f.Anonymous && f.Type.Kind() == reflect.Pointer && bounded(f.Type.Elem()) {
			return true
		}
	}
	return false
}

// rawFields holds ContentTypes and Conditional to a Raw row, refusing an
// entry that is no single media type and one named twice, since media types
// compare case-insensitively (RFC 9110 section 8.3.1).
func (c *tableChecker) rawFields(ep *Endpoint, at string) {
	if (ep.Kind == Raw) != (len(ep.ContentTypes) > 0) {
		c.fail("%s: ContentTypes is set exactly on a Raw row", at)
	}
	if ep.Conditional && (ep.Kind != Raw || ep.Method != http.MethodGet) {
		c.fail("%s: Conditional is set only on a Raw GET row", at)
	}
	seen := map[string]bool{}
	for _, t := range ep.ContentTypes {
		media, _, err := mime.ParseMediaType(t)
		switch {
		case err != nil || !strings.Contains(media, "/") || strings.Contains(media, "*"):
			c.fail("%s: ContentTypes entry %q is not one media type, type/subtype", at, t)
		case seen[media]:
			c.fail("%s: ContentTypes names %s twice", at, media)
		}
		seen[media] = true
	}
}

// requestTypes holds RequestTypes to a write with no Request, each entry
// one media type with no parameters, named once (RFC 9110 section 8.3.1
// compares them case-insensitively).
func (c *tableChecker) requestTypes(ep *Endpoint, at string) {
	if len(ep.RequestTypes) == 0 {
		return
	}
	if ep.Request != nil {
		c.fail("%s: a row takes a Request or RequestTypes, not both", at)
	}
	if ep.Method == http.MethodGet {
		c.fail("%s: a GET takes no RequestTypes body", at)
	}
	seen := map[string]bool{}
	for _, t := range ep.RequestTypes {
		media, params, err := mime.ParseMediaType(t)
		switch {
		case err != nil || !strings.Contains(media, "/") || strings.Contains(media, "*") || len(params) > 0:
			c.fail("%s: RequestTypes entry %q is not one media type, type/subtype with no parameters", at, t)
		case seen[media]:
			c.fail("%s: RequestTypes names %s twice", at, media)
		}
		seen[media] = true
	}
}

// mediaOf is a media type's type/subtype, lower case, without parameters.
func mediaOf(t string) string {
	base, _, _ := strings.Cut(t, ";")
	return strings.ToLower(strings.TrimSpace(base))
}

func primaryStatus(ep *Endpoint) int {
	switch {
	case ep.Status != 0:
		return ep.Status
	case ep.Kind == Redirect:
		return http.StatusFound
	case ep.Kind == JSON && ep.Response == nil:
		return http.StatusNoContent
	}
	return http.StatusOK
}

func isRedirectStatus(st int) bool {
	switch st {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// isSuccess2xx excludes 205, which asks the user agent to reset its view
// (RFC 9110 section 15.3.6), something no generated client can act on.
func isSuccess2xx(st int) bool { return st >= 200 && st <= 299 && st != http.StatusResetContent }

// statusProblem answers why a primary status does not fit the row's kind, or
// "". An EventSource reads a stream only at 200
// (https://html.spec.whatwg.org/multipage/server-sent-events.html).
func statusProblem(ep *Endpoint, st int) string {
	switch {
	case ep.Kind == Redirect:
		if !isRedirectStatus(st) {
			return "is not a redirect: use 301, 302, 303, 307 or 308"
		}
	case ep.Kind == Stream:
		if st != http.StatusOK {
			return "is not 200, the one status a stream answers"
		}
	case !isSuccess2xx(st):
		return "is not a 2xx other than 205"
	case (ep.Kind == JSON && ep.Response == nil) != (st == http.StatusNoContent):
		return "breaks the rule that 204 is exactly the status of a JSON row with no Response"
	}
	return ""
}

func successProblem(ep *Endpoint, s Success) string {
	switch {
	case s.Response == noneType:
		return "sets Response to httpwire.None; leave it nil to declare none"
	case ep.Kind != JSON && s.Response != nil:
		return "sets a Response, which only a JSON row answers"
	case ep.Kind == Redirect:
		if !isRedirectStatus(s.Status) {
			return "is not a redirect: use 301, 302, 303, 307 or 308"
		}
	case !isSuccess2xx(s.Status):
		return "is not a 2xx other than 205"
	case s.Status == http.StatusNoContent && s.Response != nil:
		return "sets a Response, but a 204 has no body"
	case ep.Kind == JSON && s.Status != http.StatusNoContent && s.Response == nil:
		return "has no Response, but only a 204 has no body"
	case ep.Kind != JSON && s.Status != http.StatusNoContent:
		return "is not 204, the one extra success a Raw or Stream row answers"
	}
	return ""
}

// bodyTypes refuses a row whose declared bodies differ: a handler answers
// one Go type.
func (c *tableChecker) bodyTypes(ep *Endpoint, at string) {
	body := ep.Response
	for _, s := range ep.Successes {
		switch {
		case s.Response == nil:
		case body == nil:
			body = s.Response
		case s.Response != body:
			c.fail("%s: declares two body types, %v and %v; declare one wire type holding both, or two rows", at, body, s.Response)
		}
	}
}

func accessProblems(a Access) []string {
	if a.Class < Public || a.Class > Scoped {
		return []string{fmt.Sprintf("Access Class %d is not Public, Session, Key or Scoped", a.Class)}
	}
	var p []string
	if s := scopeProblem(a); s != "" {
		p = append(p, s)
	}
	if a.Class == Public {
		for flag, set := range map[string]bool{"Passive": a.Passive, "HTTPS": a.HTTPS, "RecentAuth": a.RecentAuth} {
			if set {
				p = append(p, flag+" is refused on a Public row")
			}
		}
	}
	if a.PersonOnly && a.Class != Session {
		p = append(p, "PersonOnly is set only on a Session row")
	}
	slices.Sort(p)
	return p
}

func scopeProblem(a Access) string {
	switch {
	case a.Class == Scoped && a.Scope == "":
		return "a Scoped row names its Scope"
	case a.Scope == "":
		return ""
	case !isCode(a.Scope):
		return fmt.Sprintf("Scope %q is not in the code grammar", a.Scope)
	case a.Class == Public || a.Class == Session && !a.PersonOnly:
		return "a Scope is set only on a Key, Scoped or PersonOnly Session row"
	}
	return ""
}

func (c *tableChecker) keyed(ep *Endpoint, at string, names map[string]*Endpoint, mount bool) {
	if ep.Keyed && mount {
		c.fail("%s: a Keyed row is not a mount row, since its handler decodes the request outside the binder's fingerprint and slot", at)
	} else if p := keyedProblem(ep); p != "" {
		c.fail("%s: a Keyed row is not %s", at, p)
	} else if ep.Keyed {
		c.keyedScheme(ep, at)
	}
	if ep.Window != 0 && (!ep.Keyed || ep.Window < minWindow || ep.Window > maxWindow) {
		c.fail("%s: Window %v is set only on a Keyed row, from 1 minute to 7 days", at, ep.Window)
	}
	if r := names[ep.Result]; ep.Result != "" && (!ep.Keyed || r == nil || r.Method != http.MethodGet) {
		c.fail("%s: Result %q is set only on a Keyed row and names a GET row", at, ep.Result)
	}
}

// caching checks Cacheable and SetsCredential, the marks that change what
// the writer puts on an answer.
func (c *tableChecker) caching(ep *Endpoint, at string, mount bool) {
	if ep.Cacheable && (mount || ep.Kind != Raw || ep.Method != http.MethodGet || ep.Access.Class != Public) {
		c.fail("%s: Cacheable is set only on a Public Raw GET row the binder serves, since a cache hands its answer to every account", at)
	}
	if ep.SetsCredential && !mount && (ep.Kind == JSON || ep.Kind == Stream) {
		c.fail("%s: SetsCredential is set only on a Raw or Redirect row or a mount row, whose answer the binder holds until its handler returns", at)
	}
	if ep.SetsCredential && ep.Cacheable {
		c.fail("%s: Cacheable and SetsCredential exclude each other, since a cached answer sets no credential", at)
	}
}

// keyedScheme refuses a Keyed row accepting anything but one scheme that
// carries its credential in a cookie or a header, so every resend under a
// key names the same credential kind.
func (c *tableChecker) keyedScheme(ep *Endpoint, at string) {
	if len(ep.Access.Schemes) != 1 {
		c.fail("%s: a Keyed row names exactly one scheme in Access.Schemes, not %d", at, len(ep.Access.Schemes))
		return
	}
	for _, s := range c.t.Schemes {
		if s.Name != ep.Access.Schemes[0] {
			continue
		}
		switch s.Kind {
		case SchemeAPIKeyCookie, SchemeAPIKeyHeader, SchemeBearer:
		default:
			c.fail("%s: a Keyed row's scheme %q carries its credential in a cookie or header only", at, s.Name)
		}
	}
}

func keyedProblem(ep *Endpoint) string {
	switch {
	case !ep.Keyed:
	case ep.Access.Class == Public:
		return "Public, since its key has no credential to be scoped to"
	case ep.Kind == Stream:
		return "a Stream, since a kept answer cannot hold an event stream"
	case ep.Kind != JSON:
		return "a Raw or Redirect row, since a kept answer is the JSON answer its binder encodes"
	case len(ep.RequestTypes) > 0:
		return "one with RequestTypes, since its fingerprint reads a JSON body only"
	case ep.ShownOnce:
		return "ShownOnce, since a replay would show its secret again"
	case ep.SetsCredential:
		return "SetsCredential, since a replay could not set the lost answer's credential"
	case !isWrite(ep.Method):
		return "a read, since only a write needs a key"
	}
	return ""
}

func (c *tableChecker) changes(ep *Endpoint, at string) {
	if len(ep.Changes) == 0 {
		return
	}
	if isWrite(ep.Method) {
		c.fail("%s: a write names no Changes", at)
	}
	if ep.Personal && !c.t.OnePerson {
		c.fail("%s: a Personal row names Changes only in a OnePerson table, since a kind is shared by every principal of a shape", at)
	}
	seen := map[string]bool{}
	for _, k := range ep.Changes {
		switch {
		case seen[k]:
			c.fail("%s: Changes names %q twice", at, k)
		case !c.kinds[k]:
			c.fail("%s: Changes names %q, which is not in Kinds", at, k)
		}
		seen[k] = true
	}
}

func (c *tableChecker) events(ep *Endpoint, at string) {
	if len(ep.Events) > 0 && ep.Kind != Stream {
		c.fail("%s: only a Stream row declares Events", at)
	}
	seen := map[string]bool{}
	for _, e := range ep.Events {
		ev := fmt.Sprintf("%s: event %q", at, e.Name)
		switch {
		case !isCode(e.Name):
			c.fail("%s: the name is not in the code grammar", ev)
		case seen[e.Name]:
			c.fail("%s: declared twice", ev)
		}
		seen[e.Name] = true
		if e.Data == nil || e.Data == noneType {
			c.fail("%s: no Data type", ev)
		}
		if len(e.Readers.Schemes) > 0 {
			c.fail("%s: Readers: Schemes are set only on a row's Access, which admits the stream", ev)
		}
		if !reflect.ValueOf(e.Readers).IsZero() {
			for _, p := range accessProblems(e.Readers) {
				c.fail("%s: Readers: %s", ev, p)
			}
		}
	}
}

func (c *tableChecker) personActions(ep *Endpoint, at string) {
	if len(ep.PersonActions) > 0 && ep.Access.Class == Public {
		c.fail("%s: a Public row lists no PersonActions", at)
	}
	seen := map[string]bool{}
	for _, a := range ep.PersonActions {
		switch {
		case seen[a]:
			c.fail("%s: PersonActions lists %q twice", at, a)
		case slices.Contains(wholeRowActions, a):
			if !ep.Access.PersonOnly {
				c.fail("%s: action %s is the whole row's purpose, so the row is PersonOnly", at, a)
			}
		case !isInRowAction(a):
			c.fail("%s: PersonActions lists %q, which is not a person-only action", at, a)
		}
		seen[a] = true
	}
}

func (c *tableChecker) rowOwners(ep *Endpoint, at string) {
	for _, o := range ep.Owners {
		if o == nil {
			c.fail("%s: Owners holds a nil owner", at)
			continue
		}
		if !c.owners[o] {
			c.owners[o] = true
			c.owner(o)
		}
	}
}

func sameErr(a, b error) bool {
	ta := reflect.TypeOf(a)
	return ta == reflect.TypeOf(b) && ta.Comparable() && a == b
}

func sentinelName(o *Owner, err error) (string, bool) {
	for _, name := range slices.Sorted(maps.Keys(o.Sentinels)) {
		if sameErr(o.Sentinels[name], err) {
			return name, true
		}
	}
	return "", false
}

func (c *tableChecker) owner(o *Owner) {
	at := fmt.Sprintf("owner %q", o.Name)
	if o.Name == "" {
		c.fail("%s: no Name", at)
	}
	coded := map[string]bool{}
	for i, oc := range o.Codes {
		if oc.Err == nil {
			c.fail("%s: Codes[%d] has a nil Err", at, i)
			continue
		}
		name, ok := sentinelName(o, oc.Err)
		switch {
		case !ok:
			c.fail("%s: Codes[%d] maps %q, which is not one of its Sentinels", at, i, oc.Err.Error())
			continue
		case coded[name]:
			c.fail("%s: sentinel %s is listed twice in Codes, so the second entry never answers", at, name)
		}
		coded[name] = true
		c.ownerCode(at, name, oc.Code)
	}
	for _, name := range slices.Sorted(maps.Keys(o.Sentinels)) {
		_, outside := o.Outside[name]
		switch {
		case o.Sentinels[name] == nil:
			c.fail("%s: sentinel %s is nil", at, name)
		case coded[name] && outside:
			c.fail("%s: sentinel %s is in both Codes and Outside", at, name)
		case !coded[name] && !outside:
			c.fail("%s: sentinel %s is in neither Codes nor Outside", at, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(o.Outside)) {
		if _, ok := o.Sentinels[name]; !ok {
			c.fail("%s: Outside names %s, which is not one of its Sentinels", at, name)
		} else if strings.TrimSpace(o.Outside[name]) == "" {
			c.fail("%s: Outside gives %s no reason", at, name)
		}
	}
}

func (c *tableChecker) ownerCode(at, sentinel string, code httpserver.ErrorCode) {
	if code == "" {
		c.fail("%s: sentinel %s maps to an empty code", at, sentinel)
		return
	}
	if c.t.Catalog != nil {
		if _, ok := c.t.Catalog.Lookup(code); !ok {
			c.fail("%s: code %q of sentinel %s is not in the catalog", at, code, sentinel)
		}
	}
}

func (c *tableChecker) codes(ep *Endpoint, at string, mount bool) {
	if slices.Contains(ep.Codes, "") {
		c.fail("%s: Codes holds an empty code", at)
	}
	if c.t.Catalog == nil {
		return
	}
	for _, code := range ep.Errors {
		if _, ok := c.t.Catalog.Lookup(code); !ok {
			c.fail("%s: code %q is not in the catalog", at, code)
		}
	}
	if mount {
		return
	}
	own := slices.Clone(ep.Codes)
	for _, o := range ep.Owners {
		if o != nil {
			for _, oc := range o.Codes {
				own = append(own, oc.Code)
			}
		}
	}
	for _, code := range own {
		if c.t.Catalog.PreLookup(code) {
			c.fail("%s: the row's own code %q is PreLookup, which a handler's answer never is", at, code)
		}
	}
}

func (c *tableChecker) reasons(ep *Endpoint, at string) {
	for _, code := range slices.Sorted(maps.Keys(ep.Reasons)) {
		set := ep.Reasons[code]
		if !slices.Contains(ep.Errors, code) {
			c.fail("%s: Reasons names %q, which is not in the row's union", at, code)
		}
		if len(set.Listed) == 0 && !set.Open {
			c.fail("%s: Reasons gives %q no reasons and does not mark it Open", at, code)
		}
		seen := map[string]bool{}
		for _, r := range set.Listed {
			switch {
			case !isCode(r) || len(r) > maxReason:
				c.fail("%s: reason %q of %q is not in the code grammar of at most %d bytes", at, r, code, maxReason)
			case seen[r]:
				c.fail("%s: reason %q of %q is listed twice", at, r, code)
			}
			seen[r] = true
		}
	}
}

// patterns registers every row whose method and path passed on one
// ServeMux, the router New builds, so two rows the mux would refuse
// together (one method and pattern, or two patterns neither more specific)
// are refused here, naming both.
func (c *tableChecker) patterns(refs []rowRef) {
	if !validPrefix(c.t.Prefix) {
		return
	}
	mux := http.NewServeMux()
	var done []*Endpoint
	for _, r := range refs {
		ep := r.ep
		if _, err := pathWildcards(ep.Path); err != nil || !isRowMethod(ep.Method) {
			continue
		}
		if err := register(mux, c.t.Prefix, ep); err != nil {
			c.overlap(done, ep, err)
			continue
		}
		for _, other := range done {
			if other.Method == ep.Method && pathsMeet(other.Path, ep.Path) {
				c.fail("rows %q and %q: %s and %s overlap, so a request built for one could reach the other", other.Name, ep.Name, pattern(c.t.Prefix, other), pattern(c.t.Prefix, ep))
			}
		}
		done = append(done, ep)
	}
}

// pathsMeet reports whether one request path can match both a and b,
// which ServeMux accepts together when one is more specific: segment by
// segment, two literals are equal or either is a wildcard.
func pathsMeet(a, b string) bool {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	if len(as) != len(bs) {
		return false
	}
	for i := range as {
		if as[i] != bs[i] && !strings.HasPrefix(as[i], "{") && !strings.HasPrefix(bs[i], "{") {
			return false
		}
	}
	return true
}

// overlap names each registered row ep's pattern conflicts with.
func (c *tableChecker) overlap(done []*Endpoint, ep *Endpoint, err error) {
	found := false
	for _, other := range done {
		m := http.NewServeMux()
		_ = register(m, c.t.Prefix, other)
		if register(m, c.t.Prefix, ep) != nil {
			found = true
			c.fail("rows %q and %q: %s and %s overlap, so one request would match both", other.Name, ep.Name, pattern(c.t.Prefix, other), pattern(c.t.Prefix, ep))
		}
	}
	if !found {
		c.fail("row %q: %v", ep.Name, err)
	}
}

func register(mux *http.ServeMux, prefix string, ep *Endpoint) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%v", p)
		}
	}()
	mux.Handle(pattern(prefix, ep), http.NotFoundHandler())
	return nil
}

// pattern is ep's ServeMux pattern: its method and its full path, the
// table's Prefix then the row's Path.
func pattern(prefix string, ep *Endpoint) string { return ep.Method + " " + prefix + ep.Path }

func isRowMethod(m string) bool {
	switch m {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// isRowName reports whether s is "<area>.<verb>": two or more segments, each
// a lowercase ASCII letter then letters and digits.
func isRowName(s string) bool {
	segs := strings.Split(s, ".")
	if len(segs) < 2 {
		return false
	}
	for _, seg := range segs {
		if seg == "" || seg[0] < 'a' || seg[0] > 'z' {
			return false
		}
		for i := range len(seg) {
			if !isAlnum(seg[i]) {
				return false
			}
		}
	}
	return true
}

func isSourceName(s string) bool {
	return s != "" && len(s) <= maxSourceName && s[0] >= 'a' && s[0] <= 'z' && isCode(s)
}

func isAlnum(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

func isIdentByte(b byte, first bool) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || !first && b >= '0' && b <= '9'
}

// isToken reports whether s is an RFC 9110 section 5.6.2 token.
func isToken(s string) bool {
	for i := range len(s) {
		if b := s[i]; !isAlnum(b) && !strings.ContainsRune("!#$%&'*+-.^_`|~", rune(b)) {
			return false
		}
	}
	return s != ""
}

func validPrefix(p string) bool {
	if p == "" {
		return true
	}
	rest, ok := strings.CutPrefix(p, "/")
	if !ok {
		return false
	}
	for seg := range strings.SplitSeq(rest, "/") {
		if !isLiteralSegment(seg) {
			return false
		}
	}
	return true
}

// isLiteralSegment reports whether seg is a non-empty run of RFC 3986 pchar:
// unreserved, sub-delims, ":" and "@", or a complete percent-encoding.
func isLiteralSegment(seg string) bool {
	if seg == "" {
		return false
	}
	for i := 0; i < len(seg); i++ {
		switch b := seg[i]; {
		case b == '%':
			if i+2 >= len(seg) || !isHex(seg[i+1]) || !isHex(seg[i+2]) {
				return false
			}
			i += 2
		case !isAlnum(b) && !strings.ContainsRune("-._~!$&'()*+,;=:@", rune(b)):
			return false
		}
	}
	return true
}

func isHex(b byte) bool { return b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F' }

// pathWildcards checks that path is "/" then one or more segments, each a
// literal or a whole {name}, names unique, and answers the wildcard names in
// path order.
func pathWildcards(path string) ([]string, error) {
	rest, ok := strings.CutPrefix(path, "/")
	if !ok {
		return nil, fmt.Errorf("path %q does not start with \"/\"", path)
	}
	var names []string
	for seg := range strings.SplitSeq(rest, "/") {
		name, wild := strings.CutPrefix(seg, "{")
		if !wild {
			if !isLiteralSegment(seg) {
				return nil, fmt.Errorf("path %q has segment %q, which is empty or not a literal of URL path characters", path, seg)
			}
			continue
		}
		name, closed := strings.CutSuffix(name, "}")
		if !closed || !isIdent(name) || slices.Contains(names, name) {
			return nil, fmt.Errorf("path %q has segment %q, which is not a whole {name} wildcard used once", path, seg)
		}
		names = append(names, name)
	}
	return names, nil
}

func isIdent(s string) bool {
	for i := range len(s) {
		if !isIdentByte(s[i], i == 0) {
			return false
		}
	}
	return s != ""
}
