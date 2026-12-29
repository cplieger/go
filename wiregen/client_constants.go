package wiregen

import (
	"strconv"
	"strings"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/sse/v3/feedwire"
)

// clientConstants are the constants the client exports after ENDPOINTS, in
// the order emitClientConstants writes them.
func (g *generator) clientConstants() []string {
	var names []string
	if g.Table != nil {
		names = append(names, "ERROR_CODES", "KINDS", "LOGGED_SOURCES", "CHANGES")
	}
	if len(g.o.openAPIFiles) > 0 {
		names = append(names, "WIRE_VERSION")
	}
	if g.hasFeed() {
		names = append(names, "FEED_VERSION")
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
	if g.hasFeed() {
		w.WriteString("\n/** The change feed's frame format, the feed row's x-feed version, which createFeed checks against its parser's. */\n")
		w.WriteString("export const FEED_VERSION = " + strconv.Itoa(feedwire.Version) + ";\n")
	}
}

// emitTableMaps writes a table's ERROR_CODES, each code of every client row's
// union once in first-seen order, the feed's KINDS and LOGGED_SOURCES, and
// CHANGES of the client rows by name.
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

	kinds := make([]string, 0, len(t.Kinds))
	sources := make([]string, 0, len(t.Kinds))
	for _, k := range t.Kinds {
		kinds = append(kinds, k.Name)
		sources = append(sources, tsQuote(k.Source))
	}
	writeRecord(w, "Each change kind's feed source.", "KINDS", kinds, sources)
	var logged []string
	for _, s := range t.Sources {
		if s.Log {
			logged = append(logged, tsQuote(s.Name))
		}
	}
	w.WriteString("\n/** The feed sources a store log stands behind, so a reader can catch up. */\n")
	w.WriteString("export const LOGGED_SOURCES = [" + strings.Join(logged, ", ") + "] as const;\n")

	g.emitChanges(w)
}

// emitChanges writes CHANGES: the change kinds each client read row serves,
// by row name.
func (g *generator) emitChanges(w *strings.Builder) {
	served := map[string][]string{}
	for _, row := range tableRows(g.Table) {
		served[row.Name] = row.Changes
	}
	var rows, changes []string
	for i := range g.endpoints {
		e := &g.endpoints[i]
		kinds := served[e.Name]
		if len(kinds) == 0 {
			continue
		}
		quoted := make([]string, len(kinds))
		for i, k := range kinds {
			quoted[i] = tsQuote(k)
		}
		rows = append(rows, e.Name)
		changes = append(changes, "["+strings.Join(quoted, ", ")+"]")
	}
	writeRecord(w, "The change kinds each read row serves, by row name.", "CHANGES", rows, changes)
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
