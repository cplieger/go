package httpwire

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/textsafe"
	"github.com/cplieger/go/httpwire/jsonshape"
)

const (
	defaultMaxBody = 64 << 10
	maxKindName    = 32
	maxSourceName  = 32
	maxSummary     = 200
	minWindow      = time.Minute
	maxWindow      = 7 * 24 * time.Hour
	defaultWindow  = 10 * time.Minute
)

// The codes the union adds for a row's features.
var (
	keyedUnion = []errcode.Code{
		CodeIdempotencyKeyInvalid, CodeIdempotencyKeyRequired, CodeIdempotencyKeyReused, CodeIdempotencyInFlight,
		CodeIdempotencyStoreFull, CodeIdempotencyCredentialChanged, CodeStoreUnavailable, CodeOutcomeUnknown,
	}
	ifMatchUnion = []errcode.Code{CodeIfMatchRequired, CodeIfMatchInvalid, CodeStaleVersion}
	// everyRowUnion is the part of every row's union no row feature adds:
	// the codes the listener's gates answer before any route, each listed
	// whatever the row's method (the gate answers cross_origin_refused only
	// to a write), and httpwire's own.
	everyRowUnion = append(slices.Clone(preRouteCodes), CodeInternalError, CodeInternalNotRun, CodeNotFound, CodeMethodNotAllowed)
)

// Derive checks t apart from the bindings and options New takes, and
// returns a copy of t with each listed adapter folded in, each row's Errors
// filled and its Status and MaxBody defaulted. Its error joins the
// refusals it finds. guardCodes answers the guard's codes for an Access;
// nil is no guard, which only a table of Public rows takes.
func Derive(t *Table, guardCodes func(Access) []errcode.Code) (*Table, error) {
	if t == nil {
		return nil, errors.New("httpwire: Derive of a nil table")
	}
	d, errs := derive(t, guardCodes)
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	d.derivedAs = d
	return d, nil
}

// derive answers the derived copy beside every refusal, so New can go on
// checking the bindings and the document against it.
func derive(t *Table, guardCodes func(Access) []errcode.Code) (*Table, []error) {
	d := cloneTable(t)
	if d.MaxBody == 0 {
		d.MaxBody = defaultMaxBody
	}
	if d.Version == (APIVersion{}) {
		d.Version = APIVersion{Major: 1}
	}
	c := &tableChecker{t: d, guard: guardCodes, owners: map[*Owner]bool{}, eventAdapters: map[eventAt]string{}}
	c.table()
	c.adapters()
	c.checks()
	c.listRows()
	c.needsGuard()
	for _, o := range d.Owners {
		c.checkOwner(o, "Table.Owners")
	}
	c.offered = c.schemes()
	refs := c.rows()
	c.names(refs)
	for _, ep := range refs {
		c.row(ep)
	}
	c.areas(refs)
	c.patterns(refs)
	c.wellKnownOnce(refs)
	c.usedSchemes(refs)
	c.guardHeaders(refs)
	d.Window = cmp.Or(d.Window, defaultWindow)
	for _, ep := range refs {
		if ep.Keyed && ep.Window == 0 {
			ep.Window = d.Window
		}
	}
	return d, distinct(c.errs)
}

// distinct is errs with each text once, in the order texts first appear:
// two checks, two fields or two walks that find one problem in one place
// report it once, and every error behind that line stays in the tree that
// errors.Is and errors.As walk. Two types of one name are two problems
// (tellApart).
func distinct(errs []error) []error {
	at := map[string]int{}
	var out []error
	for _, err := range tellApart(errs) {
		i, seen := at[err.Error()]
		if !seen {
			at[err.Error()] = len(out)
			out = append(out, err)
			continue
		}
		g, ok := out[i].(*sameTextError)
		if !ok {
			g = &sameTextError{errs: []error{out[i]}}
			out[i] = g
		}
		g.errs = append(g.errs, err)
	}
	return out
}

// sameTextError is one diagnostic line several errors gave.
type sameTextError struct{ errs []error }

func (e *sameTextError) Error() string   { return e.errs[0].Error() }
func (e *sameTextError) Unwrap() []error { return e.errs }

// Union is a row's error union, deduplicated in a fixed order: the row's own
// codes and its owners', the codes its features bring, the guard's codes for
// its Access and, on a row listing PersonActions, for both RecentAuth forms,
// and the codes every row may answer. Derive fills Errors with it, so the
// binder and the client generator read one derivation.
func Union(t *Table, ep *Endpoint, guardCodes func(Access) []errcode.Code) []errcode.Code {
	return unionOf(t, ep, guardCodes)
}

type codeSet struct {
	seen map[errcode.Code]bool
	list []errcode.Code
}

func (s *codeSet) add(codes ...errcode.Code) {
	for _, c := range codes {
		if c != "" && !s.seen[c] {
			s.seen[c] = true
			s.list = append(s.list, c)
		}
	}
}

func (s *codeSet) addIf(cond bool, codes ...errcode.Code) {
	if cond {
		s.add(codes...)
	}
}

func isWrite(method string) bool { return method != http.MethodGet && method != http.MethodHead }

func admitsKey(c Class) bool { return c == Key || c == Scoped }

// ownCodes are the codes ep's handler answers itself and through its
// owners.
func ownCodes(ep *Endpoint) []errcode.Code {
	return slices.Concat(ep.Codes, ownerCodes(ep))
}

// ownerCodes are the codes ep's own owners map.
func ownerCodes(ep *Endpoint) []errcode.Code {
	var codes []errcode.Code
	for _, o := range ep.Owners {
		if o != nil {
			for _, oc := range o.Codes {
				codes = append(codes, oc.Code)
			}
		}
	}
	return codes
}

func unionOf(t *Table, ep *Endpoint, guardCodes func(Access) []errcode.Code) []errcode.Code {
	u := &codeSet{seen: map[errcode.Code]bool{}}
	u.add(ownCodes(ep)...)
	write := isWrite(ep.Method)
	if t.AdmittedBy(ep) != "" {
		// The handler answers the rest, and Codes lists all of it.
		u.addIf(write, CodeWireMismatch)
		u.addIf(t.ClientVersion, CodeUpgradeRequired)
		u.add(everyRowUnion...)
		return u.list
	}
	u.addIf(ep.Request != nil, CodeUnsupportedMediaType, CodeBadBody, CodeBodyTooLarge, CodeInvalidBody)
	u.addIf(ep.Params != nil, CodeInvalidPath)
	u.addIf(len(ep.RequestTypes) > 0, CodeUnsupportedMediaType, CodeBadBody, CodeBodyTooLarge, CodeUploadOverCap)
	u.addIf(ep.Kind == Raw, CodeHTTP11Required)
	u.addIf(ep.Kind == Socket, CodeWebsocketRequired)
	u.addIf(ep.Query != nil, CodeBadQuery)
	u.addIf(ep.Headers != nil, CodeBadHeader)
	u.addIf(ep.IfMatch, ifMatchUnion...)
	u.addIf(ep.List, CodeCursorInvalid, CodeSealingKeyUnavailable)
	u.addIf(ep.Keyed, keyedUnion...)
	u.addIf(!ep.Keyed, CodeIdempotencyKeyUnsupported)
	u.addIf(write, CodeWireMismatch)
	u.addIf(len(ep.PersonActions) > 0, CodePersonRequired)
	u.addIf(admitsKey(ep.Access.Class), CodeRateLimited)
	u.addIf(rowHolds(ep), CodeHeldLimit)
	u.addIf(t.ClientVersion, CodeUpgradeRequired)
	if guardCodes != nil {
		u.add(rowGuardCodes(ep, guardCodes)...)
	}
	u.addIf(t.isListRow(ep) && ep.Access.Class != Public, CodeAccountsUnavailable) // ListGuard.MayRead's error
	u.add(everyRowUnion...)
	// A Public row reads no account, so it never answers account_mismatch.
	u.addIf(ep.Access.Class != Public, CodeAccountMismatch)
	return u.list
}

