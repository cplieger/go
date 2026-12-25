package api

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// describing are the calls that hand out the description, for programs and
// for people. An agent needs the address of the app and a key, nothing else.
func (a *API) describing() []Call {
	needs := SignedIn
	if a.Guard == nil {
		needs = Public // then every call is
	}
	give := func(what *[]byte) Handler {
		return Do(func(context.Context, struct{}) (File, error) {
			return File{Content: bytes.NewReader(*what), Tag: fmt.Sprintf("%x", sha256.Sum256(*what))[:16]}, nil
		})
	}
	links := []byte(`{"linkset":[{"anchor":"/api","service-desc":[{"href":"/api/openapi.json","type":"application/json"}],"service-doc":[{"href":"/api/reference","type":"text/plain"}]}]}`)
	return []Call{
		{
			Name: "api.describe", Method: http.MethodGet, Path: "/api/openapi.json", Needs: needs, Types: []string{mediaJSON},
			About: "This description as OpenAPI 3.1.", Handle: give(&a.description),
		},
		{
			Name: "api.reference", Method: http.MethodGet, Path: "/api/reference", Needs: needs, Types: []string{"text/plain; charset=utf-8"},
			About: "The same as text to read, about half as long.", Handle: give(&a.reference),
		},
		{
			Name: "api.catalog", Method: http.MethodGet, Path: Catalog, Needs: Public, Types: []string{"application/linkset+json"},
			About: "Where both are, at the address RFC 9727 names.", Handle: give(&links),
		},
	}
}

// Catalog is the one address of the calls outside /api/.
const Catalog = "/.well-known/api-catalog"

// guide opens the description: what holds for every call.
const guide = `Send your key as "Authorization: Bearer <key>", over https. From the home network an ordinary key also passes unencrypted, where the app's owner has not closed that; a grave permission never does.

- Every refusal has one form, Error. Its code decides; x-codes says what each means, and an unknown one goes by its status. After a 4xx nothing was done. After a 5xx or no answer, look before you repeat.
- x-permission is what a call needs, x-may-need what it needs only for some requests. permission_needed names in detail.permission what to ask the owner of your key for.
- A call lists in x-codes only the refusals of its own. Those of x-common-codes can come from every call.
- fields names every faulty part at once, by its path; x-field-codes says what is wrong with it.
- x-shows: the answer is old once changes.watch tells of one of these kinds. x-hold-ms: the call answers only when there is something, and after so long in any case.
- Every answer carries the version of these calls as Api-Version. Send the one you were made for in the same header, and a server that no longer fits says other_version.
- Every answer names its caller as Api-Caller. Whoever sends that back is refused with other_caller once somebody else is signed in; a page does, a key need not.
- Times are RFC 3339, in UTC. In answers new fields and new words may come at any time; in a request a field nobody knows is refused.`

// FieldCodes says what is wrong with a part of a request.
var FieldCodes = map[string]string{
	"missing": "It must be sent.", "unknown": "No such part is taken here.", "repeated": "It was sent more than once.", "malformed": "It cannot be read.",
	"null": "It must not be null.", "not_string": "Send a string.", "not_integer": "Send a whole number.", "not_number": "Send a number.", "not_boolean": "Send true or false.",
	"not_time": "Send a time as 2006-01-02T15:04:05Z.", "not_object": "Send an object.", "not_array": "Send a list.", "not_allowed": "Send one of allowed.",
	"out_of_range": "It, its length or its count must lie from min to max.", "no_body_taken": "Send no body.", "text_after_json": "Send one JSON value and nothing behind it.",
	"other_type": "The content is not what its Content-Type says.",
}

// Reference writes the description as text for people, and for agents that
// count what they read. An app can keep it beside its code.
func Reference(description []byte) ([]byte, error) {
	var t reference
	if err := json.Unmarshal(description, &t.doc); err != nil {
		return nil, fmt.Errorf("the description: %w", err)
	}
	info := within(t.doc, "info")
	t.line("# %v, version %v of its calls\n\n%v\n\n## Permissions\n", info["title"], info["version"], info["description"])
	t.permissions()
	t.line("\n## Calls")
	calls := operations(t.doc)
	t.shared = sharedCodes(calls)
	for _, at := range slices.SortedFunc(maps.Keys(calls), func(x, y string) int {
		return cmp.Or(cmp.Compare(fmt.Sprint(calls[x]["operationId"]), fmt.Sprint(calls[y]["operationId"])), cmp.Compare(x, y))
	}) {
		t.call(at, calls[at])
	}
	t.line("\n## Types")
	t.types()
	t.line("\n## Refusals\n\nThese are not written at the calls. From every call: %s.", words(t.doc["x-common-codes"]))
	t.refusals()
	return t.text.Bytes(), nil
}

