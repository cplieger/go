package wiregen

import (
	"slices"
	"strconv"
	"strings"
)

// sendChecks plans the checks request() runs on a body before sending it:
// the values TS holds as text whose range httpwire's binder checks, so a
// value the server refuses answers invalid with nothing sent. TS's type
// system holds every other request value to its shape.
type sendChecks struct {
	engine  *astEngine
	reaches map[string]bool // a registered type's name: whether it reaches a checked value
	used    []string        // the types whose check request() calls, in first-call order
}

func newSendChecks(engine *astEngine) *sendChecks {
	return &sendChecks{engine: engine, reaches: map[string]bool{}}
}

// checked reports whether f holds a value a send check reads.
func (c *sendChecks) checked(f *fieldInfo) bool { return holds(f, c.typeChecked) }

// holds reports whether f holds a checked value, asking ref of a registered
// type it names.
func holds(f *fieldInfo, ref func(string) bool) bool {
	switch {
	case f.Kind == kindQuoted:
		return f.Bounds.decimal != nil
	case f.Kind == kindStruct || f.mapRef():
		return ref(f.GoTypeName)
	case f.Kind == kindSlice:
		return holds(f.Elem, ref)
	case f.Kind == kindMap:
		return f.KeyRange != nil || holds(f.Elem, ref)
	}
	return false
}

// typeChecked reports whether registered type name reaches a checked value,
// through any cycle of registered types.
func (c *sendChecks) typeChecked(name string) bool {
	if r, ok := c.reaches[name]; ok {
		return r
	}
	seen := map[string]bool{}
	var walk func(string) bool
	walk = func(n string) bool {
		if seen[n] {
			return false
		}
		seen[n] = true
		ti := c.engine.byName[n]
		if ti == nil {
			return false
		}
		if ti.Map != nil && holds(ti.Map, walk) {
			return true
		}
		for i := range ti.Fields {
			if holds(&ti.Fields[i], walk) {
				return true
			}
		}
		return false
	}
	c.reaches[name] = walk(name)
	return c.reaches[name]
}

// call is the statement checking registered type name's value expr, or ""
// when the type holds no checked value.
func (c *sendChecks) call(name, expr string) string {
	if !c.typeChecked(name) {
		return ""
	}
	if !slices.Contains(c.used, name) {
		c.used = append(c.used, name)
	}
	return sendCheckName(name) + "(" + expr + ");"
}

// sendCheckName is the client's private check of a registered type: Go
// names hold no $, so it takes no name a type or endpoint can.
func sendCheckName(name string) string { return "$check" + name }

// emit writes each used type's check function, and those they call, after
// request() bodies have recorded theirs.
func (c *sendChecks) emit(w *strings.Builder, used *usedIdents) {
	for i := 0; i < len(c.used); i++ { //nolint:intrange // c.used grows as an emitted check calls another type's
		name := c.used[i]
		ti := c.engine.byName[name]
		ts := c.engine.requestForms().name(name)
		used.typeRef(ts)
		w.WriteString("function " + sendCheckName(name) + "(v: " + ts + "): void {\n")
		if ti.Map != nil {
			c.value(w, ti.Map, "v", 1, used)
		}
		for j := range ti.Fields {
			f := &ti.Fields[j]
			if c.checked(f) {
				c.value(w, f, "v[\""+tsStringLiteral(f.WireName)+"\"]", 1, used)
			}
		}
		w.WriteString("}\n\n")
	}
}

// value writes the statements checking f's value expr at nesting depth d,
// skipping an absent or null one, which presence and TS's types govern.
func (c *sendChecks) value(w *strings.Builder, f *fieldInfo, expr string, d int, used *usedIdents) {
	ind := strings.Repeat("  ", d)
	x := "x" + strconv.Itoa(d)
	w.WriteString(ind + "{\n" + ind + "  const " + x + " = " + expr + ";\n")
	w.WriteString(ind + "  if (" + x + " !== undefined && " + x + " !== null) {\n")
	inner := ind + "    "
	switch {
	case f.Kind == kindQuoted:
		w.WriteString(inner + f.Bounds.validatorCheck(x, "\"$\"", used) + ";\n")
	case f.Kind == kindStruct || f.mapRef():
		w.WriteString(inner + c.call(f.GoTypeName, x) + "\n")
	case f.Kind == kindSlice:
		e := "e" + strconv.Itoa(d)
		w.WriteString(inner + "for (const " + e + " of " + x + ") {\n")
		c.value(w, f.Elem, e, d+3, used)
		w.WriteString(inner + "}\n")
	case f.Kind == kindMap:
		if f.KeyRange != nil {
			w.WriteString(inner + f.keyCheck(x, "\"$\"", used) + ";\n")
		}
		if !c.checked(f.Elem) {
			break
		}
		k := "k" + strconv.Itoa(d)
		w.WriteString(inner + "for (const " + k + " of globalThis.Object.keys(" + x + ")) {\n")
		c.value(w, f.Elem, x+"["+k+"]", d+3, used)
		w.WriteString(inner + "}\n")
	}
	w.WriteString(ind + "  }\n" + ind + "}\n")
}