// rowGuardCodes answers the guard's codes for each Access it is asked on
// ep: the row's own and, on a row listing PersonActions, both RecentAuth
// forms, since PersonGuard.Person may ask either.
func rowGuardCodes(ep *Endpoint, guardCodes func(Access) []errcode.Code) []errcode.Code {
	codes := slices.Clone(guardCodes(cloneAccess(ep.Access)))
	if len(ep.PersonActions) > 0 {
		codes = append(codes, guardCodes(Access{Class: Session, RecentAuth: RecentStepUp})...)
		codes = append(codes, guardCodes(Access{Class: Session, RecentAuth: RecentFullSignIn})...)
	}
	return codes
}

// readOnce asks codes once for each Access and answers that list again
// after, so a row's union, New's check of the codes and the refusals admit
// takes hold one list. It serves New alone, on one goroutine.
func readOnce(codes func(Access) []errcode.Code) func(Access) []errcode.Code {
	read := map[string][]errcode.Code{}
	return func(a Access) []errcode.Code {
		key := fmt.Sprintf("%#v", a)
		if _, ok := read[key]; !ok {
			read[key] = slices.Clone(codes(a))
		}
		return read[key]
	}
}

func cloneTable(t *Table) *Table {
	d := *t
	owners := map[*Owner]*Owner{}
	d.Endpoints = cloneRows(t.Endpoints, owners)
	d.Areas = slices.Clone(t.Areas)
	d.Owners = cloneOwners(t.Owners, owners)
	d.Adapters = cloneUses(t.Adapters, owners)
	d.Lists = cloneAccess(t.Lists)
	d.Schemes = slices.Clone(t.Schemes)
	d.GuardHeaders = slices.Clone(t.GuardHeaders)
	for i := range d.GuardHeaders {
		h := &d.GuardHeaders[i]
		h.Values, h.Uses = slices.Clone(h.Values), slices.Clone(h.Uses)
		for j := range h.Uses {
			h.Uses[j].Rows = slices.Clone(h.Uses[j].Rows)
		}
	}
	return &d
}

// cloneUses copies each listing and its adapter, rows and owners through
// owners, so an owner the table and an adapter share stays one copy.
func cloneUses(in []AdapterUse, owners map[*Owner]*Owner) []AdapterUse {
	out := slices.Clone(in)
	for i := range out {
		u := &out[i]
		u.Mount, u.Skip = slices.Clone(u.Mount), slices.Clone(u.Skip)
		if u.Adapter == nil {
			continue
		}
		a := *u.Adapter
		a.Specs = maps.Clone(a.Specs)
		a.Endpoints = cloneRows(a.Endpoints, owners)
		a.Owners = cloneOwners(a.Owners, owners)
		a.Bindings, a.Topics, a.Events = slices.Clone(a.Bindings), slices.Clone(a.Topics), slices.Clone(a.Events)
		a.Areas = slices.Clone(a.Areas)
		u.Adapter = &a
	}
	return out
}

func cloneAccess(a Access) Access {
	a.Schemes = slices.Clone(a.Schemes)
	return a
}

func cloneRows(rows []Endpoint, owners map[*Owner]*Owner) []Endpoint {
	out := slices.Clone(rows)
	for i := range out {
		ep := &out[i]
		ep.Successes = slices.Clone(ep.Successes)
		ep.ContentTypes = slices.Clone(ep.ContentTypes)
		ep.RequestTypes = slices.Clone(ep.RequestTypes)
		ep.Access.Schemes = slices.Clone(ep.Access.Schemes)
		ep.Codes = slices.Clone(ep.Codes)
		ep.Warns = slices.Clone(ep.Warns)
		ep.Owners = cloneOwners(ep.Owners, owners)
		ep.Changes = slices.Clone(ep.Changes)
		ep.Events = slices.Clone(ep.Events)
		ep.PersonActions = slices.Clone(ep.PersonActions)
		ep.Errors = slices.Clone(ep.Errors)
		if ep.Reasons != nil {
			r := make(map[errcode.Code]ReasonSet, len(ep.Reasons))
			for code, set := range ep.Reasons {
				r[code] = ReasonSet{Listed: slices.Clone(set.Listed), Open: set.Open}
			}
			ep.Reasons = r
		}
	}
	return out
}

// cloneOwners copies each owner once, so rows sharing one still share its
// copy, and its sentinels keep their identity.
func cloneOwners(in []*Owner, done map[*Owner]*Owner) []*Owner {
	out := slices.Clone(in)
	for i, o := range out {
		if o == nil {
			continue
		}
		c, ok := done[o]
		if !ok {
			cp := *o
			cp.Sentinels, cp.Outside, cp.Codes = maps.Clone(o.Sentinels), maps.Clone(o.Outside), slices.Clone(o.Codes)
			cp.Types, cp.Through = maps.Clone(o.Types), maps.Clone(o.Through)
			c = &cp
			done[o] = c
		}
		out[i] = c
	}
	return out
}

type tableChecker struct {
	t      *Table
	guard  func(Access) []errcode.Code
	owners map[*Owner]bool
	// offered are the table's scheme names.
	offered map[string]bool
	// eventAdapters names each folded event's adapter.
	eventAdapters map[eventAt]string
	errs          []error
}

// eventAt keys an event by its row and position rather than its name, so
// an event declared twice still names its adapter.
type eventAt struct {
	ep *Endpoint
	i  int
}

func (c *tableChecker) fail(format string, args ...any) {
	err := fmt.Errorf("httpwire: "+format, args...)
	whole, typed := slices.Clone(args), false
	for i, arg := range args {
		switch arg := arg.(type) {
		case reflect.Type:
			whole[i], typed = wholeName(arg), true
		case problem:
			whole[i], typed = arg.whole(), true
		}
	}
	if typed {
		err = &typedError{error: err, whole: fmt.Errorf("httpwire: "+format, whole...)}
	}
	c.errs = append(c.errs, err)
}

// typedError is a refusal that names a type by its short name, with whole,
// the same one with the type's package beside the name.
type typedError struct {
	error
	whole error
}

// tellApart answers errs with the whole text of each refusal that reads the
// same for two types of one name, and every other one as it is.
func tellApart(errs []error) []error {
	whole, twice := map[string]string{}, map[string]bool{}
	for _, err := range errs {
		if t, ok := err.(*typedError); ok {
			text, full := t.Error(), t.whole.Error()
			if was, seen := whole[text]; seen && was != full {
				twice[text] = true
			}
			whole[text] = full
		}
	}
	out := slices.Clone(errs)
	for i, err := range out {
		if t, ok := err.(*typedError); ok {
			out[i] = t.error
			if twice[t.Error()] {
				out[i] = t.whole
			}
		}
	}
	return out
}

// problem is why a type is refused: text, which opens with "type" and the
// name of t, or of an item or a key of t. A nil t is a problem of no type.
type problem struct {
	t    reflect.Type
	text string
}

func problemsOf(t reflect.Type, texts []string) []problem {
	out := make([]problem, len(texts))
	for i, text := range texts {
		out[i] = problem{t, text}
	}
	return out
}

func (p problem) String() string { return p.text }

// whole is p's text with the package beside the name it opens with.
func (p problem) whole() string {
	if p.t == nil {
		return p.text
	}
	named := []reflect.Type{p.t}
	switch p.t.Kind() {
	case reflect.Map:
		named = append(named, p.t.Elem(), p.t.Key())
	case reflect.Slice, reflect.Array, reflect.Pointer:
		named = append(named, p.t.Elem())
	default:
	}
	for _, t := range named {
		if rest, ok := strings.CutPrefix(p.text, "type "+t.String()+" "); ok {
			return "type " + wholeName(t) + " " + rest
		}
	}
	return p.text
}

