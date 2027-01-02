// Package apiversion compares two OpenAPI documents of one API, as wiregen
// writes them, and says whether the version of the later one is high enough
// for what changed.
package apiversion

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"reflect"
	"slices"
	"strings"

	"github.com/cplieger/go/httpwire"
)

// Unseen answers the changes Check cannot see, one line each, since a
// document does not hold them. Whoever makes one raises the version's first
// number.
func Unseen() []string {
	return []string{
		"something means something else",
		"a value that is left out has another default",
		"a list comes in another order",
		"the app's own code refuses what it took before",
		"a map takes fewer keys",
	}
}

// Check holds the version of the document now to what changed since
// released, the document of the last stable release: its first number must
// be higher when a program built for released can no longer rely on the API,
// and its second when something was added
// (https://github.com/cplieger/go/blob/dev/httpwire/docs/api-version.md).
// Its error names each change that asks for a higher number than now has. A
// change it does not know asks for the first. Unseen says what it cannot see.
// An input it cannot read is an error wrapping ErrInput, and a released
// document from before version numbers one wrapping ErrNoVersion.
func Check(released, now []byte) error {
	was, wasDoc, err := versionOf("the released document", released)
	if err != nil {
		return err
	}
	is, isDoc, err := versionOf("the document", now)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInput, err)
	}
	if explainsAtCalls(wasDoc) {
		return fmt.Errorf("%w: the released document explains its error codes at each call, as one from before version numbers", ErrNoVersion)
	}
	c := &check{was: wasDoc, is: isDoc, noted: map[apiChange]bool{}}
	c.document()
	want := was
	switch slices.MaxFunc(append(c.changes, apiChange{}), func(a, b apiChange) int { return int(a.number) - int(b.number) }).number {
	case firstNumber:
		want = httpwire.APIVersion{Major: was.Major + 1}
	case secondNumber:
		want = httpwire.APIVersion{Major: was.Major, Minor: was.Minor + 1}
	default:
	}
	if is.Major > want.Major || is.Major == want.Major && is.Minor >= want.Minor {
		return nil
	}
	return c.tooLow(was, is, want)
}

// explainsAtCalls reports a document of the form before version numbers: a
// response holds an object of its error codes, which one of today lists.
func explainsAtCalls(doc map[string]any) bool {
	paths := members(doc, "paths")
	for path := range paths {
		for method := range members(paths, path) {
			responses := members(members(members(paths, path), method), "responses")
			for status := range responses {
				if members(members(responses, status), kwErrorCodes) != nil {
					return true
				}
			}
		}
	}
	return false
}

// check is one comparison of two documents.
type check struct {
	was, is map[string]any
	noted   map[apiChange]bool
	// seen is the pairs compared for the operation at hand, whose name at
	// leads each change.
	seen    map[seenPair]bool
	at      string
	changes []apiChange
}

// tooLow names want, the version the changes need, and each change that asks
// for more than is.
func (c *check) tooLow(was, is, want httpwire.APIVersion) error {
	var b strings.Builder
	fmt.Fprintf(&b, "apiversion: the API's version is %s and was %s in the last release; it must be %s or higher", is, was, want)
	for _, n := range []struct {
		number numberOf
		word   string
	}{{firstNumber, "first"}, {secondNumber, "second"}} {
		if n.number == secondNumber && want.Major > was.Major {
			break // the first number covers what was added
		}
		lines := 0
		for _, ch := range c.changes {
			if ch.number != n.number {
				continue
			}
			lines++
			if lines <= maxLines {
				fmt.Fprintf(&b, "\n  %s number: %s", n.word, ch.text)
			}
		}
		if lines > maxLines {
			fmt.Fprintf(&b, "\n  and %d more", lines-maxLines)
		}
	}
	return errors.New(b.String())
}

// ErrInput is what Check's error wraps for a document it cannot read, and
// ErrNoVersion for a released document whose info.version is no version of
// this form, as one from before version numbers.
var (
	ErrInput     = errors.New("apiversion: a document cannot be read")
	ErrNoVersion = errors.New("apiversion: the document names no version such as 1.0")
)

func versionOf(what string, b []byte) (httpwire.APIVersion, map[string]any, error) {
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber() // a limit may be past what a float64 holds exactly
	if err := dec.Decode(&doc); err != nil {
		return httpwire.APIVersion{}, nil, fmt.Errorf("%w: %s is no JSON object: %w", ErrInput, what, err)
	}
	info, _ := doc["info"].(map[string]any)
	v, ok := httpwire.ParseAPIVersion(str(info, "version"))
	if !ok {
		return v, nil, fmt.Errorf("%w: %s has %q in info.version", ErrNoVersion, what, str(info, "version"))
	}
	return v, doc, nil
}

