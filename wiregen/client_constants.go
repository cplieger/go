package wiregen

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/go/core/errcode"
)

// clientConstants are the constants the client exports after ENDPOINTS, in
// the order emitClientConstants writes them.
func (g *generator) clientConstants() []string {
	var names []string
	if g.Table != nil {
		names = append(names, "ERROR_CODES", "FINDING_CODES")
	}
	if len(g.o.openAPIFiles) > 0 {
		names = append(names, "WIRE_VERSION")
	}
	return names
}

func (g *generator) emitClientConstants(w *strings.Builder) {
	if g.Table != nil {
		g.emitTableMaps(w)
	}
	if g.Table != nil {
		w.WriteString("\n/** The version of the API this client was built for, which the transport compares with each answer's Wire-Version. */\n")
		w.WriteString("export const WIRE_VERSION = \"" + g.apiVersion() + "\";\n")
	}
}

// emitTableMaps writes a table's ERROR_CODES, each code of every client row's
// union once in first-seen order.
func (g *generator) emitTableMaps(w *strings.Builder) {
	t := g.Table
	var codes, entries []string
	seen := map[errcode.Code]bool{}
	for i := range g.endpoints {
		e := &g.endpoints[i]
		for _, er := range e.Errors {
			if seen[er.Code] {
				continue
			}
			seen[er.Code] = true
			// Derive, which Generate requires, refuses a code the catalog lacks.
			spec, _ := t.Catalog.Lookup(er.Code)
			// The flags are the code's x-error-codes entry, as the spec's lists are.
			noEffect, _ := er.entry["no_effect"].(bool)
			preLookup, _ := er.entry["pre_lookup"].(bool)
			codes = append(codes, string(er.Code))
			entry := "{ status: " + strconv.Itoa(spec.Status) + ", remediation: " + tsQuote(spec.Remediation) +
				", noEffect: " + strconv.FormatBool(noEffect) + ", preLookup: " + strconv.FormatBool(preLookup)
			if er.detail != (Type{}) {
				entry += ", detail: " + decoderName(g.nameOfType(er.detail))
			}
			entries = append(entries, entry+" }")
		}
	}
	writeRecord(w, "Each error code a row answers: its status, remediation, noEffect, preLookup and, for a code that declares one, its detail's decoder.", "ERROR_CODES", codes, entries)
	findings := g.findings()
	codes, entries = slices.Sorted(maps.Keys(findings)), make([]string, 0, len(findings))
	for _, code := range codes {
		entries = append(entries, "{ remediation: "+tsQuote(findingText(t.Catalog, code))+" }")
	}
	writeRecord(w, "Each code of the app's that stands at a field of a refused request or among the warnings of a check: its remediation.", "FINDING_CODES", codes, entries)
}

// writeRecord writes an exported const object of keys to values, each value
// a TS expression.
func writeRecord(w *strings.Builder, doc, name string, keys, values []string) {
	w.WriteString("\n/** " + doc + " */\n")
	if len(keys) == 0 {
		w.WriteString("export const " + name + " = {} as const;\n")
		return
	}
	w.WriteString("export const " + name + " = {\n")
	for i, k := range keys {
		w.WriteString("  " + tsQuotedKey(k) + ": " + values[i] + ",\n")
	}
	w.WriteString("} as const;\n")
}

func tsQuote(s string) string { return "\"" + tsStringLiteral(s) + "\"" }
