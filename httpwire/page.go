package httpwire

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/cplieger/go/httpwire/jsonshape"
	"github.com/cplieger/go/sealed/v2"
)

// Cursor is a page cursor as the query carries it: opaque, at most 1,416
// bytes, absent on the first page. A cursor that does not open for this
// row, its path values, its query parameters but cursor and limit, the
// headers the row declares and its owner answers cursor_invalid, and so may
// one read before the list changed. On cursor_invalid, read the list again
// from its first page, without a cursor; on sealing_key_unavailable, wait
// for its Retry-After and send the same cursor again.
type Cursor string

// Bytes is at most the length go/sealed gives a direction byte and the
// longest position, sealed.ExpiringLen(1 + 1,024).
func (Cursor) Bytes() (lo, hi int) { return 0, maxSealed }

// Limit is a page size, 1 to 200; absent is 50.
type Limit int

// Range is the bound the decode holds a limit to and wiregen describes.
func (Limit) Range() (lo, hi int64) { return 1, 200 }

// Page is embedded in a List row's Query type.
type Page struct {
	Cursor Cursor `json:"cursor,omitempty"`
	Limit  Limit  `json:"limit,omitempty"`
}

// List is a List row's Response, or held by value in an exported field of
// it, embedded with no JSON name or under json:",embed", beside the app's
// own fields, none of which may take one of its five member names.
// The binder writes a nil Items as [] and answers internal_error,
// writing nothing, unless 0 <= Offset <= Total <= 999,999,999,999,999,
// Offset+len(Items) <= Total, len(Items) <= the request's Limit, PrevCursor
// is absent exactly when Offset is 0, NextCursor is absent exactly when the
// page ends at Total, and a page naming a NextCursor holds an item.
//
//nolint:govet // fieldalignment: the declaration order is the wire's member order.
type List[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
	PrevCursor string `json:"prev_cursor,omitempty"`
	// Offset is the count of items before this page's first, read with Total.
	Offset int64 `json:"offset"`
	// Total is the count of items matching the query at this read.
	Total int64 `json:"total"`
}

func (List[T]) listType() reflect.Type { return reflect.TypeFor[List[T]]() }

func (l List[T]) facts() listFacts {
	return listFacts{items: len(l.Items), offset: l.Offset, total: l.Total, next: l.NextCursor != "", prev: l.PrevCursor != ""}
}

const (
	maxPosition = 1024
	// maxSealed is sealed.ExpiringLen(1 + maxPosition), which a function
	// call cannot give a constant; a test holds the two equal.
	maxSealed    = 1416
	defaultLimit = 50
	maxTotal     = 999_999_999_999_999
	cursorAge    = 24 * time.Hour
)

type direction byte

const (
	forward direction = iota
	backward
)

var (
	// ErrPositionTooLong is SealNext's, SealPrev's and Seal's answer for a
	// position or payload over 1,024 bytes; a handler returning it answers
	// internal_error.
	ErrPositionTooLong = errors.New("httpwire: a sealed position or payload is at most 1,024 bytes")
	// ErrSealed is Open's answer for a value that does not open: tampered,
	// sealed under another sealer, purpose or credential, past its ttl, or
	// opened outside a request the binder serves or on a Public row.
	ErrSealed = errors.New("httpwire: the sealed value does not open")

	errNotList      = errors.New("httpwire: SealNext and SealPrev seal only on a List row")
	errSealUnopened = errors.New("httpwire: SealNext and SealPrev seal only after OpenCursor opened the request's cursor")
	errOpenNotList  = errors.New("httpwire: OpenCursor opens only on a List row")
	errOpenTwice    = errors.New("httpwire: OpenCursor opens a request's cursor once")
	errOpenReturned = errors.New("httpwire: OpenCursor opens only while the request's handler runs")
	errNoScope      = errors.New("httpwire: Seal needs the context of a request the binder serves")
	errPublicSeal   = errors.New("httpwire: Seal refuses a Public row, where no credential binds the handle")
)

// lengthPrefixed joins fields, each after its length, so no two field
// lists give one byte string.
func lengthPrefixed(fields ...string) string {
	var b []byte
	for _, f := range fields {
		b = binary.AppendUvarint(b, uint64(len(f)))
		b = append(b, f...)
	}
	return string(b)
}