// maxLines bounds the changes an error names, since one change of a type
// that every call shares is a line for each call.
const maxLines = 100

// numberOf is which number of the version a change raises.
type numberOf int

const (
	_ numberOf = iota
	secondNumber
	firstNumber
)

type apiChange struct {
	text   string
	number numberOf
}

// seenPair is one pair of schemas compared on one side.
type seenPair struct {
	was, is place
	answer  bool
}

func (c *check) enter(at string) { c.at, c.seen = at, map[seenPair]bool{} }

func (c *check) note(n numberOf, format string, args ...any) {
	ch := apiChange{number: n, text: c.at + fmt.Sprintf(format, args...)}
	if !c.noted[ch] {
		c.noted[ch] = true
		c.changes = append(c.changes, ch)
	}
}

func (c *check) first(format string, args ...any)  { c.note(firstNumber, format, args...) }
func (c *check) second(format string, args ...any) { c.note(secondNumber, format, args...) }

// rest notes every member of was and is that differs and is not one of
// known, which its caller compares or which holds only text. A member that
// is null differs from one that is not there.
func (c *check) rest(what string, was, is map[string]any, known ...string) {
	for _, k := range bothKeys(was, is) {
		_, before := was[k]
		_, after := is[k]
		if !slices.Contains(known, k) && (before != after || !reflect.DeepEqual(was[k], is[k])) {
			c.first("%s changed its %s", what, k)
		}
	}
}

func bothKeys(was, is map[string]any) []string {
	keys := map[string]bool{}
	for k := range was {
		keys[k] = true
	}
	for k := range is {
		keys[k] = true
	}
	return slices.Sorted(maps.Keys(keys))
}

// each hands every name of was and is to the function its fate asks for.
func each(was, is map[string]any, gone, added, both func(name string)) {
	for _, k := range bothKeys(was, is) {
		_, before := was[k]
		_, after := is[k]
		switch {
		case !after:
			gone(k)
		case !before:
			added(k)
		default:
			both(k)
		}
	}
}

func members(m map[string]any, k string) map[string]any {
	v, _ := m[k].(map[string]any)
	return v
}

func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }

func list(m map[string]any, k string) []any { a, _ := m[k].([]any); return a }

// named indexes a list of objects by the name key gives each.
func named(l []any, key func(map[string]any) string) map[string]any {
	out := map[string]any{}
	for _, v := range l {
		if m, ok := v.(map[string]any); ok {
			out[key(m)] = m
		}
	}
	return out
}

// set indexes a list by each value: a text by itself, any other by its JSON
// text.
func set(l []any) map[string]any {
	out := map[string]any{}
	for _, v := range l {
		k, ok := v.(string)
		if !ok {
			b, _ := json.Marshal(v)
			k = string(b)
		}
		out[k] = true
	}
	return out
}

func (c *check) document() {
	c.rest("the document", c.was, c.is, "info", "tags", "paths", "components", "x-concepts", "x-topics", kwErrorCodes, kwFindings)
	was, is := members(c.was, "components"), members(c.is, "components")
	c.rest("the document's components", was, is, "schemas", "securitySchemes")
	each(members(was, "securitySchemes"), members(is, "securitySchemes"),
		func(k string) { c.first("the way to sign in %q is gone", k) },
		func(string) {}, // a row that takes it says so
		func(k string) {
			c.rest(fmt.Sprintf("the way to sign in %q", k), members(members(was, "securitySchemes"), k), members(members(is, "securitySchemes"), k), "description")
		})
	topic := func(m map[string]any) string { return str(m, "name") }
	each(named(list(c.was, "x-topics"), topic), named(list(c.is, "x-topics"), topic),
		func(k string) { c.first("the topic %q is gone", k) },
		func(k string) { c.second("the topic %q is new", k) },
		func(string) {})
	c.paths()
	c.enter("")
}

// methods are the members of a path that are operations.
var pathMethods = []string{"delete", "get", "post", "put"}

