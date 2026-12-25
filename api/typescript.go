package api

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

//go:embed page.ts
var runtimeTS string

func (a *API) typeScript(source map[string]map[string]string) ([]byte, error) {
	t := &typescript{docs: &describer{comments: source}, named: map[string]*schema{}}
	for i := range a.Calls {
		t.call(&a.Calls[i])
	}
	var types, shapes strings.Builder
	for len(t.todo) > 0 { // writing a type can name more
		s := t.todo[0]
		t.todo = t.todo[1:]
		t.declare(&types, s)
	}
	known := map[string][]string{}
	for _, name := range sorted(t.named) {
		s := t.named[name]
		fmt.Fprintf(&shapes, "  %s: %s,\n", name, t.data(body(s)))
		if s.enum != nil {
			known[name] = s.enum
		}
	}
	words, codes, faults := t.data(known), t.data(a.allCodes()), t.data(a.FieldCodes)
	if t.docs.err != nil {
		return nil, t.docs.err
	}
	return fmt.Appendf(nil, `// Code generated from the app's list of calls. DO NOT EDIT.

%s
%s
/** Every call: what it takes, what it gives, how it can refuse. */
export interface Calls {
%s}

/** Every stream: what it takes and the messages it sends. */
export interface Streams {
%s}

/** What has an address of its own, for a picture, a link or a WebSocket. */
export interface Addresses {
%s}

export const VERSION = %s;
/** The parts of every type, for a form that builds itself. */
export const SHAPES: Readonly<Record<string, Shape>> = {
%s};
/** Each call as data: a page hides what the person may not do by needs. */
export const CALLS: Readonly<Record<keyof Calls | keyof Streams | keyof Addresses, CallFacts>> = {
%s};

/** The known words of each type; newer ones may come, so keep a plain sentence for them. */
export const WORDS = %s as const;

/** Every code a call can refuse with, and the values that come with it. */
export const CODES = %s as const;

/** What can be wrong with a field of a request. An app may add its own. */
export const FIELD_CODES = %s as const;

/** Runs one call. */
export function call<N extends keyof Calls>(name: N, input: Calls[N]["in"], options: Options = {}): Promise<Result<Calls[N]["out"], Calls[N]["codes"]>> {
  return send(CALLS[name], input as Record<string, unknown>, options, VERSION, SHAPES, CODES) as Promise<Result<Calls[N]["out"], Calls[N]["codes"]>>;
}

/** Follows a stream; call what it returns to stop. */
export function watch<N extends keyof Streams>(name: N, input: Streams[N]["in"], each: (message: Streams[N]["out"]) => void, options: WatchOptions = {}): () => void {
  return follow(CALLS[name], input as Record<string, unknown>, each as (message: unknown) => void, options, VERSION, SHAPES, CODES);
}

/** The address of a call. */
export function address<N extends keyof Addresses>(name: N, input: Addresses[N], base = ""): string {
  return locateFor(CALLS[name], input as Record<string, unknown>, base);
}
`, runtimeTS, types.String(), t.calls.String(), t.streams.String(), t.addresses.String(), quote(a.Version), shapes.String(), t.facts.String(), words, codes, faults), nil
}

// typescript gathers the page's code, call by call.
type typescript struct {
	docs  *describer // its err is also that of the code
	named map[string]*schema
	todo  []*schema

	calls, streams, addresses, facts strings.Builder
}

func (t *typescript) call(c *Call) {
	name, out := quote(c.Name), "undefined"
	switch {
	case c.kind == answerFile:
		out = "Blob"
	case c.out != nil:
		out = t.typ(c.out)
	}
	in := t.input(c)
	if c.Method == http.MethodGet {
		fmt.Fprintf(&t.addresses, "  %s: %s;\n", name, in)
	}
	to := &t.calls
	switch c.kind {
	case answerStream:
		to = &t.streams
	case answerSocket, answerRedirect, answerForm:
		to = nil // only its address is of use
	}
	if to != nil {
		comment(to, "  ", c.About+" Needs "+c.Needs+".")
		fmt.Fprintf(to, "  %s: { in: %s; out: %s; codes: %s };\n", name, in, out, oneOf(namesOf(c.codes)))
	}
	fmt.Fprintf(&t.facts, "  %s: %s,\n", name, t.data(callFacts(c)))
}

