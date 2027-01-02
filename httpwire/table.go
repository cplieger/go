package httpwire

import (
	"reflect"
	"time"

	"github.com/cplieger/go/core/errcode"
)

// Endpoint is one route of an app's JSON API. The binder, the guard, the
// client generator and the live lists all read it; none adds a field of its
// own beside it.
type Endpoint struct {
	Params, Query, Request, Response reflect.Type // nil is none
	// Headers is a struct of the request headers the row takes, each field
	// naming its header in a header tag; nil is none.
	Headers reflect.Type

	// Reasons maps a code of the row's union to the reasons it may carry.
	Reasons map[errcode.Code]ReasonSet

	// Name is "<area>.<verb>", two or more dot-separated segments of lowercase
	// snake case, unique in the table: the operation id and the generated
	// client function's name. A reserved verb (list, get, create, save,
	// delete, start, cancel, stream) binds the row's shape, and any other
	// verb makes a GET or a POST row.
	Name string
	// Method is GET, POST, PUT or DELETE; a GET row also answers HEAD.
	Method string
	// Path is relative to the table's Prefix: "/" then literal segments and
	// whole-segment {name} wildcards, with no literal segment the listener's
	// CanonicalPaths refuses, so the row stays reachable, and under no Prefix
	// a leading wildcard only as the one segment (scanRoute's rules). A Path
	// under a literal /.well-known/ is absolute (RFC 8615): one literal
	// suffix, on a Public row, declared once in the table. Table.Path answers
	// where it is served.
	Path string
	// Summary is one line of at most 200 bytes, required: the row's entry in
	// the reference and in every OpenAPI viewer. Description is wiregen's
	// Markdown subset, at most 16 KiB.
	Summary     string
	Description string
	// ContentTypes are a Raw row's 2xx media types, one or more, required
	// there and only there.
	ContentTypes []string
	// RequestTypes are a bytes request's media types, type/subtype with no
	// parameters, on a write with no Request. A row with neither takes no
	// body: its handler reads an empty one.
	RequestTypes []string
	// Adapter names the adapter whose row this is: an adapter library sets it
	// to its Adapter's Name on each of its rows, and an app's own row leaves
	// it "". Derive refuses an adapter's row naming another, and a table row
	// naming any: an adapter's rows reach a table only through its AdapterUse.
	Adapter string

	// Successes are the success statuses the row answers besides Status. A
	// JSON row's are a 2xx other than 204 and 205 with a Response, or a 204
	// or 202 with none; a Raw or Stream row's only a 204 with none; a
	// Redirect row's other redirect statuses with none.
	Successes []Success
	// Codes are the codes the handler answers itself; on a row its adapter
	// admits (AdapterUse.Admits) every code but the few the binder answers in
	// front, a 401 and httpwire's own included. Any other row that is not
	// Keyed may list a catalog code flagged PreLookup, such as auth_forbidden
	// for an object the principal can't read, and its owners may map one,
	// unless it is one of httpwire's own codes: the listing is the
	// declaration, whatever the guard's Codes give for the row's Access. A
	// Keyed row declares no PreLookup code, and no row a 401. A row may list
	// invalid_body, with field errors, for a body rule its types cannot
	// state; it is NoEffect, so the handler answers it only before it acts.
	// A code that the catalog marks as a [Spec.Finding] stands here too: the
	// row's rule refuses a field with it, and the row never answers it.
	Codes []errcode.Code
	// Owners are the owner code sets a JSON handler's error, returned or
	// given to KeepAnswer, is matched against, in order and before the
	// table's, unless its first *Error is a refusal the binder issued for
	// this request or has a code of the row's union.
	Owners []*Owner
	// Changes names the lists this read's rows depend on, each a kind given to
	// API.Moved, the rights to single rows included. Every 2xx says at which
	// version they are (List-Version), so the handler reads its rows after it
	// began. Empty on a write.
	Changes []string
	// Searches names the fields that the row's q finds words in, for the document.
	// A row with a q that finds in another way leaves it empty, and its Description
	// says how.
	Searches []string
	// Events are a Stream row's events.
	Events []Event
	// PersonActions names the row's person-only actions, each in the code
	// grammar and at most 64 bytes: the whole row's on a PersonOnly row, else
	// each decided inside the row through RequirePerson, which a Keyed row
	// may not do.
	PersonActions []string
	// Errors is the row's error union, filled by Derive; a value set by hand
	// is replaced.
	Errors []errcode.Code
	// Findings are those of Codes that only stand at a field, filled by Derive
	// as Errors is.
	Findings []errcode.Code

	Access Access
	// Status is the primary success status. Zero is 200, 204 for a JSON row
	// with no Response, and 302 for a Redirect, which Derive writes.
	Status int
	// MaxBody is the request body cap when not the table's; zero is the
	// table's.
	MaxBody int
	// Window is a Keyed row's idempotency window, 1 minute to 7 days; zero
	// is the table's.
	Window time.Duration
	Kind   Kind

	// Keyed takes an Idempotency-Key, on a JSON write with no RequestTypes
	// naming a cookie, header or bearer scheme in Access.Schemes, such as a
	// session's and an API key's, beside at most one SchemeAmbient scheme.
	Keyed   bool
	IfMatch bool // takes If-Match naming the tag it was read at
	// Gone is the code, 404 or 410, by which a DELETE row under If-Match says
	// that its thing is not there. A client that sent the DELETE before and
	// got no answer takes it for done.
	Gone errcode.Code
	// Check gives the row a second one, <Name>.check, a POST at its Path with
	// /check behind it: it takes the same request, saves nothing, and answers
	// what this row would refuse (Checked), while somebody still fills in a
	// form. Derive makes it, BindCheck binds it, and both handlers run one
	// rule by FindingsOf.
	Check bool
	// Checks is, on a row that Derive made for a Check or a Socket row, the row
	// it is of.
	Checks string
	// Warns are the codes the rule warns with, on a row with a Check or one
	// that answers a [Checked] itself, each with a line in the catalog, such as
	// a [Spec.Finding].
	Warns []errcode.Code
	// Conditional marks a Raw GET row whose 200 carries an ETag and whose
	// handler answers 304 with no body to a matching If-None-Match.
	Conditional bool
	List        bool // a list read: takes Page, answers List[T]
	// SetsCredential marks a row whose answer signs a principal in or out,
	// naming the new account with SetAccountHint. Its writes need
	// Account-Expect even signed out, unless its adapter admits it, and a
	// HEAD to it answers method_not_allowed.
	SetsCredential bool
	// Personal marks a read whose rows differ per principal within one shape.
	// The lists it names are each one person's (API.Moved), but in a OnePerson
	// table.
	Personal bool
	// Held marks a JSON row that holds the request open, run under the
	// app's WithHold.
	Held bool
	// ShownOnce marks an answer carrying a secret shown once; such a row is
	// never Keyed.
	ShownOnce bool
}