func (c *check) paths() {
	was, is := members(c.was, "paths"), members(c.is, "paths")
	for _, path := range bothKeys(was, is) {
		before, after := members(was, path), members(is, path)
		c.enter(path + ": ")
		c.rest("the path", before, after, pathMethods...)
		for _, method := range pathMethods {
			old, now := members(before, method), members(after, method)
			op := now
			if op == nil {
				op = old
			}
			if op == nil {
				continue
			}
			c.enter(operationAt(method, path, op))
			switch {
			case now == nil:
				c.first("the call is gone")
			case old == nil && shadows(was, method, path):
				c.first("the new call takes a path that another one answered before")
			case old == nil:
				c.second("the call is new")
			default:
				c.operation(old, now)
			}
		}
	}
}

// operationAt names an operation as a change does, with the library that
// brings it, since a new version of one can change an app's API.
func operationAt(method, path string, op map[string]any) string {
	at := strings.ToUpper(method) + " " + path + " (" + str(op, "operationId")
	if a := str(op, "x-adapter"); a != "" {
		at += ", from " + a
	}
	return at + "): "
}

// shadows reports whether a path of was with a {name} answered path, which
// is new and more exact, so net/http now sends its requests elsewhere.
func shadows(was map[string]any, method, path string) bool {
	segments := strings.Split(path, "/")
	for old := range was {
		if members(members(was, old), method) == nil {
			continue
		}
		parts := strings.Split(old, "/")
		if len(parts) != len(segments) {
			continue
		}
		covered := true
		for i, p := range parts {
			covered = covered && (strings.HasPrefix(p, "{") || p == segments[i])
		}
		if covered {
			return true
		}
	}
	return false
}

func (c *check) operation(was, is map[string]any) {
	c.rest("the call", was, is, "summary", "description", "tags", "x-adapter", "operationId", "parameters", "requestBody", "responses",
		"security", "x-access", "x-idempotency", "x-person-only", "x-reasons", "x-resend", "x-check", "x-changes", "x-searches", "x-max-body-bytes")
	if o, n := str(was, "operationId"), str(is, "operationId"); o != n {
		c.first("the call was named %s", o)
	}
	c.access(was, is)
	c.parameters(was, is)
	c.requestBody(members(was, "requestBody"), members(is, "requestBody"))
	c.idempotency(members(was, "x-idempotency"), members(is, "x-idempotency"))
	c.resend(members(was, "x-resend"), members(is, "x-resend"))
	c.check(members(was, "x-check"), members(is, "x-check"))
	c.reasons(was, is)
	c.limit("the request's body", "x-max-body-bytes", was, is, false, false)
	each(set(list(was, "x-changes")), set(list(is, "x-changes")),
		func(k string) { c.first("it no longer names the list %q, so an open page misses its changes", k) },
		func(k string) { c.second("it names the list %q", k) },
		func(string) {})
	each(set(list(was, "x-searches")), set(list(is, "x-searches")),
		func(k string) { c.first("its search no longer looks into %q", k) },
		func(k string) { c.second("its search looks into %q too", k) },
		func(string) {})
	c.responses(members(was, "responses"), members(is, "responses"))
}

// access compares who may call: another way to sign in, another kind of
// caller or a dropped condition is an addition, everything else a new
// demand. x-access says whether a call is public and which scope it asks;
// security leaves out a scheme OpenAPI has no type for.
func (c *check) access(was, is map[string]any) {
	old, now := members(was, "x-access"), members(is, "x-access")
	wasPublic, isPublic := str(old, "class") == "public", str(now, "class") == "public"
	each(set(list(members(was, "x-person-only"), "actions")), set(list(members(is, "x-person-only"), "actions")),
		func(k string) { c.second("a key may now do %q", k) },
		func(k string) { c.first("only a person may now do %q", k) },
		func(string) {})
	switch {
	case wasPublic && !isPublic:
		c.first("the call now needs a sign-in")
		return
	case isPublic && !wasPublic:
		c.second("the call no longer needs a sign-in")
		return
	}
	before, after := signIns(was), signIns(is)
	each(before, after,
		func(k string) { c.first("the call no longer takes %s", k) },
		func(k string) {
			if len(before) == 0 && after[noSignIn] == nil {
				c.first("the call now takes %s, and before it asked for none", k)
				return
			}
			c.second("the call also takes %s", k)
		},
		func(string) {})
	// A scoped call takes both a session and a key, and its scope binds the
	// key alone, which is new where only sessions called.
	fromSession := str(old, "class") == classSession && str(now, "class") == classScoped
	c.scopes(scopesOf(old), scopesOf(now), fromSession)
	for _, k := range bothKeys(old, now) {
		_, demands := now[k]
		switch {
		case k == "scope", k == "or", reflect.DeepEqual(old[k], now[k]):
		case k == "class" && str(now, "class") == classScoped:
			c.second("the call also takes %s", map[any]string{classSession: "an API key", "key": "a session"}[old[k]])
		case !demands:
			c.second("the call no longer asks for %s", k)
		default:
			c.first("the call asks for another %s", k)
		}
	}
}