// reference is the text while it is written.
type reference struct {
	doc    m
	shared []codeGroup
	text   bytes.Buffer
}

func (t *reference) line(format string, args ...any) { fmt.Fprintf(&t.text, format+"\n", args...) }

func (t *reference) permissions() {
	perms := within(t.doc, "x-permissions")
	for _, name := range sorted(perms) {
		p := within(perms, name)
		fmt.Fprintf(&t.text, "- `%s`: %v", name, p["about"])
		for _, mark := range marks {
			if p[mark[0]] == true {
				fmt.Fprintf(&t.text, " (%s)", mark[1])
			}
		}
		t.line("")
	}
}

func (t *reference) call(at string, op m) {
	needs := fmt.Sprint("needs ", op["x-permission"])
	switch op["x-permission"] {
	case Public:
		needs = "is open to everybody"
	case SignedIn:
		needs = "needs any key or sign-in"
	}
	t.line("\n### %v\n\n`%s` %s. %v", op["operationId"], at, needs, op["description"])
	if more := words(op["x-may-need"]); more != "" {
		t.line("Some requests need %s too.", more)
	}
	t.line("")
	taken := params(op)
	for _, name := range sorted(taken) {
		t.line("- %s: %s", name, partText(taken[name]["schema"], taken[name]["required"], taken[name]["description"]))
	}
	if body := within(op, "requestBody"); body != nil {
		t.line("- body: %s, up to %s bytes", contentText(body), number(op["x-max-bytes"]))
	}
	answers := goodAnswers(op)
	for _, status := range sorted(answers) {
		if a := within(answers, status); a != nil {
			t.line("- answers %s: %s", status, contentText(a))
		}
	}
	own := slices.DeleteFunc(texts(op["x-codes"]), func(k string) bool {
		return slices.ContainsFunc(t.shared, func(g codeGroup) bool { return g.of(at, op) && slices.Contains(g.codes, k) })
	})
	if len(own) > 0 {
		t.line("- refuses with: %s", strings.Join(own, ", "))
	}
	if list := words(op["x-shows"]); list != "" {
		t.line("- old after a change of: %s", list)
	}
	if op["x-any-query"] == true {
		t.line("- takes any query")
	}
	if ms, ok := op["x-hold-ms"].(float64); ok {
		t.line("- waits up to %s s", number(ms/1000))
	}
}

func (t *reference) types() {
	types := within(t.doc, "components", "schemas")
	for _, name := range sorted(types) {
		s := within(types, name)
		t.line("\n### %s\n", name)
		if about := strings.TrimPrefix(after(s["description"]), ". "); about != "" {
			t.line("%s\n", about)
		}
		if list := words(s["enum"]); list != "" {
			t.line("One of %s.", list)
		}
		fields, must := within(s, "properties"), set(s["required"])
		for _, f := range sorted(fields) {
			t.line("- %s: %s", f, partText(fields[f], must[f], within(fields, f)["description"]))
		}
	}
}

func (t *reference) refusals() {
	for _, g := range t.shared {
		if len(g.codes) > 0 {
			t.line("From every call that %s: %s.", g.name, strings.Join(g.codes, ", "))
		}
	}
	t.line("")
	codes, _ := t.doc["x-codes"].([]any)
	for _, k := range codes {
		k := within(k)
		t.line("- `%v` (%v): %v", k["code"], k["status"], k["about"])
	}
	t.line("\nWhat is wrong with a field:\n")
	faults := within(t.doc, "x-field-codes")
	for _, name := range sorted(faults) {
		t.line("- `%s`: %v", name, faults[name])
	}
}

// codeGroup are calls that have refusals in common, which stand once.
type codeGroup struct {
	name  string
	of    func(at string, op m) bool
	codes []string
}