// ReasonSet is the reasons one code may carry on a row. Open marks a set the
// row cannot close (a field name rides in the reason): Listed holds the
// known ones, and a client must accept any other.
type ReasonSet struct {
	Listed []string
	Open   bool
}

// Success is one success status a row answers besides its primary one.
type Success struct {
	Response reflect.Type // nil is none (a 204, or a JSON row's 202)
	Status   int
}

// Event is one event a Stream row sends.
type Event struct {
	// Data is the JSON data type, held to an answer type's rules;
	// docs/concepts/streams.md gives the publisher's duty for each event.
	Data reflect.Type
	// Name is the SSE event name, in the code grammar.
	Name string
	// Readers says who receives an app's event; zero is everybody the row
	// admits.
	Readers Access
}

// Access says who a row admits. Its classes are the guard's.
type Access struct {
	// Scope is the name of one of the app's permissions, which the guard
	// holds the caller to: required on Scoped, optional on Session and Key,
	// refused on Public.
	Scope string
	// Or are more of the app's permissions, each of which opens the row in
	// Scope's place. Give a read those that may change what it shows: a caller
	// with one of them alone then gets the tag that its save has to send.
	// Derive refuses Or on a write and on a Socket.
	Or []string
	// Schemes are the Table's Schemes this row accepts, any one admitting a
	// request: none on a Public row, at least one on any other.
	Schemes []string
	Class   Class
	// RecentAuth asks a session to have authenticated recently: zero asks
	// nothing.
	RecentAuth Recency
	// PersonOnly refuses every API key whatever its scopes; valid only on a
	// Session row.
	PersonOnly bool
	// TakesSecret says that a request for the row can hold a secret, whether this one does or
	// not, so a guard can refuse it where nobody may send one, such as over plain HTTP. Derive
	// sets it on a row with a [Secret] anywhere in the types of its Request and Headers, and on
	// its check. Set it yourself where no type shows the secret: in an upload, in raw JSON, or
	// in a plain string. An adapter that admits its callers itself has to look at it itself.
	TakesSecret bool
	Passive     bool // not session activity
}