// scopesOf is the scopes of an x-access, each of which opens the call.
func scopesOf(access map[string]any) map[string]any {
	out := set(list(access, "or"))
	if s := str(access, "scope"); s != "" {
		out[s] = true
	}
	return out
}

func (c *check) scopes(was, is map[string]any, fromSession bool) {
	switch {
	case len(was) == 0:
		if len(is) > 0 && !fromSession {
			c.first("the call asks for another scope")
		}
	case len(is) == 0:
		c.second("the call no longer asks for scope")
	default:
		each(was, is,
			func(k string) { c.first("the call no longer takes the scope %q", k) },
			func(k string) { c.second("the call takes the scope %q", k) },
			func(string) {})
	}
}

// The classes of a call that takes sessions, and one that takes keys too.
const (
	classSession = "session"
	classScoped  = "scoped"
)

// noSignIn is a way to call that asks for no credential OpenAPI names.
const noSignIn = "no sign-in"

// signIns is the ways to sign in of an operation, without their scope, which
// x-access holds once for all of them.
func signIns(op map[string]any) map[string]any {
	out := map[string]any{}
	for _, v := range list(op, "security") {
		names, _ := v.(map[string]any)
		if len(names) == 0 {
			out[noSignIn] = true
		}
		for name := range names {
			out[fmt.Sprintf("the sign-in %q", name)] = true
		}
	}
	return out
}

// callers is the kinds of caller that op, an operation before the change,
// took: the ones to compare the parameter was and is for, by the names of
// x-principal-kinds. It is one with no name where neither side tells them
// apart.
func callers(op, was, is map[string]any) []string {
	class := str(members(op, "x-access"), "class")
	switch {
	case was["x-principal-kinds"] == nil && is["x-principal-kinds"] == nil:
		return []string{""}
	case class == classScoped:
		return []string{"key", classSession}
	default:
		return []string{class}
	}
}

// useOf says how a call from kind has the parameter p: whether the server
// reads it, and whether it must be sent.
func useOf(p map[string]any, kind string) (read, must bool) {
	kinds := members(p, "x-principal-kinds")
	if kinds == nil {
		return true, p["required"] == true
	}
	use := members(kinds, kind)
	return use != nil, use["required"] == true
}

// parameters compares what a call sends beside its body, for each kind of
// caller that the call took before.
func (c *check) parameters(was, is map[string]any) {
	key := func(p map[string]any) string { return str(p, "in") + " " + str(p, "name") }
	old, now := named(list(was, "parameters"), key), named(list(is, "parameters"), key)
	each(old, now,
		func(k string) { c.first("the %s is gone", k) },
		func(k string) {
			for _, kind := range callers(was, nil, members(now, k)) {
				if _, must := useOf(members(now, k), kind); must {
					c.first("the %s is new and must be sent%s", k, from(kind))
					return
				}
			}
			c.second("the %s is new", k)
		},
		func(k string) {
			o, n := members(old, k), members(now, k)
			for _, kind := range callers(was, o, n) {
				read, must := useOf(o, kind)
				reads, musts := useOf(n, kind)
				switch {
				case read && !reads:
					c.first("the %s is no longer read%s", k, from(kind))
				case reads && !read && !musts:
					c.second("the %s is also read%s", k, from(kind))
				default:
					c.demand("the "+k, from(kind), must, musts)
				}
			}
			c.schema("the "+k, o["schema"], n["schema"], false)
			c.rest("the "+k, o, n, "in", "name", "required", "x-principal-kinds", "schema", "description", "example", "examples")
		})
}

// from names the kind of caller a change is about, "" for one that has none.
func from(kind string) string {
	if kind == "" {
		return ""
	}
	return " from a " + kind
}

// demand compares whether a request must hold what, by is a kind of caller
// or "".
func (c *check) demand(what, by string, was, is bool) {
	switch {
	case is && !was:
		c.first("%s must now be sent%s", what, by)
	case was && !is:
		c.second("%s may now be left out%s", what, by)
	}
}