// data is v as JSON, which is TypeScript too.
func (t *typescript) data(v any) string {
	b, err := json.Marshal(v)
	t.docs.err = cmp.Or(t.docs.err, err)
	return string(b)
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

// oneOf is the type of whatever is one of the words.
func oneOf(words []string) string { return strings.Join(each(words, quote), " | ") }

func comment(w *strings.Builder, indent, text string) {
	if text != "" {
		fmt.Fprintf(w, "%s/** %s */\n", indent, strings.ReplaceAll(strings.Join(strings.Fields(text), " "), "*/", "* /"))
	}
}

func (t *typescript) typ(s *schema) string {
	out := map[string]string{kindInteger: "number", kindNumber: "number", kindBoolean: "boolean", kindString: "string", kindAny: "unknown"}[s.kind]
	switch {
	case s.name != "":
		out = s.name
		if t.named[s.name] == nil {
			t.named[s.name] = s
			t.todo = append(t.todo, s)
		}
	case s.kind == kindArray:
		out = "Array<" + t.typ(s.items) + ">"
	case s.kind == kindMap:
		out = "Record<string, " + t.typ(s.items) + ">"
	case s.kind == kindObject: // without a name
		var w strings.Builder
		for _, f := range *s.fields {
			t.member(&w, "", f, "; ")
		}
		out = "{ " + w.String() + "}"
	}
	if s.nullable {
		out += " | null"
	}
	return out
}

func (t *typescript) declare(w *strings.Builder, s *schema) {
	comment(w, "", t.docs.comment(s.goType, ""))
	if s.enum != nil {
		fmt.Fprintf(w, "export type %s = %s;\n\n", s.name, oneOf(s.enum))
		return
	}
	fmt.Fprintf(w, "export interface %s {\n", s.name)
	for _, f := range *s.fields {
		comment(w, "  ", t.docs.comment(f.owner, f.goName))
		t.member(w, "  ", f, ";\n")
	}
	w.WriteString("}\n\n")
}

func (t *typescript) member(w *strings.Builder, indent string, f *field, end string) {
	fmt.Fprintf(w, "%s%s%s: %s%s", indent, quote(f.name), f.mark(), t.typ(f.schema), end)
}

func (t *typescript) input(c *Call) string {
	var w strings.Builder
	w.WriteString("{ ")
	for _, f := range slices.Concat(c.in.path, c.in.query, c.in.header) {
		t.member(&w, "", f, "; ")
	}
	if c.in.body != nil {
		w.WriteString("body: " + t.typ(c.in.body) + "; ")
	}
	if c.in.upload {
		w.WriteString("body: Blob; ")
	}
	return w.String() + "}"
}

// shape is a schema as the runtime reads it: a named type by its name.
func shape(s *schema) m {
	if s.name == "" {
		return body(s)
	}
	out := m{"r": s.name}
	if s.nullable {
		out["n"] = 1
	}
	return out
}

func body(s *schema) m {
	out := m{}
	if s.kind != kindAny {
		out["k"] = s.kind
	}
	if s.nullable && s.name == "" {
		out["n"] = 1
	}
	if s.enum != nil {
		out["e"] = s.enum
	}
	if s.min != nil && *s.min != -maxSafe {
		out["l"] = *s.min
	}
	if s.max != nil && *s.max != maxSafe {
		out["h"] = *s.max
	}
	if s.items != nil {
		out["i"] = shape(s.items)
	}
	if s.kind == kindObject {
		fields := m{}
		for _, f := range *s.fields {
			fields[f.name+f.mark()] = shape(f.schema)
		}
		out["f"] = fields
	}
	return out
}

func callFacts(c *Call) m {
	out := m{"method": c.Method, "path": c.Path, "needs": c.Needs}
	if len(c.Shows) > 0 {
		out["shows"] = c.Shows
	}
	if c.kind != answerJSON && c.kind != answerNone {
		out["gives"] = c.kind
	}
	if len(c.Types) > 0 {
		out["types"] = c.Types
	}
	if c.Hold > 0 {
		out["hold"] = c.Hold.Milliseconds()
	}
	names := func(key string, list []*field) {
		if len(list) > 0 {
			out[key] = each(list, func(f *field) string { return f.name })
		}
	}
	names("query", c.in.query)
	names("header", c.in.header)
	for key, on := range map[string]bool{"body": c.in.body != nil, "upload": c.in.upload, "match": c.in.match != nil, "once": c.in.once != nil} {
		if on {
			out[key] = 1
		}
	}
	if c.out != nil {
		out["out"] = shape(c.out)
	}
	return out
}