// form is m in one byte string: its names sorted, each followed by its
// count of values and the values in order, every field length-prefixed,
// so no two maps give one string.
func form(m map[string][]string) string {
	var fields []string
	for _, name := range slices.Sorted(maps.Keys(m)) {
		fields = append(fields, name, strconv.Itoa(len(m[name])))
		fields = append(fields, m[name]...)
	}
	return lengthPrefixed(fields...)
}

func formHash(m map[string][]string) string {
	h := sha256.Sum256([]byte(form(m)))
	return string(h[:])
}

func handlePurpose(purpose, credential string) sealed.Purpose {
	return sealed.Purpose("httpwire/seal:" + lengthPrefixed(purpose, credential))
}

// openCursor answers the direction and position of a cursor sealed for p.
// A zero-byte position is an empty slice, never nil.
func openCursor(s *sealed.Sealer, p sealed.Purpose, value string) (direction, []byte, error) {
	b, _, err := s.Open(p, value)
	if err != nil {
		return 0, nil, err
	}
	if len(b) == 0 || direction(b[0]) > backward {
		return 0, nil, sealed.ErrInvalid
	}
	return direction(b[0]), b[1:], nil
}

// scope is what the binder knows of a request's principal, carried in its
// context for PrincipalOf, Seal, Open and RequirePerson.
type scope struct {
	api    *API
	ep     *Endpoint
	p      Principal
	public bool
}

type scopeKey struct{}

func scopeOf(ctx context.Context) *scope {
	s, _ := ctx.Value(scopeKey{}).(*scope)
	return s
}

// Seal seals payload, at most 1,024 bytes, under httpwire's key derived
// from WithSealer's sealer until ttl from now, under a purpose naming purpose and the principal's
// credential. Open rebuilds the purpose from its own caller's credential,
// so another credential's Open fails sealed's purpose check. It refuses a
// Public row, where a handle would come back from anyone, and wraps
// sealed's refusals (sealed.ErrShortTTL, sealed.ErrNoKey, which the row
// answers internal_error).
func Seal(ctx context.Context, purpose string, payload []byte, ttl time.Duration) (string, error) {
	s := scopeOf(ctx)
	switch {
	case s == nil:
		return "", errNoScope
	case s.public:
		return "", errPublicSeal
	case len(payload) > maxPosition:
		return "", ErrPositionTooLong
	}
	v, err := s.api.sealer.Seal(handlePurpose(purpose, s.p.credential), payload, ttl)
	if err != nil {
		return "", fmt.Errorf("httpwire: Seal: %w", err)
	}
	return v, nil
}

// Open answers the payload Seal sealed for purpose and this request's
// credential, before its ttl, else ErrSealed. On a row that is not Public,
// a sealer holding no key answers an error wrapping sealed.ErrNoKey
// instead, which the row answers internal_error.
func Open(ctx context.Context, purpose, value string) ([]byte, error) {
	s := scopeOf(ctx)
	// No handle opens on a Public row: Seal refuses one, so none is sealed
	// to its empty credential.
	if s == nil || s.public {
		return nil, ErrSealed
	}
	payload, _, err := s.api.sealer.Open(handlePurpose(purpose, s.p.credential), value)
	switch {
	case errors.Is(err, sealed.ErrNoKey):
		return nil, fmt.Errorf("httpwire: Open: %w", err)
	case err != nil:
		return nil, ErrSealed
	}
	return payload, nil
}

// WithSealer sets s, such as a sealed.KeyFile's Sealer, whose
// Derive("httpwire/v1") seals list cursors and Seal's handles, so they
// outlive a restart but not a key rotation; s's WithLongestTTL needs no
// entry for them. Without it, New derives from sealed.NewEphemeral. A
// Sealer holding no key, such as a nil KeyFile's or one not yet created, is
// taken too: until it holds one, every List row answers
// sealing_key_unavailable before its handler runs, as after its close.
func WithSealer(s *sealed.Sealer) Option {
	return func(o *options) { o.sealer, o.sealerSet = s, true }
}

// listCursor is a List request's cursor: the one the request sent, which the
// binder checks only for its length, until the handler's OpenCursor opens it
// under a bind, then the purpose its pages' cursors are sealed under.
type listCursor struct {
	sealer *sealed.Sealer
	// refused is the *Error a failed open answered, and answer the binder's
	// own copy, which the row answers when its handler returns refused.
	refused, answer *Error
	sent            string // the cursor as sent, "" on the first page
	// purpose is the one a successful open recorded.
	purpose sealed.Purpose
	at      cursorBindings
	mu      sync.Mutex
	state   openState
	// returned is set when the handler returns or panics: an open still
	// running then counts as none.
	returned bool
}

