package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// Difference says what a new description means for clients of the old one.
type Difference struct {
	Breaks []string // a client built for the old one can fail
	Adds   []string // something new, no client fails
}

// Version is what the new release must be called, after old.
func (c Difference) Version(old string) (string, error) {
	x, y, ok := parseVersion(old)
	if !ok {
		return "", fmt.Errorf("version %q is not main.minor", old)
	}
	switch {
	case len(c.Breaks) > 0:
		return fmt.Sprintf("%d.0", x+1), nil
	case len(c.Adds) > 0:
		return fmt.Sprintf("%d.%d", x, y+1), nil
	}
	return old, nil
}

// Compare reads two descriptions. Texts never count.
func Compare(before, after []byte) (Difference, error) {
	var c comparer
	if err := json.Unmarshal(before, &c.old); err != nil {
		return c.Difference, fmt.Errorf("the old description: %w", err)
	}
	if err := json.Unmarshal(after, &c.new); err != nil {
		return c.Difference, fmt.Errorf("the new description: %w", err)
	}
	was, is := operations(c.old), operations(c.new)
	for _, name := range slices.Sorted(maps.Keys(was)) {
		if is[name] == nil {
			c.breaks("%s is gone", name)
			continue
		}
		c.call(name, was[name], is[name])
	}
	for _, name := range slices.Sorted(maps.Keys(is)) {
		if was[name] == nil {
			c.adds("%s is new", name)
		}
	}
	c.permissions()
	c.statuses()
	return c.Difference, nil
}

// permissions reports a permission that fewer callers can use now.
func (c *comparer) permissions() {
	was, _ := c.old["x-permissions"].(m)
	is, _ := c.new["x-permissions"].(m)
	for _, name := range slices.Sorted(maps.Keys(was)) {
		o, _ := was[name].(m)
		n, ok := is[name].(m)
		for _, mark := range []string{"grave", "fresh", "people_only"} {
			switch {
			case !ok: // the calls that named it say so
			case o[mark] != true && n[mark] == true:
				c.breaks("permission %s is %s now", name, mark)
			case o[mark] == true && n[mark] != true:
				c.adds("permission %s is no longer %s", name, mark)
			}
		}
	}
}