// wholeName is t's name with the package that declares it, or its item's.
func wholeName(t reflect.Type) string {
	at := t
	for at.Name() == "" && slices.Contains([]reflect.Kind{reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map}, at.Kind()) {
		at = at.Elem()
	}
	if at.PkgPath() == "" {
		return t.String()
	}
	return t.String() + " (" + at.PkgPath() + ")"
}

func (c *tableChecker) table() {
	t := c.t
	if t.Catalog == nil {
		c.fail("the table has no Catalog")
	}
	if _, f := scanRoute(t.Prefix, true); f != nil {
		c.fail("Prefix %s", f)
	}
	if !t.Version.valid() {
		c.fail("the table's Version %s is outside 1.0 to %d.%d", t.Version, maxVersionPart, maxVersionPart)
	}
	if t.MaxBody < 0 {
		c.fail("the table's MaxBody is negative: %d", t.MaxBody)
	}
	if t.Window != 0 && (t.Window < minWindow || t.Window > maxWindow) {
		c.fail("the table's Window %v is outside 1 minute to 7 days", t.Window)
	}
}

var classNames = map[Class]string{Public: "Public", Session: "Session", Key: "Key", Scoped: "Scoped"}

// needsGuard refuses the first row that is not Public on a table derived
// with no guard's codes, since that row's union holds them.
func (c *tableChecker) needsGuard() {
	if c.guard != nil {
		return
	}
	for i := range c.t.Endpoints {
		// accessProblems refuses a class outside the four.
		if ep := &c.t.Endpoints[i]; ep.Access.Class != Public && classNames[ep.Access.Class] != "" && c.t.AdmittedBy(ep) == "" {
			c.fail("%s admits a %s class, which needs a guard: pass WithGuard to New, or the guard's Codes to Derive", rowAt(ep), classNames[ep.Access.Class])
			return
		}
	}
}

// rowAt names ep in a refusal, with the adapter that brought it.
func rowAt(ep *Endpoint) string {
	if ep.Adapter != "" {
		return fmt.Sprintf("row %q (adapter %q)", ep.Name, ep.Adapter)
	}
	return fmt.Sprintf("row %q", ep.Name)
}

func (c *tableChecker) rows() []*Endpoint {
	refs := make([]*Endpoint, len(c.t.Endpoints))
	for i := range c.t.Endpoints {
		refs[i] = &c.t.Endpoints[i]
	}
	return refs
}

// names checks each row's name and that no two rows share one.
func (c *tableChecker) names(refs []*Endpoint) {
	byName := map[string]*Endpoint{}
	for _, ep := range refs {
		name := ep.Name
		switch {
		case !isRowName(name):
			c.fail(`%s: the name is not "<area>.<verb>", two or more dot-separated segments of lowercase snake case`, rowAt(ep))
		case byName[name] != nil && byName[name].Adapter != ep.Adapter:
			c.fail("%s: the name is used twice, also by %s", rowAt(ep), rowAt(byName[name]))
		case byName[name] != nil:
			c.fail("%s: the name is used twice", rowAt(ep))
		default:
			byName[name] = ep
		}
	}
}

func (c *tableChecker) row(ep *Endpoint) {
	at := rowAt(ep)
	ep.Status = primaryStatus(ep)
	scanned := c.shape(ep, at)
	c.textParts(ep, at)
	c.kindAndStatus(ep, at)
	c.setsCredential(ep, at)
	c.admitted(ep, at)
	for _, p := range accessProblems(ep.Access) {
		c.fail("%s: %s", at, p)
	}
	c.rowSchemes(ep.Access, at)
	c.keyed(ep, at)
	if ep.Held && ep.Kind != JSON {
		c.fail("%s: a Held row is a JSON row", at)
	}
	c.changes(ep, at)
	c.events(ep, at)
	c.offers(ep, at)
	c.personActions(ep, at)
	for _, p := range listProblems(ep) {
		c.fail("%s: %s", at, p)
	}
	c.rowOwners(ep, at)
	ep.Errors = unionOf(c.t, ep, c.guard)
	c.verb(ep, at, scanned)
	c.refusalCodes(ep, at)
	c.codes(ep, at)
	c.reasons(ep, at)
	c.gone(ep, at)
}

// reservedVerbs ties each reserved verb to its row shape (app-api-layer.md
// 1.1); fits reads the row after its union is derived.
var reservedVerbs = map[string]struct {
	fits  func(*Endpoint, *Catalog) bool
	shape string
}{
	"list": {func(ep *Endpoint, _ *Catalog) bool { return ep.Method == http.MethodGet && ep.List }, "a GET row with List set"},
	"get": {func(ep *Endpoint, _ *Catalog) bool {
		return ep.Method == http.MethodGet && !ep.List && (ep.Kind == JSON || ep.Kind == Raw) && !answersArray(bodyOf(ep))
	}, "a JSON or Raw GET row that answers one resource, neither a List nor a JSON array"},
	verbCreate: {func(ep *Endpoint, _ *Catalog) bool {
		return ep.Method == http.MethodPost && ep.Kind == JSON && ep.Status == http.StatusCreated && len(ep.Successes) == 0
	}, "a JSON POST row whose one success is 201 with a Location"},
	"save": {func(ep *Endpoint, _ *Catalog) bool { return ep.Method == http.MethodPut && ep.IfMatch }, "a PUT row under If-Match"},
	"delete": {func(ep *Endpoint, _ *Catalog) bool {
		return ep.Method == http.MethodDelete && ep.Request == nil && len(ep.RequestTypes) == 0
	}, "a DELETE row with no Request or RequestTypes"},
	"start": {func(ep *Endpoint, cat *Catalog) bool {
		if cat == nil {
			return true
		}
		spec, ok := cat.Lookup(codeJobRunning)
		return ep.Method == http.MethodPost && ep.Status == http.StatusAccepted &&
			slices.Contains(ep.Errors, codeJobRunning) && ok && spec.Status == http.StatusConflict
	}, "a POST row answering 202, with 409 job_running in its union"},
	"cancel": {func(ep *Endpoint, _ *Catalog) bool { return ep.Method == http.MethodPost }, "a POST row"},
	"stream": {func(ep *Endpoint, _ *Catalog) bool { return ep.Method == http.MethodGet && ep.Kind == Stream }, "a GET row of kind Stream"},
}

// codeJobRunning is the app's code a start row answers while its job runs.
const codeJobRunning errcode.Code = "job_running"

const verbCreate = "create"

// answersArray reports whether an answer of type t can be a JSON array:
// through pointers and httpwire.Null, a slice or an array with no JSON or
// text form of its own, other than a slice of a byte type with none either,
// which encoding/json writes as a base64 string. A type whose pointers and
// Nulls lead back to itself is none: Derive refuses it (cycleProblem).
func answersArray(t reflect.Type) bool {
	if t == nil {
		return false
	}
	t, ends := through(t, jsonshape.SideWrite)
	switch {
	case !ends || jsonshape.CodecsOf(t).Write != jsonshape.CodecKind:
		return false
	case t.Kind() == reflect.Array:
		return true
	case t.Kind() == reflect.Slice:
		return !isBytes(t, jsonshape.SideWrite)
	default:
		return false
	}
}

func verbOf(name string) string { return name[strings.LastIndexByte(name, '.')+1:] }