type openState uint8

const (
	openNone openState = iota
	openRunning
	openDone
	openRefused
)

// cursorBindings are a List request's purpose fields but the bind's hash:
// the row's name and declared route (its method and full path pattern, as
// the API registers it), its query's and declared headers' hashes, its
// cursor owner and its path values.
type cursorBindings struct {
	row, route, query, headers, owner string
	path                              []string
}

// purpose binds a cursor to b and to bind's SHA-256, a fixed-position field
// before the path values; nil and empty are one bind. Both purposes are
// named under httpwire/, as sealed names a purpose by its owning module, so
// an app that names its own purposes under its module never meets one, and
// they differ from their first distinct byte, so a list cursor never opens
// as a handle.
func (b *cursorBindings) purpose(bind []byte) sealed.Purpose {
	h := sha256.Sum256(bind)
	return sealed.Purpose("httpwire/bound-cursor:" + lengthPrefixed(append([]string{b.row, b.route, b.query, b.headers, b.owner, string(h[:])}, b.path...)...))
}

func (l *listCursor) seal(dir direction, pos []byte) (string, error) {
	if l == nil {
		return "", errNotList
	}
	l.mu.Lock()
	p, ok := l.purpose, l.state == openDone
	l.mu.Unlock()
	switch {
	case !ok:
		return "", errSealUnopened
	case len(pos) > maxPosition:
		return "", ErrPositionTooLong
	}
	v, err := l.sealer.Seal(p, append([]byte{byte(dir)}, pos...), cursorAge)
	if err != nil {
		return "", fmt.Errorf("httpwire: sealing a cursor: %w", err)
	}
	return v, nil
}

// OpenCursor opens the cursor the request sent under bind, the value of the
// structure the handler walks (nil and empty are one bind), and answers its
// position and direction: nil and false on the first page, else a slice of
// its own, empty for a zero-byte position. A List handler calls it once per
// request, in the read that supplies the page and before it answers: any
// later call answers an error, whatever the first answered. A sent cursor
// sealed under another bind, or that does not open for the request
// (Cursor), answers an *Error with cursor_invalid, and one met after the
// Sealer lost its key since the binder's check an *Error with
// sealing_key_unavailable; the handler returns it, and the row answers it
// while it is the first *Error errors.As finds in the handler's error,
// wrapped, joined or handed over by an As method: an earlier *Error in a join
// is mapped as any handler error is. A handler that answers a success without an
// OpenCursor that opened the cursor its request sent answers internal_error.
// On a row that is not a List row it answers an error, which the handler
// returns as internal_error, and once the handler returned, an error.
func (c Call[P, Q, B, H]) OpenCursor(bind []byte) (pos []byte, backward bool, err error) {
	return c.list.open(bind)
}

// open claims the request's one open, opens the sent cursor outside the
// lock, so a copy of the Call that calls meanwhile is refused at once, and
// settles what it found.
func (l *listCursor) open(bind []byte) (pos []byte, back bool, err error) {
	if claimErr := l.claim(); claimErr != nil {
		return nil, false, claimErr
	}
	p := l.at.purpose(bind)
	if l.sent == "" {
		return l.settle(p, nil, false, nil)
	}
	dir, pos, err := openCursor(l.sealer, p, l.sent)
	switch {
	case errors.Is(err, sealed.ErrNoKey):
		return l.settle(p, nil, false, keyless())
	case err != nil:
		return l.settle(p, nil, false, &Error{Code: CodeCursorInvalid, Message: "the cursor does not open for this list"})
	}
	return l.settle(p, pos, dir == backward, nil)
}

func (l *listCursor) claim() error {
	if l == nil {
		return errOpenNotList
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.returned:
		return errOpenReturned
	case l.state != openNone:
		return errOpenTwice
	}
	l.state = openRunning
	return nil
}

