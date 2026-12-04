package httpwire

import (
	"encoding"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
)

var (
	jsonMarshalerType = reflect.TypeFor[json.Marshaler]()
	textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()
)

// shapeWalk matches a Go type with the schema node a document gives it:
// a request type's closed struct needs a closed object schema, since the
// binder refuses any member it lacks, and an answer's closed object schema
// needs every member the type writes.
type shapeWalk struct {
	seen     map[shapeKey]bool
	problems []string
	request  bool
}

type shapeKey struct {
	t reflect.Type
	n *node
}

// walk matches t with n at the JSON pointer at.
func (w *shapeWalk) walk(t reflect.Type, n *node, at string) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	n = shapeNode(n)
	if n == nil || ownsJSON(t) || w.seen[shapeKey{t, n}] {
		return
	}
	w.seen[shapeKey{t, n}] = true
	switch t.Kind() {
	case reflect.Struct:
		w.object(t, n, at)
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() != reflect.Uint8 && n.items != nil {
			w.walk(t.Elem(), n.items, at+"/items")
		}
	case reflect.Map:
		if n.addl != nil {
			w.walk(t.Elem(), n.addl, at+"/additionalProperties")
		}
	}
}

func (w *shapeWalk) object(t reflect.Type, n *node, at string) {
	members := jsonMembers(t)
	switch {
	case w.request && !n.closed:
		w.problems = append(w.problems, fmt.Sprintf("the schema at %s admits members %s lacks; state additionalProperties false", at, t))
	case !w.request && n.closed:
		for _, name := range slices.Sorted(maps.Keys(members)) {
			if n.props[name] == nil {
				w.problems = append(w.problems, fmt.Sprintf("the schema at %s admits no member %q, which %s writes", at, name, t))
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(members)) {
		if p := n.props[name]; p != nil {
			w.walk(members[name].t, p, at+"/properties/"+name)
		}
	}
}

// shapeNode is the object, array or map schema n stands for, past $refs
// and a nullable anyOf; nil for a union or a schema that names no type,
// whose cases and members the walk does not pair with one Go type.
func shapeNode(n *node) *node {
	for n != nil {
		switch {
		case n.target != nil:
			n = n.target
		case n.inner != nil:
			n = n.inner
		case n.union != nil:
			return nil
		default:
			if n.types == 0 && n.props == nil && !n.closed {
				return nil
			}
			return n
		}
	}
	return nil
}

// ownsJSON reports a type that reads or writes its own JSON, whose schema
// the walk does not pair with its fields.
func ownsJSON(t reflect.Type) bool {
	p := reflect.PointerTo(t)
	return p.Implements(jsonUnmarshalerType) || p.Implements(jsonMarshalerType) || t.Implements(jsonMarshalerType) ||
		p.Implements(textMarshalerType) || t.Implements(textMarshalerType) || isTextType(t)
}

// shapes holds op's request and answer schemas to ep's types, and a JSON
// row's bodied successes to application/json and a Stream row's primary
// answer to text/event-stream.
func (c *newChecker) shapes(ep *Endpoint, op *operation) {
	at := fmt.Sprintf("row %q", ep.Name)
	if ep.Request != nil && op.request != nil && op.request.schema != nil {
		w := &shapeWalk{seen: map[shapeKey]bool{}, request: true}
		w.walk(ep.Request, op.request.schema, "requestBody")
		c.failEach(at, w.problems)
	}
	for _, st := range slices.Sorted(maps.Keys(op.responses)) {
		r := op.responses[st]
		t, body := successType(ep, st)
		switch {
		case !body:
		case ep.Kind == JSON && !slices.Equal(r.media, []string{mediaJSON}):
			c.fail("%s: answers %d as %s, but the document's %d declares %v", at, st, mediaJSON, st, r.media)
		case ep.Kind == Stream && st == primaryStatus(ep) && !slices.Equal(r.media, []string{"text/event-stream"}):
			c.fail("%s: answers %d as text/event-stream, but the document's %d declares %v", at, st, st, r.media)
		}
		if t != nil && r.schema != nil {
			w := &shapeWalk{seen: map[shapeKey]bool{}}
			w.walk(t, r.schema, fmt.Sprintf("responses/%d", st))
			c.failEach(at, w.problems)
		}
	}
}

// successType is the Go type ep answers st with, and whether st has a
// body; nil and false for a status ep does not answer.
func successType(ep *Endpoint, st int) (reflect.Type, bool) {
	if st == primaryStatus(ep) {
		return ep.Response, successBody(ep, st)
	}
	for _, s := range ep.Successes {
		if s.Status == st {
			return s.Response, successBody(ep, st)
		}
	}
	return nil, false
}

func (c *newChecker) failEach(at string, problems []string) {
	for _, p := range problems {
		c.fail("%s: %s", at, p)
	}
}
