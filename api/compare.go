package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"strconv"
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
	for _, name := range sorted(was) {
		if is[name] == nil {
			c.breaks("%s is gone", name)
			continue
		}
		c.call(name, was[name], is[name])
	}
	for _, name := range sorted(is) {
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
	was, is := within(c.old, "x-permissions"), within(c.new, "x-permissions")
	for _, name := range sorted(was) {
		o, n := within(was, name), within(is, name)
		for _, mark := range marks {
			switch {
			case n == nil: // the calls that named it say so
			case o[mark[0]] != true && n[mark[0]] == true:
				c.breaks("permission %s is %s now", name, mark[0])
			case o[mark[0]] == true && n[mark[0]] != true:
				c.adds("permission %s is no longer %s", name, mark[0])
			}
		}
	}
}

// marks are what sets a permission apart: the word of the description, and
// what it says to people.
var marks = [][2]string{{"grave", "a key holds it only when it was named for it"}, {"fresh", "a person signs in again for it"}, {"people_only", "no key can hold it"}}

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
	for _, name := range sorted(is) {
		if was[name] == nil {
			c.adds("code %s is new", name)
		}
	}
	for _, name := range sorted(was) {
		if is[name] != nil && is[name] != was[name] {
			c.breaks("code %s has status %v, was %v", name, is[name], was[name])
		}
	}
}

// operations are the calls by address and method, which is what a client uses.
func operations(doc m) map[string]m {
	out := map[string]m{}
	for path, p := range within(doc, "paths") {
		methods, _ := p.(m)
		for method, op := range methods {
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
	c.needs(at, was, is)
	if a, b := was["x-max-bytes"], is["x-max-bytes"]; a != b {
		c.limit(at+": body", "maxBytes", a, b, true)
	}
	if was["x-any-query"] == true && is["x-any-query"] != true {
		c.breaks("%s: it no longer takes any query", at)
	}
	a, _ := was["x-hold-ms"].(float64)
	b, _ := is["x-hold-ms"].(float64)
	switch { // a client gives up after the time it knows
	case b > a:
		c.breaks("%s: it can wait %s ms, was %s", at, number(b), number(a))
	case b < a:
		c.adds("%s: it waits %s ms at most, was %s", at, number(b), number(a))
	}
	c.params(at, params(was), params(is))
	c.body(at, was["requestBody"], is["requestBody"])
	c.answers(at, goodAnswers(was), goodAnswers(is))
	known := set(was["x-codes"])
	maps.Copy(known, set(c.old["x-common-codes"]))
	for _, code := range sorted(set(is["x-codes"])) {
		if !known[code] {
			c.adds("%s: it can answer %s", at, code)
		}
	}
}

func (c *comparer) needs(at string, was, is m) {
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
}

func (c *comparer) params(at string, was, is map[string]m) {
	for _, n := range sorted(was) {
		if is[n] == nil {
			c.breaks("%s: %s is no longer taken", at, n)
			continue
		}
		if was[n]["required"] != true && is[n]["required"] == true {
			c.breaks("%s: %s must be sent now", at, n)
		}
		c.schema(at+": "+n, was[n]["schema"], is[n]["schema"], true)
	}
	for _, n := range sorted(is) {
		if was[n] == nil {
			c.addition(is[n]["required"] == true, "%s: %s", at, n)
		}
	}
}

func (c *comparer) body(at string, was, is any) {
	switch had, has := was != nil, is != nil; {
	case !had && has:
		c.breaks("%s: it needs a body now", at)
	case had && !has:
		c.breaks("%s: it takes no body any more", at)
	case had:
		c.schema(at+": body", content(was), content(is), true)
	}
	c.media(at+": body", was, is, true)
}

// goodAnswers are the answers of a call by status, without the refusal.
func goodAnswers(op m) m {
	out := maps.Clone(within(op, "responses"))
	delete(out, "default")
	return out
}

func (c *comparer) answers(at string, was, is m) {
	for _, status := range sorted(was) {
		if is[status] == nil {
			c.breaks("%s: it no longer answers %s", at, status)
			continue
		}
		c.media(at+": answer", was[status], is[status], false)
		for _, h := range sorted(within(was[status], "headers")) {
			if within(is[status], "headers")[h] == nil {
				c.breaks("%s: the answer lost its header %s", at, h)
			}
		}
		o, n := content(was[status]), content(is[status])
		if o != nil && n == nil {
			c.breaks("%s: the answer %s lost its content", at, status)
		} else if o != nil {
			c.schema(at+": answer", o, n, false)
		}
	}
}

// media compares the types of content a body or an answer can have.
func (c *comparer) media(at string, was, is any, sent bool) {
	o, n := within(was, "content"), within(is, "content")
	if len(o) == 0 || len(n) == 0 || n["*/*"] != nil && sent {
		return // said by the caller, or anything is taken now
	}
	for _, t := range sorted(o) {
		if n[t] == nil {
			c.breaks("%s: no longer %s", at, t)
		}
	}
	for _, t := range sorted(n) {
		if o[t] == nil {
			c.adds("%s: also %s", at, t)
		}
	}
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
	all := within(part, "content")
	for _, media := range sorted(all) {
		if c, ok := all[media].(m); ok {
			return c["schema"]
		}
	}
	return nil
}

func set(list any) map[string]bool {
	out := map[string]bool{}
	for _, v := range texts(list) {
		out[v] = true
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
	if key := oRef + "|" + nRef + strconv.FormatBool(sent); oRef != "" {
		if c.seen[key] {
			return
		}
		c.seen[key] = true
	}
	if !reflect.DeepEqual(o["type"], n["type"]) || o["format"] != n["format"] {
		c.breaks("%s: it was %v and is %v", at, o["type"], n["type"])
		return
	}
	c.enum(at, set(o["enum"]), set(n["enum"]), sent)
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

func (c *comparer) enum(at string, was, is map[string]bool, sent bool) {
	if sent && len(was) == 0 && len(is) > 0 {
		c.breaks("%s: only %s are allowed now", at, strings.Join(sorted(is), ", "))
		return
	}
	if sent && len(is) == 0 && len(was) > 0 {
		c.adds("%s: any text is allowed now", at)
		return
	}
	for v := range was {
		if !is[v] && sent {
			c.breaks("%s: %s is no longer allowed", at, v)
		}
	}
	for v := range is {
		if !was[v] {
			c.adds("%s: %s is new", at, v)
		}
	}
}

func (c *comparer) properties(at string, o, n m, sent bool) {
	oldP, newP := within(o, "properties"), within(n, "properties")
	oldNeed, newNeed := set(o["required"]), set(n["required"])
	for _, f := range sorted(oldP) {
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
	for _, f := range sorted(newP) {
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
	if either, ok := out["anyOf"].([]any); ok && len(either) == 2 {
		in, _, ref := resolve(doc, either[0])
		return in, true, ref
	}
	if r, ok := out["$ref"].(string); ok {
		name := strings.TrimPrefix(r, "#/components/schemas/")
		return within(doc, "components", "schemas", name), false, name
	}
	if t, ok := out["type"].([]any); ok && len(t) == 2 {
		c := maps.Clone(out)
		c["type"] = t[0]
		return c, true, ""
	}
	return out, false, ""
}