// settle records a claimed open's result under purpose p, or refused e,
// unless the handler returned meanwhile: then it records nothing.
func (l *listCursor) settle(p sealed.Purpose, pos []byte, back bool, e *Error) (opened []byte, openedBack bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.returned:
		return nil, false, errOpenReturned
	case e != nil:
		l.state, l.refused, l.answer = openRefused, e, new(*e)
		return nil, false, e
	}
	l.state, l.purpose = openDone, p
	return pos, back, nil
}

// cursorEnd is what a request's open had established when its handler
// returned: whether it opened, and the *Error it refused with beside the
// binder's own copy (writeError).
type cursorEnd struct {
	refused, answer *Error
	opened          bool
}

// close records that the handler returned, deferred so a panic records it
// too, and answers what its open had established. The handler's error is
// read after, outside the lock, since its Unwrap may call back into the
// cursor.
func (l *listCursor) close() cursorEnd {
	if l == nil {
		return cursorEnd{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.returned = true
	return cursorEnd{opened: l.state == openDone, refused: l.refused, answer: l.answer}
}

// SealNext answers the next_cursor resuming after pos, the page's last
// item: a request with it opens at pos, forward (OpenCursor). It seals under
// the bindings a successful OpenCursor recorded, the bind included, the
// first page's open too, and answers an error without one, and
// ErrPositionTooLong for a pos over 1,024 bytes; the handler returns either
// as internal_error.
func (c Call[P, Q, B, H]) SealNext(pos []byte) (string, error) { return c.list.seal(forward, pos) }

// SealPrev answers the prev_cursor ending before pos, the page's first
// item: a request with it opens at pos, backward (OpenCursor), and answers
// the Limit rows before pos in list order, or the first page when fewer
// precede it. It is bound and refused as SealNext is.
func (c Call[P, Q, B, H]) SealPrev(pos []byte) (string, error) { return c.list.seal(backward, pos) }

var (
	pageType   = reflect.TypeFor[Page]()
	cursorType = reflect.TypeFor[Cursor]()
	// pageNames are Page's query parameters, which move between the pages
	// one cursor reads, so its purpose leaves them out.
	pageNames = func() []string {
		fields, _ := textFields(pageType)
		names := make([]string, len(fields))
		for i, f := range fields {
			names[i] = f.name
		}
		return names
	}()
)

// pageIndex answers the index of the Page whose members struct t's query
// carries as its own, through the embeddings textFields walks.
func pageIndex(t reflect.Type) ([]int, bool) {
	if t == nil || t.Kind() != reflect.Struct {
		return nil, false
	}
	for f := range t.Fields() {
		if !textEmbeds(&f) {
			continue
		}
		if f.Type == pageType {
			return f.Index, true
		}
		if sub, ok := pageIndex(f.Type); ok {
			return append(slices.Clip(f.Index), sub...), true
		}
	}
	return nil, false
}

type pageAnswer interface {
	listType() reflect.Type
	facts() listFacts
}

// listIndex answers the index of the List[T] whose members t's JSON
// carries at its top level, the one List the page rules read: t itself
// (empty), or an exported field of t holding a List by value (the rules
// read and set it through reflection), each of whose members is t's member
// from it. t writes by its members, with no JSON method of its own.
func listIndex(t reflect.Type) ([]int, bool) {
	switch {
	case t == nil || t.Kind() != reflect.Struct || jsonshape.CodecsOf(t).Write != jsonshape.CodecKind:
		return nil, false
	case isListAnswer(t):
		return []int{}, true
	}
	members := jsonshape.Members(t)
	for f := range t.Fields() {
		if f.IsExported() && isListAnswer(f.Type) && membersFrom(members, f.Index, f.Type) {
			return f.Index, true
		}
	}
	return nil, false
}

// membersFrom reports whether each JSON member of list, a struct at index
// at, is among members with its path through at.
func membersFrom(members map[string]jsonshape.Member, at []int, list reflect.Type) bool {
	for name, m := range jsonshape.Members(list) {
		if got, ok := members[name]; !ok || !slices.Equal(got.Path, append(slices.Clip(at), m.Path...)) {
			return false
		}
	}
	return true
}

type listFacts struct {
	offset, total int64
	items, limit  int
	next, prev    bool
}

// problem names the first page rule f breaks, or "".
func (f listFacts) problem() string {
	switch {
	case f.total < 0 || f.total > maxTotal:
		return "total is outside 0 to 999,999,999,999,999"
	case f.offset < 0 || f.offset > f.total:
		return "offset is outside 0 to total"
	case f.offset+int64(f.items) > f.total:
		return "offset plus the page's items passes total"
	case f.prev == (f.offset == 0):
		return "prev_cursor is not present exactly when offset is past 0"
	case f.next == (f.offset+int64(f.items) == f.total):
		return "next_cursor is not present exactly when the page ends before total"
	case f.items > f.limit:
		return fmt.Sprintf("the page holds %d items, over the request's limit of %d", f.items, f.limit)
	case f.items == 0 && f.next:
		return "the page holds no items but names a next page"
	}
	return ""
}

// checkedPage answers a List row's answer to a request for limit items
// with a nil Items as [], or the page rule it breaks.
func checkedPage(body any, limit int) (page any, problem string) {
	v := reflect.ValueOf(body)
	idx, ok := listIndex(v.Type())
	if !ok {
		return body, "the answer holds no httpwire.List"
	}
	out := reflect.New(v.Type()).Elem()
	out.Set(v)
	l := out.FieldByIndex(idx)
	p, _ := reflect.TypeAssert[pageAnswer](l)
	facts := p.facts()
	facts.limit = limit
	if problem = facts.problem(); problem != "" {
		return nil, problem
	}
	if items := l.FieldByName("Items"); items.IsNil() {
		items.Set(reflect.MakeSlice(items.Type(), 0, 0))
	}
	return out.Interface(), ""
}

// pageProblem is checkedPage's rule over an encoded answer to r, whose
// List members sit at the top level whether the answer is or embeds one.
func pageProblem(r *http.Request, body []byte) string {
	var l List[json.RawMessage]
	if json.Unmarshal(body, &l) != nil {
		return ""
	}
	limit := defaultLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return ""
		}
		limit = n
	}
	f := l.facts()
	f.limit = limit
	return f.problem()
}