// statuses reports a code whose status changed: a client that does not know
// the code goes by it.
func (c *comparer) statuses() {
	status := func(doc m) map[string]any {
		out := map[string]any{}
		list, _ := doc["x-codes"].([]any)
		for _, k := range list {
			if k, ok := k.(m); ok {
				out[fmt.Sprint(k["code"])] = k["status"]
			}
		}
		return out
	}
	was, is := status(c.old), status(c.new)
	for _, name := range slices.Sorted(maps.Keys(is)) {
		if was[name] == nil {
			c.adds("code %s is new", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(was)) {
		if is[name] != nil && is[name] != was[name] {
			c.breaks("code %s has status %v, was %v", name, is[name], was[name])
		}
	}
}

type comparer struct {
	Difference
	old, new m
	seen     map[string]bool
}

func (c *comparer) breaks(format string, args ...any) {
	c.Breaks = append(c.Breaks, fmt.Sprintf(format, args...))
}

func (c *comparer) adds(format string, args ...any) {
	c.Adds = append(c.Adds, fmt.Sprintf(format, args...))
}

// operations are the calls by address and method, which is what a client uses.
func operations(doc m) map[string]m {
	out := map[string]m{}
	paths, _ := doc["paths"].(m)
	for path, p := range paths {
		for method, op := range p.(m) {
			if o, ok := op.(m); ok {
				out[strings.ToUpper(method)+" "+path] = o
			}
		}
	}
	return out
}

func (c *comparer) call(at string, was, is m) {
	c.seen = map[string]bool{}
	if was["operationId"] != is["operationId"] {
		c.breaks("%s: its name changed from %v to %v", at, was["operationId"], is["operationId"])
	}
	if was["x-permission"] != is["x-permission"] {
		if is["x-permission"] == Public {
			c.adds("%s: it is public now", at)
		} else {
			c.breaks("%s: it needs %v instead of %v", at, is["x-permission"], was["x-permission"])
		}
	}
	for p := range set(is["x-may-need"]) {
		if !set(was["x-may-need"])[p] {
			c.breaks("%s: it can need %s in addition", at, p)
		}
	}
	if a, b := was["x-max-bytes"], is["x-max-bytes"]; a != b {
		c.limit(at+": body", "maxBytes", a, b, true)
	}
	a, _ := was["x-hold-ms"].(float64)
	b, _ := is["x-hold-ms"].(float64)
	switch { // a client gives up after the time it knows
	case b > a:
		c.breaks("%s: it can wait %s ms, was %s", at, number(b), number(a))
	case b < a:
		c.adds("%s: it waits %s ms at most, was %s", at, number(b), number(a))
	}
	oldParams, newParams := params(was), params(is)
	for _, n := range slices.Sorted(maps.Keys(oldParams)) {
		if newParams[n] == nil {
			c.breaks("%s: %s is no longer taken", at, n)
			continue
		}
		if oldParams[n]["required"] != true && newParams[n]["required"] == true {
			c.breaks("%s: %s must be sent now", at, n)
		}
		c.schema(at+": "+n, oldParams[n]["schema"], newParams[n]["schema"], true)
	}
	for _, n := range slices.Sorted(maps.Keys(newParams)) {
		if oldParams[n] == nil {
			c.addition(newParams[n]["required"] == true, "%s: %s", at, n)
		}
	}
	switch had, has := was["requestBody"] != nil, is["requestBody"] != nil; {
	case !had && has:
		c.breaks("%s: it needs a body now", at)
	case had && !has:
		c.breaks("%s: it takes no body any more", at)
	case had:
		c.schema(at+": body", content(was["requestBody"]), content(is["requestBody"]), true)
	}
	c.media(at+": body", was["requestBody"], is["requestBody"], true)
	c.answers(at, was, is)
	known := set(was["x-codes"])
	maps.Copy(known, set(c.old["x-common-codes"]))
	for _, code := range slices.Sorted(maps.Keys(set(is["x-codes"]))) {
		if !known[code] {
			c.adds("%s: it can answer %s", at, code)
		}
	}
}

func (c *comparer) answers(at string, was, is m) {
	oldR, _ := was["responses"].(m)
	newR, _ := is["responses"].(m)
	for _, status := range slices.Sorted(maps.Keys(oldR)) {
		if status == "default" {
			continue
		}
		if newR[status] == nil {
			c.breaks("%s: it no longer answers %s", at, status)
			continue
		}
		c.media(at+": answer", oldR[status], newR[status], false)
		for _, h := range slices.Sorted(maps.Keys(headers(oldR[status]))) {
			if headers(newR[status])[h] == nil {
				c.breaks("%s: the answer lost its header %s", at, h)
			}
		}
		o, n := content(oldR[status]), content(newR[status])
		if o != nil && n == nil {
			c.breaks("%s: the answer %s lost its content", at, status)
		} else if o != nil {
			c.schema(at+": answer", o, n, false)
		}
	}
}

// media compares the types of content a body or an answer can have.
func (c *comparer) media(at string, was, is any, sent bool) {
	o, n := contents(was), contents(is)
	if len(o) == 0 || len(n) == 0 || n["*/*"] != nil && sent {
		return // said by the caller, or anything is taken now
	}
	for _, t := range slices.Sorted(maps.Keys(o)) {
		if n[t] == nil {
			c.breaks("%s: no longer %s", at, t)
		}
	}
	for _, t := range slices.Sorted(maps.Keys(n)) {
		if o[t] == nil {
			c.adds("%s: also %s", at, t)
		}
	}
}

func contents(part any) m {
	p, _ := part.(m)
	all, _ := p["content"].(m)
	return all
}

func headers(answer any) m {
	p, _ := answer.(m)
	all, _ := p["headers"].(m)
	return all
}

func (c *comparer) addition(needed bool, format string, args ...any) {
	if needed {
		c.breaks(format+" must be sent now", args...)
	} else {
		c.adds(format+" is new", args...)
	}
}

func params(op m) map[string]m {
	out := map[string]m{}
	list, _ := op["parameters"].([]any)
	for _, p := range list {
		if p, ok := p.(m); ok {
			out[fmt.Sprint(p["in"], " ", p["name"])] = p
		}
	}
	return out
}

func content(part any) any {
	all := contents(part)
	for _, media := range slices.Sorted(maps.Keys(all)) {
		if c, ok := all[media].(m); ok {
			return c["schema"]
		}
	}
	return nil
}

func set(list any) map[string]bool {
	out := map[string]bool{}
	l, _ := list.([]any)
	for _, v := range l {
		out[fmt.Sprint(v)] = true
	}
	return out
}

// schema compares one value. What a client sends may only get wider, what it
// receives only narrower or longer by new fields.
func (c *comparer) schema(at string, was, is any, sent bool) {
	o, oNull, oRef := resolve(c.old, was)
	n, nNull, nRef := resolve(c.new, is)
	if oNull != nNull {
		c.wider(at, "null", nNull, sent)
	}
	if key := oRef + "|" + nRef; oRef != "" {
		if c.seen[key+fmt.Sprint(sent)] {
			return
		}
		c.seen[key+fmt.Sprint(sent)] = true
	}
	if !reflect.DeepEqual(o["type"], n["type"]) || o["format"] != n["format"] {
		c.breaks("%s: it was %v and is %v", at, o["type"], n["type"])
		return
	}
	if oldSet, newSet := set(o["enum"]), set(n["enum"]); len(oldSet)+len(newSet) > 0 {
		for v := range oldSet {
			if !newSet[v] && sent {
				c.breaks("%s: %s is no longer allowed", at, v)
			}
		}
		for v := range newSet {
			if !oldSet[v] {
				c.adds("%s: %s is new", at, v)
			}
		}
	}
	for _, limit := range []string{"minimum", "minLength", "minItems", "minProperties", "maximum", "maxLength", "maxItems", "maxProperties"} {
		c.limit(at, limit, o[limit], n[limit], sent)
	}
	if o["items"] != nil && n["items"] != nil {
		c.schema(at+"[]", o["items"], n["items"], sent)
	}
	if o["additionalProperties"] != nil && n["additionalProperties"] != nil {
		c.schema(at+"{}", o["additionalProperties"], n["additionalProperties"], sent)
	}
	c.properties(at, o, n, sent)
}

func (c *comparer) properties(at string, o, n m, sent bool) {
	oldP, _ := o["properties"].(m)
	newP, _ := n["properties"].(m)
	oldNeed, newNeed := set(o["required"]), set(n["required"])
	for _, f := range slices.Sorted(maps.Keys(oldP)) {
		switch {
		case newP[f] == nil:
			c.breaks("%s: field %s is gone", at, f)
			continue
		case sent && !oldNeed[f] && newNeed[f]:
			c.breaks("%s: field %s must be sent now", at, f)
		case !sent && oldNeed[f] && !newNeed[f]:
			c.breaks("%s: field %s can be missing now", at, f)
		}
		c.schema(at+"."+f, oldP[f], newP[f], sent)
	}
	for _, f := range slices.Sorted(maps.Keys(newP)) {
		if oldP[f] == nil {
			c.addition(sent && newNeed[f], "%s: field %s", at, f)
		}
	}
}

// wider reports a value that is newly possible, or no longer.
func (c *comparer) wider(at, what string, possible, sent bool) {
	if possible == sent {
		c.adds("%s: %s", at, map[bool]string{true: what + " is allowed now", false: "never " + what + " now"}[possible])
	} else {
		c.breaks("%s: %s", at, map[bool]string{true: "it can be " + what + " now", false: what + " is no longer allowed"}[possible])
	}
}

func (c *comparer) limit(at, name string, was, is any, sent bool) {
	if was == is {
		return
	}
	a, hadOne := was.(float64)
	b, hasOne := is.(float64)
	narrower := !hadOne || hasOne && (strings.HasPrefix(name, "min") && b > a || strings.HasPrefix(name, "max") && b < a)
	switch {
	case narrower && sent:
		c.breaks("%s: %s is %v, was %v", at, name, is, was)
	default:
		c.adds("%s: %s is %v, was %v", at, name, is, was)
	}
}

// resolve follows a reference and takes "or null" apart.
func resolve(doc m, s any) (schema m, null bool, ref string) {
	out, _ := s.(m)
	if any, ok := out["anyOf"].([]any); ok && len(any) == 2 {
		in, _, ref := resolve(doc, any[0])
		return in, true, ref
	}
	if r, ok := out["$ref"].(string); ok {
		name := strings.TrimPrefix(r, "#/components/schemas/")
		parts, _ := doc["components"].(m)
		all, _ := parts["schemas"].(m)
		out, _ = all[name].(m)
		return out, false, name
	}
	if t, ok := out["type"].([]any); ok && len(t) == 2 {
		c := maps.Clone(out)
		c["type"] = t[0]
		return c, true, ""
	}
	return out, false, ""
}
