package wiregen

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strconv"
)

// The manifest pairing each generated TS export with the Go symbol it is
// generated from (docs/generated-files.md "The manifest").
const (
	roleManifest = "manifest"
	manifestFile = "wiregen-manifest.json"
	// manifestVersion changes only with what a pair means or how it is
	// spelled; a reader refuses a version it does not know.
	manifestVersion   = 1
	manifestGenerator = "github.com/cplieger/go/wiregen/v3"
)

// manifestMaxBytes is the schema's cap, which a reader may enforce before
// reading; a var only so a test can reach it.
var manifestMaxBytes = 16 << 20

type manifestPair struct {
	Go goSymbol `json:"go"`
	TS tsExport `json:"ts"`
}

type goSymbol struct {
	Package string `json:"package"`
	Name    string `json:"name"`
}

type tsExport struct {
	File   string `json:"file"`
	Export string `json:"export"`
}

func compareManifestPairs(a, b manifestPair) int {
	return cmp.Or(cmp.Compare(a.Go.Package, b.Go.Package), cmp.Compare(a.Go.Name, b.Go.Name),
		cmp.Compare(a.TS.File, b.TS.File), cmp.Compare(a.TS.Export, b.TS.Export))
}

func (g *generator) renderManifest(engine *astEngine) (string, error) {
	pairs := g.manifestPairs(engine)
	slices.SortFunc(pairs, compareManifestPairs)
	pairs = slices.Compact(pairs)
	list, err := json.Marshal(pairs, jsontext.WithIndentPrefix("  "), jsontext.WithIndent("  "))
	if err != nil {
		return "", fmt.Errorf("wiregen: encode %s: %w", manifestFile, err)
	}
	out := "{\n  \"wiregen_manifest\": " + strconv.Itoa(manifestVersion) +
		",\n  \"generator\": " + strconv.Quote(manifestGenerator) +
		",\n  \"pairs\": " + string(list) + "\n}\n"
	if len(out) > manifestMaxBytes {
		return "", fmt.Errorf("wiregen: %s would be %d bytes, over the manifest's %d-byte cap; split the registry over several TS directories", manifestFile, len(out), manifestMaxBytes)
	}
	return out, nil
}

// manifestPairs lists the pairs docs/generated-files.md "The manifest" names.
func (g *generator) manifestPairs(engine *astEngine) []manifestPair {
	l := pairList{g: g, pairs: make([]manifestPair, 0, 3*(len(engine.types)+len(g.enums))), aggregates: map[tsExport][]goSymbol{}}
	l.types(engine)
	l.enums()
	l.endpoints()
	for ts, syms := range l.aggregates {
		slices.SortFunc(syms, func(a, b goSymbol) int { return cmp.Or(cmp.Compare(a.Package, b.Package), cmp.Compare(a.Name, b.Name)) })
		if syms = slices.Compact(syms); len(syms) == 1 {
			l.pairs = append(l.pairs, manifestPair{Go: syms[0], TS: ts})
		}
	}
	return l.pairs
}

// pairList collects the pairs; an aggregate, an export gathering what
// several declarations generate, pairs only when one Go symbol is behind it.
type pairList struct {
	g          *generator
	aggregates map[tsExport][]goSymbol
	pairs      []manifestPair
}

// symbol is the Go declaration wt is or instantiates.
func symbol(wt Type) goSymbol {
	return goSymbol{Package: wt.PkgPath, Name: declaredName(wt)}
}

func (l *pairList) add(wt Type, file, export string) {
	l.pairs = append(l.pairs, manifestPair{Go: symbol(wt), TS: tsExport{File: file, Export: export}})
}

func (l *pairList) addToAggregate(wt Type, file, export string) {
	ts := tsExport{File: file, Export: export}
	l.aggregates[ts] = append(l.aggregates[ts], symbol(wt))
}

func (l *pairList) types(engine *astEngine) {
	forms := engine.requestForms()
	for _, ti := range engine.types {
		wt := ti.Type
		l.add(wt, typesFile, ti.Name)
		if forms.renamed(wt) {
			l.add(wt, typesFile, inputName(ti.Name))
		}
		// A type no answer carries has no decoder to pair.
		if engine.decoded(wt) {
			l.add(wt, decodersFile, decoderName(ti.Name))
		}
		if l.g.o.arbitraries {
			l.add(wt, arbitrariesFile, arbName(ti.Name))
		}
	}
}

func (l *pairList) enums() {
	for wt, def := range l.g.enums {
		name := l.g.names[wt]
		for _, c := range append([]string{wt.Name}, def.consts...) {
			sym := Type{PkgPath: wt.PkgPath, Name: c}
			l.add(sym, typesFile, name)
			if def.open {
				l.add(sym, typesFile, listedName(name))
			}
			l.addToAggregate(sym, typesFile, enumValuesIdent)
		}
		if l.g.o.arbitraries {
			l.add(wt, arbitrariesFile, arbName(name))
		}
	}
}

func (l *pairList) endpoints() {
	for i := range l.g.endpoints {
		e := &l.g.endpoints[i]
		named := []Type{e.Params, e.Query, e.Request}
		for _, s := range e.Successes {
			named = append(named, s.Response)
		}
		for _, er := range e.Errors {
			named = append(named, er.detail)
		}
		for _, wt := range named {
			if wt != (Type{}) {
				l.addToAggregate(wt, clientFile, descriptorName(e.tsName()))
			}
		}
	}
	for _, d := range l.g.errorDetails() {
		l.addToAggregate(d.detail, clientFile, "ERROR_CODES")
	}
}
