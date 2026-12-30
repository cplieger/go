package wiregen

import (
	"slices"
	"strconv"
	"strings"
)

// sendChecks plans the checks request() runs on a body before sending it:
// the integers, and the values TS holds as text whose range or grammar
// httpwire's binder checks, a time.Time's included. A value failing one answers invalid with
// nothing sent. TS's type system holds every other request value to its
// shape, and the binder judges the rest.
type sendChecks struct {
	engine  *astEngine
	reaches map[Type]bool // whether a registered type reaches a checked value
	used    []Type        // the types whose check request() calls, in first-call order
}

func newSendChecks(engine *astEngine) *sendChecks {
	return &sendChecks{engine: engine, reaches: map[Type]bool{}}
}

// checked reports whether f holds a value a send check reads.
func (c *sendChecks) checked(f *fieldInfo) bool { return holds(f, c.typeChecked) }

// holds reports whether f holds a checked value, asking ref of a registered
// type it names.
func holds(f *fieldInfo, ref func(Type) bool) bool {
	switch {
	case f.Kind == kindQuoted:
		return f.Bounds.decimal != nil
	case f.Kind == kindTime || f.Kind == kindInt || f.Kind == kindUint:
		return true
	case f.Kind == kindStruct || f.mapRef():
		return ref(f.Ref)
	case f.Kind == kindSlice:
		return holds(f.Elem, ref)
	case f.Kind == kindMap:
		return f.keysChecked() || holds(f.Elem, ref)
	}
	return false
}

// typeChecked reports whether registered type wt reaches a checked value,
// through any cycle of registered types.
func (c *sendChecks) typeChecked(wt Type) bool {
	if r, ok := c.reaches[wt]; ok {
		return r
	}
	seen := map[Type]bool{}
	var walk func(Type) bool
	walk = func(n Type) bool {
		if seen[n] {
			return false
		}
		seen[n] = true
		ti := c.engine.byType[n]
		if ti == nil {
			return false
		}
		return slices.ContainsFunc(ti.graphFields(), func(f *fieldInfo) bool { return holds(f, walk) })
	}
	c.reaches[wt] = walk(wt)
	return c.reaches[wt]
}

// call is the statement checking registered type wt's value expr, or ""
// when the type holds no checked value.
func (c *sendChecks) call(wt Type, expr string) string {
	if !c.typeChecked(wt) {
		return ""
	}
	if !slices.Contains(c.used, wt) {
		c.used = append(c.used, wt)
	}
	return sendCheckName(c.engine.gen.names[wt]) + "(" + expr + ");"
}

// sendCheckName is the client's private check of a registered type: Go
// names hold no $, so it takes no name a type or endpoint can.
func sendCheckName(name string) string { return "$check" + name }

// emit writes each used type's check function, and those they call, after
// request() bodies have recorded theirs.
func (c *sendChecks) emit(w *strings.Builder, used *usedIdents) {
	for i := 0; i < len(c.used); i++ { //nolint:intrange // c.used grows as an emitted check calls another type's
		wt := c.used[i]
		ti := c.engine.byType[wt]
		ts := c.engine.requestForms().name(wt)
		used.typeRef(ts)
		w.WriteString("function " + sendCheckName(ti.Name) + "(v: " + ts + "): void {\n")
		switch {
		case ti.Map != nil:
			c.value(w, ti.Map, "v", 1, used)
		case ti.Union != nil:
			c.unionCases(w, ti, ts, used)
		default:
			for j := range ti.Fields {
				c.member(w, &ti.Fields[j], "v", 1, used)
			}
		}
		w.WriteString("}\n\n")
	}
}

// unionCases writes the check of union ti's value v, of TS type ts, per
// case: a member only some cases carry is no property of the union type,
// and a typed payload is a property only of its case's type. A raw member
// has no check: the request type publishes it as unknown.
func (c *sendChecks) unionCases(w *strings.Builder, ti *typeInfo, ts string, used *usedIdents) {
	w.WriteString("  switch (v[\"" + tsStringLiteral(ti.Union.tag) + "\"]) {\n")
	for i := range ti.Union.cases {
		uc := &ti.Union.cases[i]
		fields := ti.caseFields(uc, true)[1:]
		if !slices.ContainsFunc(fields, c.checked) {
			continue
		}
		lit := "\"" + tsStringLiteral(uc.value) + "\""
		w.WriteString("    case " + lit + ": {\n")
		w.WriteString("      const c = v as globalThis.Extract<" + ts + ", { " + tsPropName(ti.Union.tag) + ": " + lit + " }>;\n")
		for _, f := range fields {
			c.member(w, f, "c", 3, used)
		}
		w.WriteString("      break;\n    }\n")
	}
	w.WriteString("  }\n")
}

// member writes the check of f, a member of object obj, at depth d, or
// nothing when f holds no checked value.
func (c *sendChecks) member(w *strings.Builder, f *fieldInfo, obj string, d int, used *usedIdents) {
	if c.checked(f) {
		c.value(w, f, obj+"[\""+tsStringLiteral(f.WireName)+"\"]", d, used)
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
	case f.Kind == kindQuoted, f.Kind == kindTime, f.Kind == kindInt, f.Kind == kindUint:
		w.WriteString(inner + f.checkedBounds().validatorCheck(x, "\"$\"", used) + ";\n")
	case f.Kind == kindStruct || f.mapRef():
		w.WriteString(inner + c.call(f.Ref, x) + "\n")
	case f.Kind == kindSlice:
		e := "e" + strconv.Itoa(d)
		w.WriteString(inner + "for (const " + e + " of " + x + ") {\n")
		c.value(w, f.Elem, e, d+3, used)
		w.WriteString(inner + "}\n")
	case f.Kind == kindMap:
		if f.keysChecked() {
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