// openPage reads a List request's Page from d's query and holds its cursor,
// unopened, under cursorBindings' fields for the handler's OpenCursor. It
// checks only the sealer's key and the cursor's length.
func (a *API) openPage(r *http.Request, ep *Endpoint, d *decoded) *Error {
	idx, _ := pageIndex(ep.Query)
	p, _ := reflect.TypeAssert[Page](reflect.ValueOf(d.query).FieldByIndex(idx))
	d.limit = cmp.Or(int(p.Limit), defaultLimit)
	// Every page but the last seals its next cursor, so a keyless sealer is
	// refused before the handler runs rather than after it read the page.
	if a.sealer.KeyIDs().Current == "" {
		a.log().ErrorContext(r.Context(), "httpwire: the sealer holds no key", "row", ep.Name)
		return keyless()
	}
	if len(p.Cursor) > maxSealed {
		return &Error{Code: CodeCursorInvalid, Message: "the cursor does not open for this list"}
	}
	query := maps.Clone(d.sent.query)
	for _, name := range pageNames {
		delete(query, name)
	}
	d.list = &listCursor{sealer: a.sealer, sent: string(p.Cursor), at: cursorBindings{
		row: ep.Name, route: pattern(a.table, ep), query: formHash(query), headers: formHash(d.sent.headers),
		owner: PrincipalOf(r.Context()).owner, path: d.sent.path,
	}}
	return nil
}

// keyless answers a row that needs the sealer's key while it holds none,
// such as a key file not yet created or already closed.
func keyless() *Error {
	return &Error{Code: CodeSealingKeyUnavailable, Message: "the server's sealing key is not loaded"}
}

// listProblems names how ep misuses Page or List: only a List row takes
// Page or answers List[T], and a List row takes and answers both.
func listProblems(ep *Endpoint) []string {
	_, hasPage := pageIndex(ep.Query)
	_, isList := listIndex(bodyOf(ep))
	if !ep.List {
		var p []string
		if hasPage {
			p = append(p, "the Query embeds httpwire.Page, which only a List row takes")
		}
		if isList {
			p = append(p, "the Response is an httpwire.List[T], which only a List row answers")
		}
		return p
	}
	var p []string
	if !hasPage {
		p = append(p, "a List row's Query embeds httpwire.Page")
	}
	if !isList {
		p = append(p, "a List row's Response is, or embeds, an httpwire.List[T]")
	}
	if ep.Method != http.MethodGet || ep.Kind != JSON {
		p = append(p, "a List row is a JSON GET")
	}
	return p
}