func (c *check) requestBody(was, is map[string]any) {
	switch {
	case was == nil && is == nil:
		return
	case was == nil:
		c.first("the call now takes a body")
		return
	case is == nil:
		c.first("the call no longer takes a body")
		return
	}
	c.demand("the body", "", was["required"] == true, is["required"] == true)
	c.rest("the body", was, is, "required", "content", "description")
	old, now := members(was, "content"), members(is, "content")
	each(old, now,
		func(k string) { c.first("the body is no longer taken as %s", k) },
		func(k string) { c.second("the body is also taken as %s", k) },
		func(k string) {
			c.schema("the request", members(old, k)["schema"], members(now, k)["schema"], false)
			c.rest("the body as "+k, members(old, k), members(now, k), "schema", "example", "examples")
		})
}

func (c *check) idempotency(was, is map[string]any) {
	switch {
	case was == nil && is == nil:
	case was == nil:
		c.first("the call now needs an Idempotency-Key")
	case is == nil:
		c.first("the call no longer takes an Idempotency-Key")
	default:
		o, n := number(was["window_s"]), number(is["window_s"])
		switch {
		case o == nil || n == nil || n.Cmp(o) < 0:
			c.first("a repeated write is recognised for a shorter time (%v s, before %v s)", is["window_s"], was["window_s"])
		case n.Cmp(o) > 0:
			c.second("a repeated write is recognised for a longer time")
		}
		c.rest("the Idempotency-Key", was, is, "window_s")
	}
}

// resend compares how a client sends a write again by itself. An older
// document that does not say it is no change.
func (c *check) resend(was, is map[string]any) {
	if was == nil {
		return
	}
	o, n := str(was, "by"), str(is, "by")
	switch o {
	case n:
	case "never":
		c.second("a client may now send the write again by itself, by its %s", n)
	default:
		c.first("a client may no longer send the write again by its %s", o)
	}
	if o, n := str(was, "gone"), str(is, "gone"); o != n && str(was, "by") == str(is, "by") {
		c.first("a repeat that finds nothing answers %s, before %s", cmp.Or(n, "none"), cmp.Or(o, "none"))
	}
	c.rest("x-resend", was, is, "by", "gone")
}

// check compares what a form learns before it sends the call. That the check
// itself went or came is a call that did.
func (c *check) check(was, is map[string]any) {
	if was == nil || is == nil {
		return
	}
	each(set(list(was, "warns")), set(list(is, "warns")),
		func(k string) { c.second("the call's check no longer warns with %s", k) },
		func(k string) { c.second("the call's check can also warn with %s", k) },
		func(string) {})
	c.rest("x-check", was, is, "warns")
}

func (c *check) reasons(was, is map[string]any) {
	codes, still := codesOf(members(was, "responses")), codesOf(members(is, "responses"))
	old, now := members(was, "x-reasons"), members(is, "x-reasons")
	each(old, now,
		func(k string) {
			if _, has := still[k]; has {
				c.first("the refusal %s no longer names its reasons", k)
			}
		},
		func(k string) {
			if _, had := codes[k]; had {
				c.second("the refusal %s names its reasons", k)
			}
		},
		func(k string) {
			o, n := members(old, k), members(now, k)
			c.words("the reasons of the refusal "+k, list(o, "listed"), list(n, "listed"), o["open"] == true, n["open"] == true, true)
		})
}

// words compares two lists of words. An answer's list with a new word stops
// a program that reads it, unless the list was open; a request's list with
// one takes more.
func (c *check) words(what string, was, is []any, wasOpen, isOpen, answer bool) {
	if answer && isOpen && !wasOpen {
		c.first("%s can now hold a word nobody listed", what)
	}
	gone, added := c.first, c.second
	if answer {
		gone, added = c.second, c.first
		if wasOpen {
			added = c.second
		}
	}
	each(set(was), set(is),
		func(k string) { gone("%s no longer hold %s", what, k) },
		func(k string) { added("%s now hold %s", what, k) },
		func(string) {})
}

// number is v, a document's number, exactly, or nil for any other value.
func number(v any) *big.Rat {
	n, ok := v.(json.Number)
	if !ok {
		return nil
	}
	x, ok := new(big.Rat).SetString(n.String())
	if !ok {
		return nil
	}
	return x
}

func isError(status string) bool { return status >= "400" }