// Scopes are the permissions of which any one opens the row: Scope, then Or.
// A row without a Scope has none.
func (a Access) Scopes() []string {
	if a.Scope == "" {
		return nil
	}
	return append([]string{a.Scope}, a.Or...)
}

// Recency is how recently a row asks a session to have authenticated.
type Recency uint8

// The recency forms.
const (
	// RecentStepUp asks a recent step-up of any form, a second-factor code
	// included.
	RecentStepUp Recency = iota + 1
	// RecentFullSignIn asks a recent full sign-in, which a code step-up
	// never satisfies.
	RecentFullSignIn
)

// Class is a row's admission class. The zero Class is refused.
type Class uint8

// The admission classes.
const (
	Public Class = iota + 1
	Session
	Key
	Scoped
)

// Kind is what a row answers on success.
type Kind uint8

// The row kinds.
const (
	// JSON answers Response as JSON, or nothing with no Response.
	JSON Kind = iota
	// Raw answers a body of one of the row's ContentTypes the handler writes
	// itself, over HTTP/1.1 or HTTP/2: an HTTP/1.0 request answers
	// http11_required.
	Raw
	// Stream answers text/event-stream.
	Stream
	// Redirect answers a 3xx whose Location the handler builds from server
	// values only.
	Redirect
	// Socket is a GET that opens a WebSocket, which a library of the app's
	// serves (BindSocket). It is held and ends with the credential, as a Stream
	// does, takes no Headers, since a browser sends none of a page's, and is no
	// sign of life of its session (Access.Passive). Derive makes a second row
	// for it, <Name>.check, which says why it does not open.
	Socket
)

