package wiregen

import (
	"cmp"
	"fmt"
	"go/token"
	"go/types"
	"maps"
	"net/url"
	"slices"
	"strings"
)

// typeSpelling is a type an instantiation's name is derived from: a builtin,
// a declared type, or an instantiation of a generic one with its arguments.
type typeSpelling struct {
	pkg  string // "" for a builtin
	name string // the builtin's name, or the declaration's
	args []typeSpelling
}

// text spells s as importpath.Name[args], the Go spelling an error names a type by.
func (s *typeSpelling) text() string {
	if s.pkg == "" {
		return s.name
	}
	t := s.pkg + "." + s.name
	if len(s.args) > 0 {
		parts := make([]string, len(s.args))
		for i := range s.args {
			parts[i] = s.args[i].text()
		}
		t += "[" + strings.Join(parts, ",") + "]"
	}
	return t
}

// builtinArg reports whether name is a predeclared boolean, integer, float or
// string type a type argument may be, and the name reflect and go/types spell
// it by: byte and rune alias uint8 and int32.
func builtinArg(name string) (string, bool) {
	tn, ok := types.Universe.Lookup(name).(*types.TypeName)
	if !ok {
		return "", false
	}
	b, ok := tn.Type().(*types.Basic)
	if !ok || b.Info()&(types.IsBoolean|types.IsInteger|types.IsFloat|types.IsString) == 0 {
		return "", false
	}
	return types.Typ[b.Kind()].Name(), true
}

// parseInstance reads wt as an instantiation, reporting false for a type
// with no type arguments. A type with no package is no instantiation:
// TypeOf names an unnamed type, brackets and all, with no package.
func parseInstance(wt Type) (sp typeSpelling, generic bool, err error) {
	base, rest, generic := strings.Cut(wt.Name, "[")
	if !generic || wt.PkgPath == "" {
		return typeSpelling{}, false, nil
	}
	full := wt.PkgPath + "." + wt.Name
	inner, closed := strings.CutSuffix(rest, "]")
	if !closed || !token.IsIdentifier(base) {
		return typeSpelling{}, true, fmt.Errorf("wiregen: %s names no instantiation of a generic type", full)
	}
	sp = typeSpelling{pkg: wt.PkgPath, name: base}
	for _, raw := range splitTypeArgs(inner) {
		arg, ok := parseTypeArg(raw)
		if !ok {
			return typeSpelling{}, true, fmt.Errorf("wiregen: type argument %s of %s is neither a builtin nor a registered type or enum; register a named type for it", strings.TrimSpace(raw), full)
		}
		sp.args = append(sp.args, arg)
	}
	return sp, true, nil
}

