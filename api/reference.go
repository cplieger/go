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
			Name: "api.describe", Method: http.MethodGet, Path: "/api/openapi.json", Needs: needs, Types: []string{"application/json"},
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
const guide = `Send your key as "Authorization: Bearer <key>", over https.

- Every refusal has one form, Error. Its code decides; x-codes says what each means, and an unknown one goes by its status. After a 4xx nothing was done. After a 5xx or no answer, look before you repeat.
- x-permission is what a call needs, x-may-need what it needs only for some requests. permission_needed names in detail.permission what to ask the owner of your key for.
- A call lists in x-codes only the refusals of its own. Those of x-common-codes can come from every call.
- fields names every faulty part at once, by its path; x-field-codes says what is wrong with it.
- x-shows: the answer is old once changes.watch tells of one of these kinds. x-hold-ms: the call answers only when there is something, and after so long in any case.
- Every answer carries the version of these calls as Api-Version. Send the one you were made for in the same header, and a server that no longer fits says other_version.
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
	var doc m
	if err := json.Unmarshal(description, &doc); err != nil {
		return nil, fmt.Errorf("the description: %w", err)
	}
	info, _ := doc["info"].(m)
	parts, _ := doc["components"].(m)
	types, _ := parts["schemas"].(m)
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("# %v, version %v of its calls\n\n%v\n\n## Permissions\n", info["title"], info["version"], info["description"])
	perms, _ := doc["x-permissions"].(m)
	for _, name := range slices.Sorted(maps.Keys(perms)) {
		p, _ := perms[name].(m)
		marks := ""
		for _, mark := range [][2]string{{"grave", "a key holds it only when it was named for it"}, {"fresh", "a person signs in again for it"}, {"people_only", "no key can hold it"}} {
			if p[mark[0]] == true {
				marks += " (" + mark[1] + ")"
			}
		}
		line("- `%s`: %v%s", name, p["about"], marks)
	}
	line("\n## Calls")
	calls := operations(doc)
	shared := sharedCodes(calls)
	for _, at := range slices.SortedFunc(maps.Keys(calls), func(x, y string) int {
		return cmp.Or(cmp.Compare(fmt.Sprint(calls[x]["operationId"]), fmt.Sprint(calls[y]["operationId"])), cmp.Compare(x, y))
	}) {
		op := calls[at]
		needs := fmt.Sprint("needs ", op["x-permission"])
		switch op["x-permission"] {
		case Public:
			needs = "is open to everybody"
		case SignedIn:
			needs = "needs any key or sign-in"
		}
		line("\n### %v\n\n`%s` %s. %v", op["operationId"], at, needs, op["description"])
		if more := words(op["x-may-need"]); more != "" {
			line("Some requests need %s too.", more)
		}
		line("")
		for _, name := range slices.Sorted(maps.Keys(params(op))) {
			p := params(op)[name]
			line("- %s: %s%s%s", name, typeText(p["schema"]), left(p["required"]), after(p["description"]))
		}
		if body, ok := op["requestBody"].(m); ok {
			line("- body: %s, up to %s bytes", contentText(body), number(op["x-max-bytes"]))
		}
		answers, _ := op["responses"].(m)
		for _, status := range slices.Sorted(maps.Keys(answers)) {
			if a, ok := answers[status].(m); ok && status != "default" {
				line("- answers %s: %s", status, contentText(a))
			}
		}
		own := []any{}
		codes, _ := op["x-codes"].([]any)
		for _, k := range codes {
			if !slices.ContainsFunc(shared, func(g codeGroup) bool { return g.of(at, op) && slices.Contains(g.codes, fmt.Sprint(k)) }) {
				own = append(own, k)
			}
		}
		if len(own) > 0 {
			line("- refuses with: %s", words(own))
		}
		if list := words(op["x-shows"]); list != "" {
			line("- old after a change of: %s", list)
		}
		if ms, ok := op["x-hold-ms"].(float64); ok {
			line("- waits up to %s s", number(ms/1000))
		}
	}
	line("\n## Types")
	for _, name := range slices.Sorted(maps.Keys(types)) {
		s, _ := types[name].(m)
		line("\n### %s\n", name)
		if about := strings.TrimPrefix(after(s["description"]), ". "); about != "" {
			line("%s\n", about)
		}
		if list := words(s["enum"]); list != "" {
			line("One of %s.", list)
		}
		fields, _ := s["properties"].(m)
		must := set(s["required"])
		for _, f := range slices.Sorted(maps.Keys(fields)) {
			about, _ := fields[f].(m)
			line("- %s: %s%s%s", f, typeText(about), left(must[f]), after(about["description"]))
		}
	}
	line("\n## Refusals\n\nThese are not written at the calls. From every call: %s.", words(doc["x-common-codes"]))
	for _, g := range shared {
		if len(g.codes) > 0 {
			line("From every call that %s: %s.", g.name, strings.Join(g.codes, ", "))
		}
	}
	line("")
	codes, _ := doc["x-codes"].([]any)
	for _, k := range codes {
		k, _ := k.(m)
		line("- `%v` (%v): %v", k["code"], k["status"], k["about"])
	}
	line("\nWhat is wrong with a field:\n")
	faults, _ := doc["x-field-codes"].(m)
	for _, name := range slices.Sorted(maps.Keys(faults)) {
		line("- `%s`: %v", name, faults[name])
	}
	return []byte(b.String()), nil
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
		for _, k := range slices.Sorted(maps.Keys(all)) {
			if !slices.ContainsFunc(groups[:i], func(o codeGroup) bool { return slices.Contains(o.codes, k) }) {
				g.codes = append(g.codes, k)
			}
		}
	}
	return groups
}

// number writes a JSON number without an exponent.
func number(v any) string { n, _ := v.(float64); return strconv.FormatFloat(n, 'f', -1, 64) }

func words(list any) string {
	l, _ := list.([]any)
	out := []string{}
	for _, v := range l {
		out = append(out, fmt.Sprint(v))
	}
	return strings.Join(out, ", ")
}

func left(required any) string {
	if required == true {
		return ""
	}
	return " (may be left out)"
}

func after(text any) string {
	if s, _ := text.(string); s != "" {
		return ". " + strings.Join(strings.Fields(s), " ")
	}
	return ""
}

func contentText(part m) string {
	out := []string{}
	all := contents(part)
	for _, media := range slices.Sorted(maps.Keys(all)) {
		c, _ := all[media].(m)
		if c["schema"] == nil {
			out = append(out, media)
			continue
		}
		text := typeText(c["schema"])
		if media != "application/json" {
			text += " as " + media
		}
		out = append(out, text)
	}
	text := strings.Join(out, " or ")
	if h := slices.Sorted(maps.Keys(headers(part))); len(h) > 0 {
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
	if any, ok := s["anyOf"].([]any); ok && len(any) == 2 {
		return typeText(any[0]) + " or null"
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
		fields, _ := s["properties"].(m)
		parts := []string{}
		for _, f := range slices.Sorted(maps.Keys(fields)) {
			parts = append(parts, f+": "+typeText(fields[f]))
		}
		text = "{" + strings.Join(parts, "; ") + "}"
	case s["additionalProperties"] != nil:
		text = "map of " + typeText(s["additionalProperties"])
	case s["format"] != nil:
		text = fmt.Sprintf("%v (%v)", kind, s["format"])
	}
	for _, x := range [][3]string{{"minimum", "maximum", ""}, {"minLength", "maxLength", " characters"}, {"minItems", "maxItems", " entries"}} {
		low, high := s[x[0]], s[x[1]]
		if high == float64(1<<53-1) { // every whole number JSON carries safely
			high = nil
		}
		if low == float64(-(1<<53 - 1)) {
			low = nil
		}
		switch {
		case low != nil && high != nil:
			text += fmt.Sprintf(", %s to %s%s", number(low), number(high), x[2])
		case low != nil:
			text += fmt.Sprintf(", from %s%s", number(low), x[2])
		case high != nil:
			text += fmt.Sprintf(", up to %s%s", number(high), x[2])
		}
	}
	return text + null
}
