package httpwire

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/core/sealed"
)

// TestOpenRefusesAPayloadOffTheLayout seals payloads SealNext and SealPrev
// never write, under the cursor's own purpose, so only the layout check
// can refuse them.
func TestOpenRefusesAPayloadOffTheLayout(t *testing.T) {
	s := sealed.New([32]byte{7})
	p := (&cursorBindings{row: "items.list", route: "GET /api/items", query: "hash", owner: "u:acct1"}).purpose(nil)
	for name, tc := range map[string]struct {
		payload []byte
		dir     direction
		pos     []byte
		opens   bool
	}{
		"forward":                {[]byte{0, 'p'}, forward, []byte("p"), true},
		"backward, no position":  {[]byte{1}, backward, []byte{}, true},
		"an unknown direction":   {[]byte{2, 'p'}, 0, nil, false},
		"no direction byte":      {nil, 0, nil, false},
		"the largest direction":  {[]byte{0xFF}, 0, nil, false},
		"a position of 1 KiB":    {append([]byte{0}, make([]byte, maxPosition)...), forward, make([]byte, maxPosition), true},
		"a backward 1 KiB value": {append([]byte{1}, make([]byte, maxPosition)...), backward, make([]byte, maxPosition), true},
	} {
		t.Run(name, func(t *testing.T) {
			v, err := s.Seal(p, tc.payload, cursorAge)
			if err != nil {
				t.Fatal(err)
			}
			dir, pos, err := openCursor(s, p, v)
			ok := err == nil
			if ok != tc.opens || dir != tc.dir || !bytes.Equal(pos, tc.pos) {
				t.Errorf("openCursor = %v, %q, %v, want %v, %q, %v", dir, pos, ok, tc.dir, tc.pos, tc.opens)
			}
		})
	}
	t.Run("another purpose", func(t *testing.T) {
		v, err := s.Seal(p, []byte{0, 'p'}, cursorAge)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := openCursor(s, (&cursorBindings{row: "items.list", route: "GET /api/items", query: "hash", owner: "u:acct2"}).purpose(nil), v); err == nil {
			t.Error("a cursor opened for another owner")
		}
	})
}

// TestCursorPurposesNeverCollide holds field lists whose plain joins are
// equal, so only the length before each field keeps them apart, and binds
// that differ.
func TestCursorPurposesNeverCollide(t *testing.T) {
	type parts struct {
		at   *cursorBindings
		bind string
	}
	b := func(row, route, query, headers, owner string, path ...string) *cursorBindings {
		return &cursorBindings{row: row, route: route, query: query, headers: headers, owner: owner, path: path}
	}
	for name, pair := range map[string][2]parts{
		"another name, one route":          {{at: b("a", "GET /x", "", "", "")}, {at: b("b", "GET /x", "", "", "")}},
		"a colon moved across the row":     {{at: b("a:b", "", "c", "", "d")}, {at: b("a", "", "b:c", "", "d")}},
		"the row moved into the route":     {{at: b("ab", "", "", "", "")}, {at: b("a", "b", "", "", "")}},
		"the route moved into the query":   {{at: b("r", "GET /x", "", "", "")}, {at: b("r", "GET /", "x", "", "")}},
		"a colon moved across the owner":   {{at: b("a", "", "b", "", "c:d")}, {at: b("a", "", "b:c", "", "d")}},
		"a field moved into the owner":     {{at: b("", "", "", "", "ab")}, {at: b("", "", "a", "", "b")}},
		"the query moved into the headers": {{at: b("r", "", "", "h", "o")}, {at: b("r", "", "h", "", "o")}},
		"the headers moved into the owner": {{at: b("r", "", "q", "h", "o")}, {at: b("r", "", "q", "", "ho")}},
		"two path values joined":           {{at: b("r", "", "h", "", "o", "a", "b")}, {at: b("r", "", "h", "", "o", "ab")}},
		"an empty path value":              {{at: b("r", "", "h", "", "o", "")}, {at: b("r", "", "h", "", "o")}},
		"the owner moved into the path":    {{at: b("r", "", "h", "", "ox")}, {at: b("r", "", "h", "", "o", "x")}},
		"a path value moved across a cut":  {{at: b("r", "", "h", "", "o", "a/", "b")}, {at: b("r", "", "h", "", "o", "a", "/b")}},
		"another bind":                     {{at: b("r", "", "h", "", "o"), bind: "g1"}, {at: b("r", "", "h", "", "o"), bind: "g2"}},
	} {
		t.Run(name, func(t *testing.T) {
			x, y := pair[0], pair[1]
			if x.at.purpose([]byte(x.bind)) == y.at.purpose([]byte(y.bind)) {
				t.Errorf("%+v and %+v give one purpose", x, y)
			}
		})
	}
	t.Run("the layout", func(t *testing.T) {
		digest := sha256.Sum256(nil)
		want := "httpwire/bound-cursor:\x01r\x06GET /r\x01q\x01h\x01o\x20" + string(digest[:]) + "\x01p"
		if got := b("r", "GET /r", "q", "h", "o", "p").purpose(nil); string(got) != want {
			t.Errorf("purpose = %q, want %q", got, want)
		}
	})
	t.Run("nil and empty are one bind", func(t *testing.T) {
		at := b("r", "GET /r", "h", "", "o")
		if at.purpose(nil) != at.purpose([]byte{}) {
			t.Error("a nil and an empty bind give two purposes")
		}
	})
}

