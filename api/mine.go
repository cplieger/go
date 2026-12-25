package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
)

// describing is what the calls that hand out the description take.
type describing struct {
	Mine bool `query:"mine,optional"` // Only the calls your permissions open, which is much shorter.
}

// mayUse are the permissions the caller of ctx holds. One that asks for
// something more first, such as a new sign-in, counts.
func (a *API) mayUse(ctx context.Context) (map[string]bool, error) {
	may, x := map[string]bool{SignedIn: true}, exchangeOf(ctx)
	for _, p := range a.Permissions {
		_, err := a.guard(ctx)(bodiless(ctx, x.r), p.Name)
		var no *Error
		if err != nil && (!errors.As(err, &no) || no.Code.Status != http.StatusForbidden) {
			return nil, err
		}
		may[p.Name] = err == nil || no.Code.Name != PermissionNeeded.Name
	}
	return may, nil
}

// useful reports that op is worth reading for whoever holds may. What is open
// to everybody is left out, and so is a call that shows only what one of its
// further permissions opens, when none of them is held.
func useful(op m, may map[string]bool) bool {
	needs, _ := op["x-permission"].(string)
	more := texts(op["x-may-need"])
	return may[needs] && (needs != SignedIn || len(more) == 0 || slices.ContainsFunc(more, func(p string) bool { return may[p] }))
}

// mine cuts description down to the calls that open for may, and to the
// types, permissions and refusals they name.
func mine(description []byte, may map[string]bool) ([]byte, error) {
	var doc m
	if err := json.Unmarshal(description, &doc); err != nil {
		return nil, err
	}
	named, types, codes := map[string]bool{}, map[string]bool{errorType: true}, set(doc["x-common-codes"])
	paths, schemas := within(doc, "paths"), within(doc, "components", "schemas")
	for at, op := range operations(doc) {
		method, path, _ := strings.Cut(at, " ")
		if !useful(op, may) {
			calls := within(paths, path)
			delete(calls, strings.ToLower(method))
			if len(calls) == 0 {
				delete(paths, path)
			}
			continue
		}
		for _, p := range texts(op["x-may-need"]) {
			named[p] = true
		}
		for _, k := range texts(op["x-codes"]) {
			codes[k] = true
		}
		typesIn(op, schemas, types)
	}
	typesIn(schemas[errorType], schemas, types)
	keep(schemas, types)
	perms := within(doc, "x-permissions")
	for name := range perms {
		if !may[name] && !named[name] {
			delete(perms, name)
		}
	}
	table, _ := doc["x-codes"].([]any)
	doc["x-codes"] = slices.DeleteFunc(table, func(k any) bool { name, _ := within(k)["code"].(string); return !codes[name] })
	doc["x-mine"] = true
	return json.Marshal(doc)
}

func keep(all m, those map[string]bool) {
	for name := range all {
		if !those[name] {
			delete(all, name)
		}
	}
}

// typesIn notes the types v names, and those they name.
func typesIn(v any, schemas m, found map[string]bool) {
	switch v := v.(type) {
	case []any:
		for _, e := range v {
			typesIn(e, schemas, found)
		}
	case m:
		if to, ok := v["$ref"].(string); ok {
			name, isType := strings.CutPrefix(to, "#/components/schemas/")
			if isType && !found[name] {
				found[name] = true
				typesIn(schemas[name], schemas, found)
			}
		}
		for _, e := range v {
			typesIn(e, schemas, found)
		}
	}
}