// Table is an app's API: its rows, owners and live lists.
type Table struct {
	Catalog *Catalog
	// derivedAs is the table Derive returned, so a copy of it reads as
	// underived.
	derivedAs *Table
	// Prefix starts every row's full path but a /.well-known/ row's, Prefix
	// then Path (Table.Path): "/api", or "" for rows at the root. Its
	// segments are literal ones a Path may hold, the first never ".well-known"
	// however spelled: a row sits under /.well-known/ only through its own
	// Path.
	Prefix    string
	Endpoints []Endpoint
	// Areas describe every area the table's own rows are in, each once,
	// and no area no row is in. Derive adds each adapter's Areas a mounted
	// row is in, and refuses an area a row is in that neither describes.
	Areas []Area
	// Owners are tried on every row after the row's own Owners; a match
	// answers only when its code is in that row's union, and adds no code to
	// any union.
	Owners []*Owner
	// Adapters are the adapters whose rows, owners, codes and events
	// Derive folds into the table; the Guard stays the table's, but for the
	// rows of an adapter listed with Admits.
	Adapters []AdapterUse
	// Schemes are the ways the table's listener authenticates a request.
	Schemes []Scheme
	// GuardHeaders are the request headers only the guard reads.
	GuardHeaders []GuardHeader
	// Lists says who may be told that a list has changed: set exactly when a read
	// names Changes. Derive then makes the rows lists.live, a Stream, and
	// lists.now. Which lists somebody hears of, the reads that name them decide
	// (ListGuard).
	Lists Access
	// Version is the API's version; zero is 1.0. docs/api-version.md says
	// which change raises which number.
	Version APIVersion
	// MaxBody is the request body cap; zero is 64 KiB.
	MaxBody int
	// Window is how long a Keyed row with no Window of its own keeps an
	// answer: 10 minutes when zero, else 1 minute to 7 days. Derive copies
	// it onto each such row, so the document publishes every row's window.
	Window time.Duration
	// OnePerson says only one person can sign in, so the lists of a Personal
	// read are everybody's.
	OnePerson bool
	// ClientVersion says the clients the app ships send their version in
	// Client-Version (HeaderClientVersion), which the client version floor
	// reads (WithClientFloor); false is no floor.
	ClientVersion bool
}

// Area describes one row-name area, the first segment of each of its rows'
// names: the reference groups those rows under it, and the document writes
// it as the tag the rows carry.
type Area struct {
	// Name is one row-name segment, such as "jobs" or "job_runs".
	Name string
	// Description is what the area's rows act on, in wiregen's Markdown
	// subset (wiregen/docs/reference.md), at most 16 KiB.
	Description string
}

// Scheme is one way a listener authenticates a request, by the name rows
// accept it under, which is also the document's components key of a typed
// kind's scheme.
type Scheme struct {
	// Name is in the code grammar, unique in the table.
	Name string
	// Param is the cookie or header an API key travels in: set on
	// SchemeAPIKeyCookie and SchemeAPIKeyHeader only.
	Param string
	Kind  SchemeKind
}

// SchemeKind is how a Scheme carries its credential. The zero SchemeKind
// is refused.
type SchemeKind uint8

// The scheme kinds, each an OpenAPI 3.1 security scheme type (section
// 4.8.27) but SchemeNone and SchemeAmbient.
const (
	SchemeAPIKeyCookie SchemeKind = iota + 1 // apiKey in a cookie
	SchemeAPIKeyHeader                       // apiKey in a header
	// SchemeBearer is http bearer (RFC 6750). An app's Guard reads its
	// credential with textsafe.BearerCredential(r.Header).
	SchemeBearer
	SchemeMutualTLS // a client certificate
	// SchemeNone is an admission OpenAPI has no type for, a peer on a
	// socket no browser can reach or a token in the body, which Admit
	// reads from the form a middleware in front of the API parsed, since
	// Admit gets no body. Its credential travels in no header field: the
	// binder strips only the other kinds' headers before a handler, so a
	// guard MUST declare a header credential as SchemeAPIKeyHeader. A row
	// accepting it alone requires no scheme in the document.
	SchemeNone
	// SchemeAmbient is an admission on nothing the request carries, on a
	// listener a browser can reach, such as a development bypass that
	// admits every request as one principal. A browser on another site can
	// send such a write as easily as a cookie one, so CredentialNames
	// answers EveryWrite for it and the gate checks every write of the
	// table. The document leaves it out of every row's security: it asks
	// nothing of the client.
	SchemeAmbient
)

// PersonOnlyDescription is the reach of every person-only action, one
// sentence a generated document writes beside each.
const PersonOnlyDescription = "Reachable only by a person's own session, stepped up where the row requires recent authentication, " +
	"or by the owner's admin principal; by an API key only where the row takes keys and the app lets this one do it."

// Derived reports whether t is a table Derive returned, so a generator that
// requires one need not repeat Derive's checks. A copy of that table is not,
// and an edit made to it after Derive is never checked.
func (t *Table) Derived() bool { return t != nil && t.derivedAs == t }
