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
	// manifestMaxBytes is the schema's cap, which a reader may enforce
	// before reading.
	manifestMaxBytes = 16 << 20
)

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

// renderManifest writes the manifest of the TS files this call writes.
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

// manifestPairs lists a pair per export a Go top-level declaration is behind:
// a type's declaration, request form, decoder and arbitrary; an enum's alias,
// ENUM_VALUES entry and arbitrary, and each of its constants with the alias
// and ENUM_VALUES; an endpoint descriptor with each type its row names; and
// ERROR_CODES with each detail type it decodes. An instance pairs with its
// generic's declaration, as Go declares no symbol per instance.
func (g *generator) manifestPairs(engine *astEngine) []manifestPair {
	l := pairList{g: g, pairs: make([]manifestPair, 0, 3*(len(engine.types)+len(g.enums)))}
	l.types(engine)
	l.enums()
	l.endpoints()
	return l.pairs
}

type pairList struct {
	g     *generator
	pairs []manifestPair
}

func (l *pairList) add(wt Type, file, export string) {
	decl := l.g.declaration(wt)
	l.pairs = append(l.pairs, manifestPair{Go: goSymbol{Package: decl.PkgPath, Name: decl.Name}, TS: tsExport{File: file, Export: export}})
}

func (l *pairList) types(engine *astEngine) {
	forms := engine.requestForms()
	for _, ti := range engine.types {
		wt := Type{PkgPath: l.g.typeNames[ti.Name], Name: ti.Name}
		l.add(wt, typesFile, ti.Name)
		if forms.renamed(ti.Name) {
			l.add(wt, typesFile, inputName(ti.Name))
		}
		l.add(wt, decodersFile, decoderName(ti.Name))
		if l.g.o.arbitraries {
			l.add(wt, arbitrariesFile, arbName(ti.Name))
		}
	}
}

func (l *pairList) enums() {
	for name, def := range l.g.enums {
		for _, goName := range append([]string{name}, def.consts...) {
			wt := Type{PkgPath: def.pkgPath, Name: goName}
			l.add(wt, typesFile, name)
			l.add(wt, typesFile, enumValuesIdent)
		}
		if l.g.o.arbitraries {
			l.add(Type{PkgPath: def.pkgPath, Name: name}, arbitrariesFile, arbName(name))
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
				l.add(wt, clientFile, descriptorName(e.tsName()))
			}
		}
	}
	for _, d := range l.g.errorDetails() {
		l.add(d.detail, clientFile, "ERROR_CODES")
	}
}