func (c *check) responses(was, is map[string]any) {
	for _, status := range bothKeys(was, is) {
		old, now := members(was, status), members(is, status)
		switch {
		case isError(status):
			// Its codes decide, below.
			if old != nil && now != nil {
				c.rest("the refusal "+status, old, now, "description", "content", kwErrorCodes, kwFindingCodes, "headers")
			}
		case now == nil:
			c.second("the call no longer answers %s", status)
		case old == nil:
			c.first("the call now also answers %s", status)
		default:
			c.answer(status, old, now)
		}
	}
	c.codes(was, is)
	each(findingsOf(was), findingsOf(is),
		func(k string) { c.second("the call no longer finds %s", k) },
		func(k string) { c.second("the call can also find %s", k) },
		func(string) {})
}

// findingsOf is every code of the findings in an operation's responses.
func findingsOf(responses map[string]any) map[string]any {
	out := map[string]any{}
	for status := range responses {
		maps.Copy(out, set(list(members(responses, status), kwFindingCodes)))
	}
	return out
}

func (c *check) answer(status string, was, is map[string]any) {
	what := "the answer"
	c.rest(what+" "+status, was, is, "description", "content", "headers", kwFindingCodes)
	old, now := members(was, "headers"), members(is, "headers")
	each(old, now,
		func(k string) { c.first("%s no longer has the header %s", what, k) },
		func(k string) { c.second("%s has the header %s", what, k) },
		func(k string) { c.rest("the header "+k, members(old, k), members(now, k), "description") })
	old, now = members(was, "content"), members(is, "content")
	each(old, now,
		func(k string) {
			if len(now) == 0 {
				c.first("%s no longer has a body", what)
				return
			}
			c.second("%s is no longer %s", what, k)
		},
		func(k string) { c.first("%s can now be %s", what, k) },
		func(k string) {
			o, n := members(old, k), members(now, k)
			c.schema(what, o["schema"], n["schema"], true)
			c.events(members(o, "x-events"), members(n, "x-events"))
			c.rest(what+" as "+k, o, n, "schema", "x-events", "example", "examples")
		})
}

func (c *check) events(was, is map[string]any) {
	each(was, is,
		func(k string) { c.first("the event %s is gone", k) },
		func(k string) { c.second("the event %s is new", k) },
		func(k string) { c.schema("the event "+k, was[k], is[k], true) })
}

// refusal is one error code of an operation at its status, with the body it
// answers in as a schema that names no code.
type refusal struct {
	entry, body map[string]any
}

// codesOf is every error code of an operation's responses.
func codesOf(responses map[string]any) map[string]any {
	out := map[string]any{}
	for status := range responses {
		for code := range set(list(members(responses, status), kwErrorCodes)) {
			out[code] = status
		}
	}
	return out
}

func refusalOf(doc, responses map[string]any, code, status string) refusal {
	r := members(responses, status)
	out := refusal{entry: members(members(doc, kwErrorCodes), code)}
	for _, media := range members(r, "content") {
		m, _ := media.(map[string]any)
		s := members(m, "schema")
		narrowed := members(s, "properties")
		if mapped := members(members(s, "discriminator"), "mapping")[code]; mapped != nil {
			s = map[string]any{kwRef: mapped}
		}
		s, _ = resolve(doc, s)
		out.body = maps.Clone(s)
		if props := maps.Clone(members(s, "properties")); props != nil {
			maps.Copy(props, narrowed)
			delete(props, "code")
			out.body["properties"] = props
		}
	}
	return out
}

// codes compares an operation's error codes: one that went while another
// came answers in its place.
func (c *check) codes(was, is map[string]any) {
	old, now := codesOf(was), codesOf(is)
	var gone, added []string
	each(old, now,
		func(k string) { gone = append(gone, k) },
		func(k string) { added = append(added, k) },
		func(k string) {
			before, _ := old[k].(string)
			after, _ := now[k].(string)
			o, n := refusalOf(c.was, was, k, before), refusalOf(c.is, is, k, after)
			what := "the refusal " + k
			if before != after {
				c.first("%s answers %s, before %s", what, after, before)
			}
			c.rest(what, o.entry, n.entry, "status", "remediation", "adapter")
			c.schema(what, o.body, n.body, true)
		})
	switch {
	case len(gone) > 0 && len(added) > 0:
		c.first("the call answers %s in place of %s", strings.Join(added, ", "), strings.Join(gone, ", "))
	case len(added) > 0:
		c.second("the call can also be refused with %s", strings.Join(added, ", "))
	case len(gone) > 0:
		c.second("the call is no longer refused with %s", strings.Join(gone, ", "))
	}
}