func splitTypeArgs(s string) []string {
	var out []string
	depth, start := 0, 0
	for i := range len(s) {
		switch s[i] {
		case '[', '(', '{':
			depth++
		case ']', ')', '}':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

// parseTypeArg reads one type argument as reflect spells it: a builtin, or
// an import path, '.', a name and, for an instantiation, its arguments in
// brackets. reflect escapes a '.' in the path's last element as %2e. Any
// other spelling (a pointer, a slice, a map, an unnamed type) is false.
func parseTypeArg(raw string) (typeSpelling, bool) {
	s := strings.TrimSpace(raw)
	if name, ok := builtinArg(s); ok {
		return typeSpelling{name: name}, true
	}
	base, rest, generic := strings.Cut(s, "[")
	dot := strings.LastIndexByte(base, '.')
	if dot <= 0 || strings.ContainsAny(base, " *(){}]") {
		return typeSpelling{}, false
	}
	pkg, err := url.PathUnescape(base[:dot])
	if err != nil || !token.IsIdentifier(base[dot+1:]) {
		return typeSpelling{}, false
	}
	sp := typeSpelling{pkg: pkg, name: base[dot+1:]}
	if !generic {
		return sp, true
	}
	inner, closed := strings.CutSuffix(rest, "]")
	if !closed {
		return typeSpelling{}, false
	}
	for _, a := range splitTypeArgs(inner) {
		arg, ok := parseTypeArg(a)
		if !ok {
			return typeSpelling{}, false
		}
		sp.args = append(sp.args, arg)
	}
	return sp, true
}

// spellingOf names t as parseTypeArg would read reflect's spelling of it,
// or reports false for a type no name reaches.
func spellingOf(t types.Type) (typeSpelling, bool) {
	switch u := types.Unalias(t).(type) {
	case *types.Basic:
		name, ok := builtinArg(u.Name())
		return typeSpelling{name: name}, ok
	case *types.Named:
		obj := u.Obj()
		if obj.Pkg() == nil {
			return typeSpelling{}, false
		}
		sp := typeSpelling{pkg: obj.Pkg().Path(), name: obj.Name()}
		for a := range u.TypeArgs().Types() {
			arg, ok := spellingOf(a)
			if !ok {
				return typeSpelling{}, false
			}
			sp.args = append(sp.args, arg)
		}
		return sp, true
	}
	return typeSpelling{}, false
}

// eachType calls fn on every Type the registry names, enums included, union
// payloads last in case order, so fn can rewrite it.
func (g *generator) eachType(fn func(*Type)) {
	slots := make([]*Type, 0, 1+len(g.Types)+len(g.Enums)+5*len(g.endpoints)+len(g.Events)+len(g.Unions))
	slots = append(slots, &g.errorEnvelope)
	for i := range g.Types {
		slots = append(slots, &g.Types[i])
	}
	for i := range g.Enums {
		slots = append(slots, &g.Enums[i].Type)
	}
	for i := range g.endpoints {
		slots = append(slots, g.endpoints[i].typeSlots()...)
	}
	for i := range g.Events {
		slots = append(slots, &g.Events[i].Data)
	}
	// A stream row's own copies of its events, which its x-events names.
	for _, row := range slices.Sorted(maps.Keys(g.streamEvents)) {
		evs := g.streamEvents[row]
		for i := range evs {
			slots = append(slots, &evs[i].Data)
		}
	}
	for i := range g.Unions {
		slots = append(slots, &g.Unions[i].Type)
	}
	for _, s := range slots {
		fn(s)
	}
	for i := range g.Unions {
		payloads := g.Unions[i].PayloadTypes
		for _, c := range slices.Sorted(maps.Keys(payloads)) {
			wt := payloads[c]
			fn(&wt)
			payloads[c] = wt
		}
	}
}

// key is the Type s names, the key every table holds it by: its package and
// declared name, an instantiation's with its type arguments as text spells
// them.
func (s *typeSpelling) key() Type {
	return Type{PkgPath: s.pkg, Name: strings.TrimPrefix(s.text(), s.pkg+".")}
}

// nameOf is the TS name s generates under: its TSNames entry, else its
// declared name joined by '_' with each type argument's TS name
// (docs/type-mapping.md "Generic types").
func (g *generator) nameOf(s *typeSpelling) string {
	if name, ok := g.renames[s.key()]; ok {
		return name
	}
	parts := make([]string, 0, 1+len(s.args))
	parts = append(parts, s.name)
	for i := range s.args {
		parts = append(parts, g.nameOf(&s.args[i]))
	}
	return strings.Join(parts, "_")
}

// readTSNames reads Registry.TSNames into renames, refusing a key naming no
// package-level type, a type named twice, and a name no Go type could take:
// one that is no identifier, the blank identifier or, when TS files are
// written, one TypeScript reserves.
func (g *generator) readTSNames() error {
	g.renames = make(map[Type]string, len(g.TSNames))
	keys := slices.SortedFunc(maps.Keys(g.TSNames), func(a, b Type) int {
		return cmp.Or(strings.Compare(a.PkgPath, b.PkgPath), strings.Compare(a.Name, b.Name))
	})
	for _, wt := range keys {
		if wt.PkgPath == "" || wt.Name == "" {
			return fmt.Errorf("wiregen: TSNames key %q names no package-level type; key it by TypeRef of a named type", wt.Name)
		}
		sp, err := spellingOfType(wt)
		if err != nil {
			return fmt.Errorf("%w, in TSNames", err)
		}
		k, name := sp.key(), g.TSNames[wt]
		switch _, dup := g.renames[k]; {
		case dup:
			return fmt.Errorf("wiregen: TSNames names %s twice", goName(k))
		case name == "_" || !token.IsIdentifier(name):
			return fmt.Errorf("wiregen: TSNames gives %s the name %q, which is not an identifier a Go type could be named", goName(k), name)
		case g.o.tsDir != "" && tsReservedWords[name]:
			return fmt.Errorf("wiregen: TSNames gives %s the name %q, which TypeScript reserves", goName(k), name)
		}
		g.renames[k] = name
	}
	return nil
}

// typeSlots are the Types endpoint e names: its params, query and request,
// each success's response and each error's detail.
func (e *endpoint) typeSlots() []*Type {
	slots := make([]*Type, 0, 3+len(e.Successes)+len(e.Errors))
	slots = append(slots, &e.Params, &e.Query, &e.Request)
	for j := range e.Successes {
		slots = append(slots, &e.Successes[j].Response)
	}
	for j := range e.Errors {
		slots = append(slots, &e.Errors[j].detail)
	}
	return slots
}

// keyTypes rewrites every type the registry names to its key,
// keeping its reflect type for the checks that call its methods.
// registerName refuses a Type with no package or name, so one is skipped.
func (g *generator) keyTypes() error {
	var err error
	g.eachType(func(wt *Type) {
		if err != nil || wt.PkgPath == "" || wt.Name == "" {
			return
		}
		sp, spErr := spellingOfType(*wt)
		if spErr != nil {
			err = spErr
			return
		}
		k := sp.key()
		wt.PkgPath, wt.Name = k.PkgPath, k.Name
	})
	return err
}

// spellingOfType reads wt as the declared type or the instantiation it names.
func spellingOfType(wt Type) (typeSpelling, error) {
	sp, generic, err := parseInstance(wt)
	if err != nil || generic {
		return sp, err
	}
	return typeSpelling{pkg: wt.PkgPath, name: wt.Name}, nil
}

// checkTSNames refuses a TSNames key that names no type or enum the run
// registered, listed or reached.
func (g *generator) checkTSNames() error {
	for _, k := range slices.SortedFunc(maps.Keys(g.renames), compareTypes) {
		if _, ok := g.names[k]; !ok {
			return fmt.Errorf("wiregen: TSNames renames %s, which is not a registered type or enum", goName(k))
		}
	}
	return nil
}

// compareTypes orders Types by their Go spelling.
func compareTypes(a, b Type) int { return strings.Compare(goName(a), goName(b)) }

// isType reports whether wt is a registered or reached struct or named map.
func (g *generator) isType(wt Type) bool {
	_, named := g.names[wt]
	_, enum := g.enums[wt]
	return named && !enum
}

// namedRef is the Type a value of named type t names, its TS name, its Go
// spelling for an error, and whether it is a registered type.
func (g *generator) namedRef(t *types.Named) (ref Type, name, full string, registered bool) {
	sp, ok := spellingOf(t)
	if !ok {
		return Type{}, "", types.TypeString(t, nil), false
	}
	ref = sp.key()
	return ref, g.nameOf(&sp), sp.text(), g.isType(ref)
}

// declaredName is the name of the declaration wt is or instantiates.
func declaredName(wt Type) string {
	name, _, _ := strings.Cut(wt.Name, "[")
	return name
}

// nameOfType is the TS name of registered type or enum wt.
func (g *generator) nameOfType(wt Type) string { return g.names[wt.named()] }

// goName spells wt in Go for an error: importpath.Name, an instantiation
// with its type arguments.
func goName(wt Type) string {
	return wt.PkgPath + "." + wt.Name
}

func typeLabel(wt Type) string {
	return "type " + goName(wt)
}

func enumLabel(wt Type) string {
	return "enum " + goName(wt)
}

// instantiate builds the instantiation sp spells from the loaded packages,
// checking each type argument against its constraint.
func (e *astEngine) instantiate(sp *typeSpelling) (types.Type, error) {
	if sp.pkg == "" {
		return types.Universe.Lookup(sp.name).Type(), nil
	}
	pkg := e.pkgs[sp.pkg]
	if pkg == nil || pkg.Types == nil {
		return nil, fmt.Errorf("package %s, which %s names, is not loaded", sp.pkg, sp.text())
	}
	tn, ok := pkg.Types.Scope().Lookup(sp.name).(*types.TypeName)
	if !ok {
		return nil, fmt.Errorf("%s.%s is not a type in its package", sp.pkg, sp.name)
	}
	if len(sp.args) == 0 {
		return tn.Type(), nil
	}
	if tn.IsAlias() {
		return nil, fmt.Errorf("%s.%s is an alias; register the type it stands for, spelled as TypeRef spells it", sp.pkg, sp.name)
	}
	var params *types.TypeParamList // a nil list has length 0
	if origin, named := tn.Type().(*types.Named); named {
		params = origin.TypeParams()
	}
	if n := params.Len(); n != len(sp.args) {
		return nil, fmt.Errorf("%s.%s has %d type parameters, not %d", sp.pkg, sp.name, n, len(sp.args))
	}
	args := make([]types.Type, len(sp.args))
	for i := range sp.args {
		arg, err := e.instantiate(&sp.args[i])
		if err != nil {
			return nil, err
		}
		args[i] = arg
	}
	t, err := types.Instantiate(nil, tn.Type(), args, true)
	if err != nil {
		return nil, fmt.Errorf("instantiate %s: %w", sp.text(), err)
	}
	return t, nil
}