func sharedCodes(calls map[string]m) []codeGroup {
	groups := []codeGroup{
		{name: "needs a key or sign-in", of: func(_ string, op m) bool { return op["x-permission"] != Public }},
		{name: "needs a permission", of: func(_ string, op m) bool { return op["x-permission"] != Public && op["x-permission"] != SignedIn }},
		{name: "is no GET", of: func(at string, _ m) bool { return !strings.HasPrefix(at, "GET ") }},
		{name: "takes a body", of: func(_ string, op m) bool { return op["requestBody"] != nil }},
	}
	for i := range groups {
		g := &groups[i]
		var all map[string]bool
		for at, op := range calls {
			if !g.of(at, op) {
				continue
			}
			codes := set(op["x-codes"])
			if all == nil {
				all = codes
			}
			maps.DeleteFunc(all, func(k string, _ bool) bool { return !codes[k] })
		}
		for _, k := range sorted(all) {
			if !slices.ContainsFunc(groups[:i], func(o codeGroup) bool { return slices.Contains(o.codes, k) }) {
				g.codes = append(g.codes, k)
			}
		}
	}
	return groups
}

// number writes a JSON number without an exponent.
func number(v any) string { n, _ := v.(float64); return strconv.FormatFloat(n, 'f', -1, 64) }

func words(list any) string { return strings.Join(texts(list), ", ") }

func texts(list any) []string {
	l, _ := list.([]any)
	return each(l, func(v any) string { return fmt.Sprint(v) })
}

// partText says what a parameter or a field takes.
func partText(schema, required, about any) string {
	left := ""
	if required != true {
		left = " (may be left out)"
	}
	return typeText(schema) + left + after(about)
}

func after(text any) string {
	if s, _ := text.(string); s != "" {
		return ". " + strings.Join(strings.Fields(s), " ")
	}
	return ""
}

func contentText(part m) string {
	out := []string{}
	all := within(part, "content")
	for _, media := range sorted(all) {
		c := within(all, media)
		if c["schema"] == nil {
			out = append(out, media)
			continue
		}
		text := typeText(c["schema"])
		if media != mediaJSON {
			text += " as " + media
		}
		out = append(out, text)
	}
	text := strings.Join(out, " or ")
	if h := sorted(within(part, "headers")); len(h) > 0 {
		text = strings.TrimSpace(text + " with " + strings.Join(h, ", "))
	}
	if about, _ := part["description"].(string); about != "Done." || text == "" {
		text = strings.TrimPrefix(text+after(about), ". ")
	}
	return text
}

// typeText says a schema in a few words.
func typeText(schema any) string {
	s, _ := schema.(m)
	if ref, ok := s["$ref"].(string); ok {
		return ref[strings.LastIndex(ref, "/")+1:]
	}
	if either, ok := s["anyOf"].([]any); ok && len(either) == 2 {
		return typeText(either[0]) + " or null"
	}
	kind := s["type"]
	null := ""
	if both, ok := kind.([]any); ok {
		kind, null = both[0], " or null"
	}
	text := fmt.Sprint(kind)
	switch {
	case kind == nil:
		return "anything"
	case s["items"] != nil:
		text = "list of " + typeText(s["items"])
	case s["properties"] != nil:
		fields := within(s, "properties")
		parts := each(sorted(fields), func(f string) string { return f + ": " + typeText(fields[f]) })
		text = "{" + strings.Join(parts, "; ") + "}"
	case s["additionalProperties"] != nil:
		text = "map of " + typeText(s["additionalProperties"])
	case s["format"] != nil:
		text = fmt.Sprintf("%v (%v)", kind, s["format"])
	}
	return text + limitText(s, kindNumber, "") + limitText(s, kindString, " characters") + limitText(s, kindArray, " entries") + limitText(s, kindMap, " entries") + null
}

// limitText says from where to where a value of this kind may go in s.
func limitText(s m, kind, unit string) string {
	least, most := limitWords(kind)
	low, high := s[least], s[most]
	if high == float64(maxSafe) { // every whole number JSON carries safely
		high = nil
	}
	if low == float64(-maxSafe) {
		low = nil
	}
	switch {
	case low != nil && high != nil:
		return fmt.Sprintf(", %s to %s%s", number(low), number(high), unit)
	case low != nil:
		return fmt.Sprintf(", from %s%s", number(low), unit)
	case high != nil:
		return fmt.Sprintf(", up to %s%s", number(high), unit)
	}
	return ""
}