// verb holds a reserved verb to its shape and any other verb, a custom
// method (AIP-136), to a GET or a POST whose path ends in the verb with
// each _ written - (app-api-layer.md 1.1), once the route scan passed its
// path: a path the scan refused has that refusal alone. No shape takes
// PATCH, so isRowMethod refuses it.
func (c *tableChecker) verb(ep *Endpoint, at string, scanned bool) {
	if !isRowName(ep.Name) {
		return
	}
	verb := verbOf(ep.Name)
	r, reserved := reservedVerbs[verb]
	segment := strings.ReplaceAll(verb, "_", "-")
	switch {
	case reserved && c.t.AdmittedBy(ep) == "" && !r.fits(ep, c.t.Catalog):
		c.fail("%s: verb %q is reserved for %s", at, verb, r.shape)
	case reserved:
	case ep.Method == http.MethodPut || ep.Method == http.MethodDelete:
		c.fail("%s: verb %q is a custom method, a GET or a POST row, never %s", at, verb, ep.Method)
	case scanned && lastSegment(ep.Path) != segment:
		c.fail("%s: Path segment %d is not %q: a custom method's path ends in its verb with each _ written -", at, strings.Count(ep.Path, "/"), segment)
	}
}

// lastSegment is path's last segment unescaped as the router matches it;
// the route scan passed path, so its escapes are whole.
func lastSegment(path string) string {
	last, _ := url.PathUnescape(path[strings.LastIndexByte(path, '/')+1:])
	return last
}

// path holds ep's Path to scanRoute, then a /.well-known/ row to wellKnown's
// rules, and refuses, under no Prefix, a first wildcard segment that would
// serve paths under /.well-known/. It reports whether the route scan
// passed the path.
func (c *tableChecker) path(ep *Endpoint, at string) bool {
	wildcards, f := pathWildcards(ep.Path)
	switch {
	case f != nil:
		c.fail("%s: Path %s", at, f)
	case c.t.Prefix == "" && strings.HasPrefix(ep.Path, "/{") && strings.Count(ep.Path, "/") > 1:
		c.fail("%s: Path segment 1 is a wildcard on a table with no Prefix, so the row would serve paths under %s", at, wellKnownRoot)
	default:
		c.wellKnown(ep, at)
		if (len(wildcards) > 0) != (ep.Params != nil) {
			c.fail("%s: Params is set exactly when the path has wildcards", at)
		}
	}
	return f == nil
}

// shape checks a row's method, path, parts, texts and MaxBody, and reports
// whether the route scan passed its path.
func (c *tableChecker) shape(ep *Endpoint, at string) (scanned bool) {
	if !isRowMethod(ep.Method) {
		c.fail("%s: the method is not GET, POST, PUT or DELETE", at)
	}
	scanned = c.path(ep, at)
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
	switch {
	case strings.TrimSpace(ep.Summary) == "":
		c.fail("%s: Summary is empty", at)
	case len(ep.Summary) > maxSummary || !utf8.ValidString(ep.Summary) || strings.ContainsFunc(ep.Summary, textsafe.IsUnsafeSingleLine):
		c.fail("%s: the summary is not one line of at most %d bytes", at, maxSummary)
	}
	if strings.TrimSpace(ep.Description) == "" {
		c.fail("%s: Description is empty", at)
	}
	if ep.MaxBody < 0 {
		c.fail("%s: MaxBody is negative: %d", at, ep.MaxBody)
	}
	return scanned
}

func (c *tableChecker) textParts(ep *Endpoint, at string) {
	parts, text := map[reflect.Type]bool{}, map[reflect.Type]bool{}
	if ep.Params != nil && ep.Params != noneType {
		c.pathParams(ep, at)
		fields, _ := textFields(ep.Params)
		c.failEach(at+": Params ", addressSecretProblems(fields))
		c.failTypes(at+": ", textPartProblems(ep.Params, fields, parts, text))
	}
	if ep.Headers != nil && ep.Headers != noneType {
		c.failTypes(at+": ", headerProblems(ep.Headers, parts, text))
		c.schemeFields(ep, at)
	}
	if ep.Query != nil && ep.Query != noneType {
		fields, problems := textFields(ep.Query)
		c.failEach(at+": Query ", append(problems, addressSecretProblems(fields)...))
		c.failTypes(at+": ", textPartProblems(ep.Query, fields, parts, text))
		if ep.Kind == Socket && slices.ContainsFunc(fields, func(f textField) bool { return f.name == AccountParam }) {
			c.fail("%s: Query has a field %s, by which a Socket row reads the account a page was built for", at, AccountParam)
		}
	}
	if ep.Request != nil {
		c.failTypes(at+": ", refusalProblems(ep.Request, newVisits()))
	}
	answers := newVisits()
	for _, t := range append([]reflect.Type{ep.Response}, successTypes(ep)...) {
		if t != nil {
			c.failTypes(at+": ", answerProblems(t, answers))
		}
	}
}

// refusalCodes refuses a type whose Refusal code the writer would not
// write on ep, neither one of FieldCodes nor in ep's union: the type of a
// Params or Query field, or of a list field's items, and a type ep's
// Request reaches. A Headers refusal carries no field.
func (c *tableChecker) refusalCodes(ep *Endpoint, at string) {
	check := func(t reflect.Type) []string {
		r, ok := methodOf[refuser](t)
		if !ok {
			return nil
		}
		code := errcode.Code(r.Refusal())
		// refusalProblem refuses a code outside the grammar.
		if _, fixed := fixedMessage(code); fixed || !isCode(string(code)) || slices.Contains(ep.Errors, code) {
			return nil
		}
		return []string{fmt.Sprintf("type %s answers Refusal %q, which is neither a field code nor in the row's union", t, code)}
	}
	// The Request walk keeps a visited set of its own, since a text part's
	// type is checked without its JSON members.
	for _, part := range []reflect.Type{ep.Params, ep.Query} {
		if part == nil || part == noneType {
			continue
		}
		fields, _ := textFields(part)
		for _, t := range textFieldTypes(fields) {
			c.failTypes(at+": ", problemsOf(t, check(t)))
		}
	}
	if ep.Request != nil {
		c.failTypes(at+": ", typeProblems(ep.Request, jsonshape.SideRead, newVisits(), check))
	}
}

// pathParams holds ep's Params fields to its path's wildcards, one each. A
// path pathWildcards refuses has no wildcards to hold them to; shape reports
// it.
func (c *tableChecker) pathParams(ep *Endpoint, at string) {
	wildcards, f := pathWildcards(ep.Path)
	if f != nil {
		return
	}
	fields, problems := textFields(ep.Params)
	for _, name := range wildcards {
		if !slices.ContainsFunc(fields, func(f textField) bool { return f.name == name }) {
			c.fail("%s: Path segment %d's wildcard has no Params field", at, wildcardSeg(ep.Path, name))
		}
	}
	for _, f := range fields {
		switch {
		case !slices.Contains(wildcards, f.name):
			c.fail("%s: Params field %q names no path wildcard", at, f.name)
		case f.optional:
			c.fail("%s: Params field %q is optional; a path value is always present", at, f.name)
		case f.list:
			c.fail("%s: Params field %q is a list; only a query value repeats", at, f.name)
		}
	}
	c.failEach(at+": Params ", problems)
}

// wildcardSeg answers the number of the segment of path declaring the
// wildcard name, counted as a routeFault counts.
func wildcardSeg(path, name string) int {
	segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	return slices.Index(segs, "{"+name+"}") + 1
}

func (c *tableChecker) failEach(prefix string, problems []string) {
	for _, p := range problems {
		c.fail("%s%s", prefix, p)
	}
}

func (c *tableChecker) failTypes(prefix string, problems []problem) {
	for _, p := range problems {
		c.fail("%s%s", prefix, p)
	}
}

var kindNames = map[Kind]string{JSON: "JSON", Raw: "Raw", Stream: "Stream", Redirect: "Redirect", Socket: "Socket"}