// TestFormsNeverCollide holds form to one string per map: a value moved
// into a name, across values or into another name gives another string, and
// the map's iteration order gives none.
func TestFormsNeverCollide(t *testing.T) {
	for name, pair := range map[string][2]map[string][]string{
		"a value moved into its name":   {{"a": {"b"}}, {"ab": {""}}},
		"two values joined":             {{"a": {"b", "c"}}, {"a": {"bc"}}},
		"a value moved to another name": {{"a": {"b", "c"}}, {"a": {"b"}, "c": {}}},
		"an empty value and none":       {{"a": {""}}, {"a": {}}},
		"a name given and not":          {{"a": {""}}, {}},
		"a value's count in the name":   {{"a1": {"b"}}, {"a": {"b"}}},
		"the values' order":             {{"a": {"b", "c"}}, {"a": {"c", "b"}}},
		"the values moved across names": {{"a": {"x"}, "b": {"y"}}, {"a": {"y"}, "b": {"x"}}},
	} {
		t.Run(name, func(t *testing.T) {
			if form(pair[0]) == form(pair[1]) {
				t.Errorf("%q and %q give one form", pair[0], pair[1])
			}
		})
	}
	t.Run("one map in any order", func(t *testing.T) {
		m := map[string][]string{}
		for i := range 64 {
			m[strconv.Itoa(i)] = []string{strconv.Itoa(i * 7)}
		}
		want := form(m)
		for range 16 {
			if got := form(maps.Clone(m)); got != want {
				t.Fatalf("form of one map changed between calls")
			}
		}
	})
}

// TestTheLongestCursorOpens holds maxSealed to the length of a sealed
// longest position, the bound the binder checks a cursor against before the
// handler.
func TestTheLongestCursorOpens(t *testing.T) {
	if want := sealed.ExpiringLen(1 + maxPosition); maxSealed != want || maxSealed != 1416 {
		t.Fatalf("maxSealed = %d, want sealed.ExpiringLen(1 + %d) = %d, which the URI-length sentence of docs/wire.md reads as 1,416", maxSealed, maxPosition, want)
	}
	s := sealed.New([32]byte{7})
	p := (&cursorBindings{row: "items.list"}).purpose(nil)
	longest, err := s.Seal(p, append([]byte{0}, make([]byte, maxPosition)...), cursorAge)
	if err != nil {
		t.Fatal(err)
	}
	if len(longest) != maxSealed {
		t.Fatalf("a %d-byte position sealed to %d bytes, want %d", maxPosition, len(longest), maxSealed)
	}
	if _, _, err := openCursor(s, p, longest); err != nil {
		t.Error("the longest sealed value does not open")
	}
}