func (c *tableChecker) kindAndStatus(ep *Endpoint, at string) {
	kind, ok := kindNames[ep.Kind]
	if !ok {
		c.fail("%s: Kind %d is not JSON, Raw, Stream, Redirect or Socket", at, ep.Kind)
		return
	}
	if ep.Kind != JSON && ep.Response != nil {
		c.fail("%s: a %s row sets no Response", at, kind)
	}
	c.rawFields(ep, at)
	c.onlyGet(ep, at, kind)
	if ep.IfMatch && ep.Kind != JSON {
		c.fail("%s: an IfMatch row is a JSON row, whose handler receives the tag in its Call", at)
	}
	primary := ep.Status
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

// onlyGet holds a row a browser opens by itself to a GET, and a socket, whose
// request a page cannot shape, to no Headers.
func (c *tableChecker) onlyGet(ep *Endpoint, at, kind string) {
	switch ep.Kind {
	case Stream, Redirect, Socket:
		if ep.Method != http.MethodGet {
			c.fail("%s: a %s row is a GET", at, kind)
		}
	default:
	}
	if ep.Kind == Socket && ep.Headers != nil {
		c.fail("%s: a Socket row takes no Headers, since a browser sends none of a page's with a WebSocket; take them in the Query", at)
	}
}

func (c *tableChecker) pointerAnswers(ep *Endpoint, at string) {
	for _, t := range append([]reflect.Type{ep.Response}, successTypes(ep)...) {
		if t != nil && t.Kind() == reflect.Pointer {
			c.fail("%s: answer type %v is a pointer, whose nil would answer null, which the document does not allow; declare %v", at, t, t.Elem())
			continue
		}
		if strayList(t) {
			c.fail("%s: answer type %v carries a List its page rules do not read: a second List, one embedded through a pointer, under a JSON name or below another embedded struct, one whose members the answer's own shadow, or one in a field, slice, array, map, Null or union case; %s", at, t, strayRepair(ep))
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

func strayRepair(ep *Endpoint) string {
	const bound = "the List itself, or a struct written by its members that embeds it once by value, exported, under no JSON name, and names no member of its own items, next_cursor, prev_cursor, offset or total (rename one that does)"
	if ep.List {
		return "answer " + bound + ", and move every other List out"
	}
	return "remove the List, or make the row a List row answering " + bound
}

// strayList reports whether t, an answer type, carries in its JSON a List
// its page rules do not read: any List but the one listIndex binds.
func strayList(t reflect.Type) bool {
	if t == nil {
		return false
	}
	bound, _ := listIndex(t)
	return listWalk{}.parts(t, bound)
}

// listWalk is strayList's walk over what the JSON encoding writes: it
// reads each type's parts once, so a recursive type ends it.
type listWalk map[reflect.Type]bool

// reaches reports a List at t, a place no page rule reads, or in t's parts.
func (w listWalk) reaches(t reflect.Type) bool {
	if _, list := listIndex(t); list {
		return true
	}
	return w.parts(t, nil)
}

// parts reports a List no page rule reads in what encoding/json writes of
// t, as reached walks it: a Null's T, a pointer's element, then, for a type
// with no method of its own that writes it, its inner types and its union
// cases' members. bound is the index of the List the rules read, if any, whose
// members are its parts.
func (w listWalk) parts(t reflect.Type, bound []int) bool {
	if w[t] {
		return false
	}
	w[t] = true
	if elem, ok := nullElem(t, jsonshape.SideWrite); ok {
		return w.reaches(elem)
	}
	if rows, _ := offerRowsOf(t); rows != nil {
		return slices.ContainsFunc(rows, func(r OfferRow) bool { return w.reaches(r.Holds) })
	}
	switch {
	case t.Kind() == reflect.Pointer:
		return w.reaches(t.Elem())
	case jsonshape.CodecsOf(t).Write != jsonshape.CodecKind:
		return false
	}
	return w.inner(t, bound) || w.cases(t)
}

func (w listWalk) inner(t reflect.Type, bound []int) bool {
	switch {
	case isBytes(t, jsonshape.SideWrite):
		// One base64 string carries no List.
		return false
	case t.Kind() == reflect.Slice, t.Kind() == reflect.Array, t.Kind() == reflect.Map:
		return w.reaches(t.Elem())
	case t.Kind() == reflect.Struct:
		members, _ := jsonshape.Select(t, jsonshape.Fields)
		return slices.ContainsFunc(members, func(m jsonshape.Member) bool { return w.member(t, m.Path, bound) })
	default:
		return false
	}
}

// cases reports a List no page rule reads on the path to a member of a
// case of union t, a path its case flattens included; the case's own
// struct is a description of its members, never a value.
func (w listWalk) cases(t reflect.Type) bool {
	u, ok := methodOf[unioned](t)
	if !ok {
		return false
	}
	_, cases := u.Cases()
	for _, ct := range cases {
		if ct == nil || ct.Kind() != reflect.Struct {
			continue
		}
		members, _ := jsonshape.Select(ct, jsonshape.Fields)
		if slices.ContainsFunc(members, func(m jsonshape.Member) bool { return w.member(ct, m.Path, nil) }) {
			return true
		}
	}
	return false
}

// member reports a List no page rule reads on the path to struct t's
// member at path: a List the path flattens on its way, but the bound one,
// or one in the member's type.
func (w listWalk) member(t reflect.Type, path, bound []int) bool {
	for i := 1; i < len(path); i++ {
		f := t.FieldByIndex(path[:i])
		if isListAnswer(deref(f.Type)) && !slices.Equal(path[:i], bound) {
			return true
		}
	}
	return w.reaches(t.FieldByIndex(path).Type)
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

func mediaOf(t string) string {
	base, _, _ := strings.Cut(t, ";")
	return strings.ToLower(strings.TrimSpace(base))
}

// primaryStatus is ep's Status, else its kind's default; row writes it
// into Status, so every later reader reads Status.
func primaryStatus(ep *Endpoint) int {
	switch {
	case ep.Status != 0:
		return ep.Status
	case ep.Kind == Redirect:
		return http.StatusFound
	case ep.Kind == Socket:
		return http.StatusSwitchingProtocols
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

// oneStatus is the status of a kind that has one alone.
var oneStatus = map[Kind]int{Stream: http.StatusOK, Socket: http.StatusSwitchingProtocols}

// statusProblem answers why a primary status does not fit the row's kind, or
// "". An EventSource reads a stream only at 200
// (https://html.spec.whatwg.org/multipage/server-sent-events.html).
func statusProblem(ep *Endpoint, st int) string {
	switch {
	case ep.Kind == Redirect:
		if !isRedirectStatus(st) {
			return "is not a redirect: use 301, 302, 303, 307 or 308"
		}
	case oneStatus[ep.Kind] != 0:
		if want := oneStatus[ep.Kind]; st != want {
			return fmt.Sprintf("is not %d, the one status a %s answers", want, strings.ToLower(kindNames[ep.Kind]))
		}
	case !isSuccess2xx(st):
		return "is not a 2xx other than 205"
	case ep.Kind == JSON && ep.Response == nil && !isBodiless(st):
		return "has no Response, but only a 204 or a 202 has no body"
	case ep.Kind == JSON && ep.Response != nil && st == http.StatusNoContent:
		return "sets a Response, but a 204 has no body"
	case ep.Kind != JSON && st == http.StatusNoContent:
		return "is 204, but a Raw row's primary success carries one of its ContentTypes"
	}
	return ""
}

// isBodiless reports whether a JSON row may answer st with no body: a 204,
// or a 202 that starts work and answers before it ends, where a 204 would
// read as done (RFC 9110 section 15.3.3).
func isBodiless(st int) bool { return st == http.StatusNoContent || st == http.StatusAccepted }

func successProblem(ep *Endpoint, s Success) string {
	switch {
	case s.Response == noneType:
		return "sets Response to httpwire.None; leave it nil to declare none"
	case ep.Kind != JSON && s.Response != nil:
		return "sets a Response, which only a JSON row answers"
	case ep.Kind == Socket:
		return "is not 101, the one status a socket answers"
	case ep.Kind == Redirect:
		if !isRedirectStatus(s.Status) {
			return "is not a redirect: use 301, 302, 303, 307 or 308"
		}
	case !isSuccess2xx(s.Status):
		return "is not a 2xx other than 205"
	case s.Status == http.StatusNoContent && s.Response != nil:
		return "sets a Response, but a 204 has no body"
	case ep.Kind == JSON && !isBodiless(s.Status) && s.Response == nil:
		return "has no Response, but only a 204 or a 202 has no body"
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
	if a.RecentAuth > RecentFullSignIn {
		p = append(p, fmt.Sprintf("RecentAuth %d is not RecentStepUp or RecentFullSignIn", a.RecentAuth))
	}
	if a.Class == Public {
		for flag, set := range map[string]bool{"Passive": a.Passive, "RecentAuth": a.RecentAuth != 0} {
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
	case a.Class == Public:
		return "a Scope is refused on a Public row"
	}
	return ""
}

func (c *tableChecker) keyed(ep *Endpoint, at string) {
	if p := keyedProblem(ep); p != "" {
		c.fail("%s: a Keyed row is not %s", at, p)
	} else if ep.Keyed {
		c.keyedScheme(ep, at)
	}
	if ep.Window != 0 && (!ep.Keyed || ep.Window < minWindow || ep.Window > maxWindow) {
		c.fail("%s: Window %v is set only on a Keyed row, from 1 minute to 7 days", at, ep.Window)
	}
}

// setsCredential refuses SetsCredential on a row whose answer the binder cannot
// hold until its handler returns.
func (c *tableChecker) setsCredential(ep *Endpoint, at string) {
	if ep.SetsCredential && (ep.Kind == JSON && c.t.AdmittedBy(ep) == "" || ep.Kind == Stream || ep.Kind == Socket) {
		c.fail("%s: SetsCredential is set only on a Raw or Redirect row, whose answer the binder holds until its handler returns", at)
	}
}

// keyedScheme refuses a Keyed row accepting no scheme that carries its
// credential in a cookie or a header, one that carries it elsewhere, or more
// than one SchemeAmbient scheme, whose admission carries none. Whichever
// admits a request, the key's record binds the admitted principal's kind and
// credential id, so a session and an API key never see each other's answer.
func (c *tableChecker) keyedScheme(ep *Endpoint, at string) {
	carried, ambient := 0, 0
	for _, name := range ep.Access.Schemes {
		i := slices.IndexFunc(c.t.Schemes, func(s Scheme) bool { return s.Name == name })
		if i < 0 {
			return // rowSchemes names it
		}
		switch s := c.t.Schemes[i]; s.Kind {
		case SchemeAPIKeyCookie, SchemeAPIKeyHeader, SchemeBearer:
			carried++
		case SchemeAmbient:
			ambient++
		default:
			c.fail("%s: a Keyed row's scheme %q carries its credential in a cookie or header only", at, s.Name)
			return
		}
	}
	if carried == 0 || ambient > 1 {
		c.fail("%s: a Keyed row names a cookie, header or bearer scheme in Access.Schemes, and at most one SchemeAmbient scheme beside it", at)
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
	if ep.Personal && ep.Access.Class == Public {
		c.fail("%s: a Public row names no list that is one person's, since it knows no person", at)
	}
	seen := map[string]bool{}
	for _, k := range ep.Changes {
		switch {
		case seen[k]:
			c.fail("%s: Changes names %q twice", at, k)
		case !isCode(k) || len(k) > maxKindName:
			c.fail("%s: Changes names %q, which is not in the code grammar of at most %d bytes", at, k, maxKindName)
		}
		seen[k] = true
	}
}

// events holds a Stream row's events, the adapters' folded in before rows
// are checked (foldEvents): each named once in the code grammar, with a
// Data type held to answerProblems, as an answer's type is, since a client
// reads it as it reads an answer, and Readers an Access would admit, with
// no Schemes of their own.
func (c *tableChecker) events(ep *Endpoint, at string) {
	if len(ep.Events) > 0 && ep.Kind != Stream {
		c.fail("%s: only a Stream row declares Events", at)
	}
	seen := map[string]bool{}
	for i := range ep.Events {
		e := &ep.Events[i]
		ev := fmt.Sprintf("%s: event %q", at, e.Name)
		if a, ok := c.eventAdapters[eventAt{ep, i}]; ok {
			ev += fmt.Sprintf(" (adapter %q)", a)
		}
		switch {
		case !isCode(e.Name):
			c.fail("%s: the name is not in the code grammar", ev)
		case seen[e.Name]:
			c.fail("%s: declared twice", ev)
		}
		seen[e.Name] = true
		c.event(e, ev)
	}
}

// event's Data walk has a visited set of its own, so an invalid type two
// events share is reported under each.
func (c *tableChecker) event(e *Event, ev string) {
	switch {
	case e.Data == nil || e.Data == noneType:
		c.fail("%s: no Data type", ev)
	case e.Data.Kind() == reflect.Pointer:
		c.fail("%s: Data %v is a pointer, whose nil would send null, which the document does not allow; declare %v", ev, e.Data, e.Data.Elem())
	default:
		c.failTypes(ev+": ", answerProblems(e.Data, newVisits()))
	}
	if reflect.ValueOf(e.Readers).IsZero() {
		return
	}
	problems := accessProblems(e.Readers)
	if len(e.Readers.Schemes) > 0 {
		problems = append(problems, "Schemes are set only on a row's Access, which admits the stream")
	}
	for _, p := range problems {
		c.fail("%s: Readers: %s", ev, p)
	}
	if len(problems) == 0 && c.guard != nil {
		// No refusal follows from Readers. A guard that stops at a scope it does
		// not know stops here as it does at a row's.
		c.guard(cloneAccess(e.Readers))
	}
}

func (c *tableChecker) personActions(ep *Endpoint, at string) {
	if len(ep.PersonActions) > 0 && ep.Access.Class == Public {
		c.fail("%s: a Public row lists no PersonActions", at)
	}
	if len(ep.PersonActions) > 0 && ep.Method == http.MethodGet {
		c.fail("%s: a GET row lists no PersonActions, since a read decides no person-only action", at)
	}
	if len(ep.PersonActions) > 0 && ep.Keyed && !ep.Access.PersonOnly {
		c.fail("%s: a Keyed row lists PersonActions only when PersonOnly, since a kept answer must not depend on a decision taken inside the run", at)
	}
	seen := map[string]bool{}
	for _, a := range ep.PersonActions {
		switch {
		case seen[a]:
			c.fail("%s: PersonActions lists %q twice", at, a)
		case !isCode(a) || len(a) > maxReason:
			c.fail("%s: person action %q is not in the code grammar of at most %d bytes", at, a, maxReason)
		}
		seen[a] = true
	}
}

func (c *tableChecker) rowOwners(ep *Endpoint, at string) {
	for _, o := range ep.Owners {
		c.checkOwner(o, at+": Owners")
	}
}

func (c *tableChecker) checkOwner(o *Owner, at string) {
	switch {
	case o == nil:
		c.fail("%s holds a nil owner", at)
	case !c.owners[o]:
		c.owners[o] = true
		c.owner(o)
	}
}

// sameErr reports whether a and b are one sentinel by ==; a comparison
// panic means they cannot match.
func sameErr(a, b error) bool {
	defer func() { _ = recover() }()
	return a == b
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
	coded, typed := map[string]bool{}, map[reflect.Type]bool{}
	for i, oc := range o.Codes {
		switch {
		case oc.Err == nil && oc.Type == nil:
			c.fail("%s: Codes[%d] sets neither Err nor Type", at, i)
		case oc.Err != nil && oc.Type != nil:
			c.fail("%s: Codes[%d] sets both Err and Type", at, i)
		case oc.Type != nil:
			c.typeCode(at, i, oc, typed)
		default:
			c.sentinelCode(o, at, i, oc, coded)
		}
	}
	c.sentinels(o, at, coded)
	c.types(o, at, typed)
}

// unlistedSentinelError renders only the diagnostic; the cause is behind Unwrap.
type unlistedSentinelError struct {
	err error
	msg string
}

func (e *unlistedSentinelError) Error() string { return e.msg }
func (e *unlistedSentinelError) Unwrap() error { return e.err }

func (c *tableChecker) sentinelCode(o *Owner, at string, i int, oc OwnerCode, coded map[string]bool) {
	name, ok := sentinelName(o, oc.Err)
	switch {
	case !ok:
		c.errs = append(c.errs, &unlistedSentinelError{err: oc.Err, msg: fmt.Sprintf("httpwire: %s: Codes[%d] maps an error of type %T, which is not one of its Sentinels", at, i, oc.Err)})
		return
	case coded[name]:
		c.fail("%s: sentinel %s is listed twice in Codes, so the second entry never answers", at, name)
	}
	coded[name] = true
	c.ownerCode(at, "sentinel", name, oc.Code)
}

var errorType = reflect.TypeFor[error]()

// typeCode refuses an interface Type, since errors.As into one such as
// error matches every error.
func (c *tableChecker) typeCode(at string, i int, oc OwnerCode, typed map[reflect.Type]bool) {
	switch {
	case oc.Type.Kind() == reflect.Interface:
		c.fail("%s: Codes[%d]'s Type %s is an interface, not a concrete error type", at, i, oc.Type)
		return
	case !oc.Type.Implements(errorType):
		c.fail("%s: Codes[%d]'s Type %s does not implement error", at, i, oc.Type)
		return
	case typed[oc.Type]:
		c.fail("%s: type %s is listed twice in Codes, so the second entry never answers", at, oc.Type)
	}
	typed[oc.Type] = true
	c.ownerCode(at, "type", oc.Type, oc.Code)
}

func (c *tableChecker) sentinels(o *Owner, at string, coded map[string]bool) {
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
	c.reasonsFor(at, "Outside", o.Outside, func(name string) bool { _, ok := o.Sentinels[name]; return ok }, "Sentinels")
}

func (c *tableChecker) types(o *Owner, at string, typed map[reflect.Type]bool) {
	for _, name := range slices.Sorted(maps.Keys(o.Types)) {
		t := o.Types[name]
		_, through := o.Through[name]
		switch {
		case t == nil:
			c.fail("%s: Types[%q] is nil", at, name)
		case !t.Implements(errorType):
			c.fail("%s: Types[%q] is %s, which does not implement error", at, name, t)
		case errorTypeName(t) != name:
			c.fail("%s: Types[%q] is %s, whose name is not %q", at, name, t, name)
		case typed[t] && through:
			c.fail("%s: type %s is in both Codes and Through", at, name)
		case !typed[t] && !through:
			c.fail("%s: type %s is in neither Codes nor Through", at, name)
		}
	}
	c.reasonsFor(at, "Through", o.Through, func(name string) bool { _, ok := o.Types[name]; return ok }, "Types")
}

// reasonsFor refuses a name of reasons that known rejects, and a blank
// reason.
func (c *tableChecker) reasonsFor(at, field string, reasons map[string]string, known func(string) bool, what string) {
	for _, name := range slices.Sorted(maps.Keys(reasons)) {
		if !known(name) {
			c.fail("%s: %s names %s, which is not one of its %s", at, field, name, what)
		} else if strings.TrimSpace(reasons[name]) == "" {
			c.fail("%s: %s gives %s no reason", at, field, name)
		}
	}
}

func errorTypeName(t reflect.Type) string {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Name()
}

// ownerCode checks the code an owner maps what to, a kind of thing: a
// sentinel's name or a reflect.Type.
func (c *tableChecker) ownerCode(at, kind string, what any, code errcode.Code) {
	if code == "" {
		c.fail("%s: %s %v maps to an empty code", at, kind, what)
		return
	}
	if c.t.Catalog == nil {
		return
	}
	switch spec, ok := c.t.Catalog.Lookup(code); {
	case !ok:
		c.fail("%s: code %q of %s %v is not in the catalog", at, code, kind, what)
	case spec.Status == http.StatusUnauthorized:
		// RFC 9110 section 15.5.2: a 401 carries the guard's challenge.
		c.fail("%s: %s %v maps to %q, a 401, which only the guard answers, with its challenge", at, kind, what, code)
	}
}

func (c *tableChecker) codes(ep *Endpoint, at string) {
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
	if c.t.AdmittedBy(ep) != "" {
		return // its handler answers every code but the binder's in front
	}
	for _, code := range slices.Compact(slices.Sorted(slices.Values(ownCodes(ep)))) {
		spec, _ := c.t.Catalog.Lookup(code)
		switch {
		case spec.Status == http.StatusUnauthorized:
			// RFC 9110 section 15.5.2: a 401 carries the guard's challenge.
			// An owner's is refused at the owner (ownerCode).
			if slices.Contains(ep.Codes, code) {
				c.fail("%s: the row's own code %q is a 401, which only the guard answers, with its challenge", at, code)
			}
		case code == CodeInvalidPath:
			c.fail("%s: the row's own code %q is the binder's typed-stage refusal, which a handler never answers", at, code)
		case c.t.Catalog.PreLookup(code):
			c.preLookupCode(ep, at, code)
		}
	}
}

// preLookupCode refuses a PreLookup code ep lists or maps on a Keyed row,
// whose handler runs after the binder claims the key's slot, and one of
// httpwire's own, which only the binder answers. Any other row's handler
// may answer a guard's code; keeping its NoEffect is the handler's.
func (c *tableChecker) preLookupCode(ep *Endpoint, at string, code errcode.Code) {
	switch {
	case ep.Keyed:
		c.fail("%s: the row's own code %q is PreLookup, which a Keyed row's handler never answers: it runs after the binder claims the key's slot", at, code)
	case slices.Contains(preLookupCodes, code):
		c.fail("%s: the row's own code %q is httpwire's, which only the binder answers", at, code)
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
// are refused here, naming both rows and the method, never a path.
func (c *tableChecker) patterns(refs []*Endpoint) {
	if _, f := scanRoute(c.t.Prefix, true); f != nil {
		return
	}
	mux := http.NewServeMux()
	var done []*Endpoint
	for _, ep := range refs {
		if _, f := pathWildcards(ep.Path); f != nil || !isRowMethod(ep.Method) {
			continue
		}
		if !register(mux, c.t, ep) {
			c.overlap(done, ep)
			continue
		}
		for _, other := range done {
			if other.Method == ep.Method && pathsMeet(c.t.Path(other), c.t.Path(ep)) {
				c.fail("%s and %s: their %s paths overlap, so a request built for one could reach the other", rowAt(other), rowAt(ep), ep.Method)
			}
		}
		done = append(done, ep)
	}
}

// pathsMeet reports whether one request path can match both a and b,
// which ServeMux accepts together when one is more specific: segment by
// segment, two literals are equal once unescaped, as ServeMux matches
// them, or either is a wildcard.
func pathsMeet(a, b string) bool {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	if len(as) != len(bs) {
		return false
	}
	for i := range as {
		if strings.HasPrefix(as[i], "{") || strings.HasPrefix(bs[i], "{") {
			continue
		}
		x, errA := url.PathUnescape(as[i])
		y, errB := url.PathUnescape(bs[i])
		if errA != nil || errB != nil || x != y {
			return false
		}
	}
	return true
}

// overlap names each registered row ep's pattern conflicts with. The mux's
// own refusal quotes both patterns, so it is never passed on.
func (c *tableChecker) overlap(done []*Endpoint, ep *Endpoint) {
	found := false
	for _, other := range done {
		m := http.NewServeMux()
		_ = register(m, c.t, other)
		if !register(m, c.t, ep) {
			found = true
			c.fail("%s and %s: their %s patterns overlap, so one request would match both", rowAt(other), rowAt(ep), ep.Method)
		}
	}
	if !found {
		c.fail("%s: the router refuses its %s pattern", rowAt(ep), ep.Method)
	}
}

// register reports whether mux took ep's pattern.
func register(mux *http.ServeMux, t *Table, ep *Endpoint) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	mux.Handle(pattern(t, ep), http.NotFoundHandler())
	return true
}

func pattern(t *Table, ep *Endpoint) string { return ep.Method + " " + t.Path(ep) }

func isRowMethod(m string) bool {
	switch m {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete:
		return true
	}
	return false
}

// isRowName reports whether s is "<area>.<verb>": two or more segments, each
// a lowercase ASCII letter, then lowercase letters, digits and single
// underscores, not ending in an underscore.
func isRowName(s string) bool {
	segs := strings.Split(s, ".")
	if len(segs) < 2 {
		return false
	}
	return !slices.ContainsFunc(segs, func(seg string) bool { return !isNameSegment(seg) })
}

// isNameSegment reports whether seg is one segment of a row name, which is
// also an area's name.
func isNameSegment(seg string) bool {
	if seg == "" || seg[0] < 'a' || seg[0] > 'z' || seg[len(seg)-1] == '_' || strings.Contains(seg, "__") {
		return false
	}
	for i := range len(seg) {
		if b := seg[i]; b != '_' && (b < 'a' || b > 'z') && (b < '0' || b > '9') {
			return false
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

// isLiteralSegment reports whether seg, which segmentFault has found
// non-empty, is a run of RFC 3986 pchar: unreserved, sub-delims, ":" and "@",
// or a complete percent-encoding.
func isLiteralSegment(seg string) bool {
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

// gatesRule names the segments httpserver's CanonicalPaths refuses in front
// of every route.
const gatesRule = `httpserver's CanonicalPaths refuses (".", "..", either written or percent-encoded, a "\", or a percent-encoded "/" or "\")`

// encodedDots are the segments that percent-decode to "." or "..", compared
// without case, as httpserver's canonicalPath lists them.
var encodedDots = [...]string{"%2e", "%2e%2e", ".%2e", "%2e."}

// gatesRefuse reports whether the listener's gates refuse a request whose
// path holds the segment seg, by httpserver's canonicalPath rule on its
// escaped bytes, whatever else the segment holds: "." or "..", one of
// encodedDots, or a segment holding "\" (EscapedPath writes it %5C) or %2F
// or %5C in either case. In "%252F" the escape is %25 and "2F" is literal,
// so it passes, as it does at the gates.
func gatesRefuse(seg string) bool {
	if seg == "." || seg == ".." || strings.Contains(seg, `\`) ||
		slices.ContainsFunc(encodedDots[:], func(d string) bool { return strings.EqualFold(seg, d) }) {
		return true
	}
	for i := 0; i+2 < len(seg); i++ {
		if e := seg[i+1 : i+3]; seg[i] == '%' && (strings.EqualFold(e, "2f") || strings.EqualFold(e, "5c")) {
			return true
		}
	}
	return false
}

func isHex(b byte) bool { return b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F' }

// A routeFault is why Derive refuses a Prefix or a row's Path: a fixed
// reason and the segment it is about, counted from 1 after the leading "/",
// or 0 for the text as a whole. It holds none of the text, so no diagnostic
// built from it quotes a path, whatever the path breaks.
type routeFault struct {
	reason string
	seg    int
}

// String renders the fault after the field's name: `segment 2 is empty`.
func (f *routeFault) String() string {
	if f.seg == 0 {
		return f.reason
	}
	return fmt.Sprintf("segment %d %s", f.seg, f.reason)
}

// The reasons a routeFault gives.
const (
	faultRoot       = `does not start with "/"`
	faultEmpty      = "is empty"
	faultGates      = "is one " + gatesRule + ", so the listener refuses every request spelling it"
	faultLiteral    = "is not a literal of URL path characters"
	faultWildcard   = "is not a whole {name} wildcard used once"
	faultSpelling   = `decodes to ".well-known"; a path under /.well-known/ spells it so`
	faultVersion    = "is a version; no path carries one, since the API's version is Table.Version and travels in Wire-Version"
	faultPrefixRoot = `is ".well-known" once decoded; a table's rows sit under /.well-known/ only through their own Path`
)

// scanRoute checks p, a Prefix or a row's Path, and answers its wildcard
// names in order, or its fault: the first segment the gates refuse, else the
// first other fault. A Prefix is empty or "/" then literal segments; a Path
// is "/" then one or more segments, each a literal or a whole {name} used
// once.
func scanRoute(p string, prefix bool) ([]string, *routeFault) {
	if prefix && p == "" {
		return nil, nil
	}
	segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
	if i := slices.IndexFunc(segs, gatesRefuse); i >= 0 {
		return nil, &routeFault{reason: faultGates, seg: i + 1}
	}
	if !strings.HasPrefix(p, "/") {
		return nil, &routeFault{reason: faultRoot}
	}
	var names []string
	for i, seg := range segs {
		n := i + 1
		reason, name := segmentFault(seg, n == 1, prefix, names)
		if reason != "" {
			return nil, &routeFault{reason: reason, seg: n}
		}
		if name != "" {
			names = append(names, name)
		}
	}
	return names, nil
}

// segmentFault answers why seg, which the gates pass, cannot be a segment of
// a Prefix (prefix) or of a Path, or the name of the wildcard it declares: no
// segment is empty, and only a Path's is a wildcard.
func segmentFault(seg string, first, prefix bool, names []string) (reason, wildcard string) {
	switch {
	case seg == "":
		return faultEmpty, ""
	case strings.HasPrefix(seg, "{") && !prefix:
		ident, closed := strings.CutSuffix(seg[1:], "}")
		if !closed || !isIdent(ident) || slices.Contains(names, ident) {
			return faultWildcard, ""
		}
		return "", ident
	case !isLiteralSegment(seg):
		return faultLiteral, ""
	case isVersionSegment(seg):
		return faultVersion, ""
	case first:
		return rootFault(seg, prefix), ""
	}
	return "", ""
}

// rootFault refuses a first segment that spells /.well-known/ other than
// as a row's own Path writes it: a Prefix's, however spelled, which would
// serve the table's rows under /.well-known/ past wellKnown's checks, and a
// Path's percent-encoded, which under no Prefix serves the row there and
// under one reads as a /.well-known/ row it is not.
func rootFault(seg string, prefix bool) string {
	decoded, _ := url.PathUnescape(seg)
	switch {
	case decoded != wellKnownName:
		return ""
	case prefix:
		return faultPrefixRoot
	case seg != wellKnownName:
		return faultSpelling
	}
	return ""
}

// isVersionSegment reports whether seg is a path's version, such as v1, V2 or
// v1.2, however it is percent-encoded.
func isVersionSegment(seg string) bool {
	decoded, _ := url.PathUnescape(seg)
	digits := strings.TrimLeft(decoded, "vV")
	return len(decoded)-len(digits) == 1 && digits != "" && strings.Trim(digits, "0123456789.") == "" && digits[0] != '.'
}

// pathWildcards checks a row's Path and answers its wildcard names in order.
func pathWildcards(path string) ([]string, *routeFault) { return scanRoute(path, false) }

func isIdent(s string) bool {
	for i := range len(s) {
		if !isIdentByte(s[i], i == 0) {
			return false
		}
	}
	return s != ""
}