// TestAnEarlierTagsCursorDoesNotOpen seals a cursor under the purpose
// httpwire v1.0.0-dev.78 sealed list cursors under, with the same key and
// bindings: it answers cursor_invalid, so such a cursor fails once.
func TestAnEarlierTagsCursorDoesNotOpen(t *testing.T) {
	s := sealed.New([32]byte{7})
	at := cursorBindings{row: "items.list", route: "GET /api/items", query: "q", headers: "h", owner: "u:acct1"}
	earlier := sealed.Purpose("httpwire/cursor:" + lengthPrefixed(at.row, at.query, at.headers, at.owner))
	v, err := s.Seal(earlier, []byte{0, 'p'}, cursorAge)
	if err != nil {
		t.Fatal(err)
	}
	l := &listCursor{sealer: s, at: at, sent: v}
	_, _, err = l.open(nil)
	if e, ok := errors.AsType[*Error](err); !ok || e.Code != CodeCursorInvalid {
		t.Errorf("an earlier tag's cursor answered %v, want cursor_invalid", err)
	}
}

func TestAnOpenRunningAtReturnCountsAsNone(t *testing.T) {
	for name, refusal := range map[string]*Error{"an open that succeeds": nil, "a refusal": {Code: CodeCursorInvalid}} {
		t.Run(name, func(t *testing.T) {
			m := &handlerMark{}
			l := &listCursor{sealer: sealed.New([32]byte{7}), mark: m, at: cursorBindings{row: "items.list"}}
			if err := l.claim(); err != nil {
				t.Fatal(err)
			}
			if l.close() {
				t.Error("close answered an open")
			}
			if _, _, err := l.settle(l.at.purpose(nil), []byte("p"), false, refusal); !errors.Is(err, errOpenReturned) {
				t.Errorf("the settled open answered %v, want errOpenReturned", err)
			}
			if _, issued, _ := m.resolve(refusal); refusal != nil && issued {
				t.Error("a refusal settled after the return was issued")
			}
			if _, err := l.seal(forward, []byte("p")); !errors.Is(err, errSealUnopened) {
				t.Errorf("SealNext after it answered %v, want errSealUnopened", err)
			}
			if _, err := l.seal(backward, []byte("p")); !errors.Is(err, errSealUnopened) {
				t.Errorf("SealPrev after it answered %v, want errSealUnopened", err)
			}
		})
	}
}

// TestPurposesAreHttpwiresOwn holds both purposes under httpwire's module
// name, as sealed names a purpose by its owner, so an app purpose on the
// shared Sealer named under its own module never equals one.
func TestPurposesAreHttpwiresOwn(t *testing.T) {
	for name, p := range map[string]sealed.Purpose{
		"a cursor": (&cursorBindings{row: "items.list", query: "hash", owner: "u:acct1"}).purpose(nil),
		"a handle": (&scope{p: KeyPrincipal("k:a", nil), scheme: "key"}).handlePurpose("state"),
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.HasPrefix(string(p), "httpwire/") {
				t.Errorf("purpose %q is not under httpwire/", p)
			}
		})
	}
	if c, h := (&cursorBindings{}).purpose(nil), (&scope{}).handlePurpose(""); strings.HasPrefix(string(h), string(c)) || strings.HasPrefix(string(c), string(h)) {
		t.Errorf("cursor purpose %q and handle purpose %q share a prefix", c, h)
	}
}

// A handle opens for the caller it was sealed for alone: another issuer's key
// or a session is another caller, also with the same credential text.
func TestAHandleIsItsCallers(t *testing.T) {
	const hint = "AAAAAAAAAAAAAAAAAAAAAA"
	seen := map[sealed.Purpose]string{}
	for name, caller := range map[string]*scope{
		"a key":                 {p: KeyPrincipal("7", nil), scheme: "key"},
		"another issuer's key":  {p: KeyPrincipal("7", nil), scheme: "partner"},
		"a session":             {p: SessionPrincipal("7", hint, nil), scheme: "session"},
		"a key of another name": {p: KeyPrincipal("8", nil), scheme: "key"},
	} {
		p := caller.handlePurpose("state")
		if other, ok := seen[p]; ok {
			t.Errorf("%s and %s open each other's handles", name, other)
		}
		seen[p] = name
	}
}
