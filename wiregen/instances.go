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

// eachType calls fn on every Type the registry names outside Enums, union
// payloads last in case order, so fn can rewrite it.
func (g *generator) eachType(fn func(*Type)) {
	slots := make([]*Type, 0, 1+len(g.Types)+5*len(g.endpoints)+len(g.Events)+len(g.Unions))
	slots = append(slots, &g.errorEnvelope)
	for i := range g.Types {
		slots = append(slots, &g.Types[i])
	}
	for i := range g.endpoints {
		e := &g.endpoints[i]
		slots = append(slots, &e.Params, &e.Query, &e.Request)
		for j := range e.Successes {
			slots = append(slots, &e.Successes[j].Response)
		}
		for j := range e.Errors {
			slots = append(slots, &e.Errors[j].detail)
		}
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

// nameOf is the TS name s generates under, which every table keys it by: its
// TSNames entry, else its declared name joined by '_' with each type
// argument's TS name (docs/type-mapping.md "Generic types").
func (g *generator) nameOf(s *typeSpelling) string {
	if name, ok := g.renames[s.text()]; ok {
		return name
	}
	parts := make([]string, 0, 1+len(s.args))
	parts = append(parts, s.name)
	for i := range s.args {
		parts = append(parts, g.nameOf(&s.args[i]))
	}
	return strings.Join(parts, "_")
}

// enumName is the TS name of the enum wt registers.
func (g *generator) enumName(wt Type) string {
	return g.nameOf(&typeSpelling{pkg: wt.PkgPath, name: wt.Name})
}

// readTSNames keys Registry.TSNames by Go spelling into renames, refusing a
// key naming no package-level type, a type named twice, and a name a
// registered Go type could not take: one that is no identifier or, when TS
// files are written, one TypeScript reserves.
func (g *generator) readTSNames() error {
	g.renames = make(map[string]string, len(g.TSNames))
	keys := slices.SortedFunc(maps.Keys(g.TSNames), func(a, b Type) int {
		return cmp.Or(strings.Compare(a.PkgPath, b.PkgPath), strings.Compare(a.Name, b.Name))
	})
	for _, wt := range keys {
		if wt.PkgPath == "" || wt.Name == "" {
			return fmt.Errorf("wiregen: TSNames key %q names no package-level type; key it by TypeRef of a named type", wt.Name)
		}
		sp, err := spellingOfType(wt)
		if err != nil {
			return err
		}
		full, name := sp.text(), g.TSNames[wt]
		switch _, dup := g.renames[full]; {
		case dup:
			return fmt.Errorf("wiregen: TSNames names %s twice", full)
		case !token.IsIdentifier(name):
			return fmt.Errorf("wiregen: TSNames gives %s the name %q, which is not an identifier", full, name)
		case g.o.tsDir != "" && tsReservedWords[name]:
			return fmt.Errorf("wiregen: TSNames gives %s the name %q, which TypeScript reserves", full, name)
		}
		g.renames[full] = name
	}
	return nil
}

// nameTypes renames every type the registry names outside Enums to its TS
// name, records the Go spelling of each type and enum whose TS name is not
// its declared one, and refuses two types or enums taking one TS name.
// registerName refuses a Type with no package or name, so one is skipped.
func (g *generator) nameTypes() error {
	g.spellings = map[string]typeSpelling{}
	c := typeClaims{g: g, held: map[string]typeClaim{}}
	g.eachType(func(wt *Type) {
		if c.err != nil || wt.PkgPath == "" || wt.Name == "" {
			return
		}
		sp, err := spellingOfType(*wt)
		if err != nil {
			c.err = err
			return
		}
		wt.Name = c.claim("type", &sp)
	})
	for _, ref := range g.Enums {
		if ref.Type.PkgPath != "" && ref.Type.Name != "" {
			c.claim("enum", &typeSpelling{pkg: ref.Type.PkgPath, name: ref.Type.Name})
		}
	}
	return c.err
}

// typeClaims holds each TS name nameTypes gave, and the first refusal.
type typeClaims struct {
	err  error
	g    *generator
	held map[string]typeClaim
}

// typeClaim is the type or enum holding a TS name, by kind and Go spelling.
type typeClaim struct {
	kind string
	text string
}

// claim gives sp its TS name, refusing a name another Go type holds.
func (c *typeClaims) claim(kind string, sp *typeSpelling) string {
	name := c.g.nameOf(sp)
	if prev, taken := c.held[name]; taken {
		if c.err == nil && prev.text != sp.text() {
			c.err = identCollision(prev.kind+" "+prev.text, kind+" "+sp.text(), name)
		}
		return name
	}
	c.held[name] = typeClaim{kind: kind, text: sp.text()}
	if name != sp.name || len(sp.args) > 0 {
		c.g.spellings[name] = *sp
	}
	return name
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
	registered := make(map[string]bool, len(g.typeNames)+len(g.enums))
	for name, pkg := range g.typeNames {
		registered[g.goName(Type{PkgPath: pkg, Name: name})] = true
	}
	for name, def := range g.enums {
		registered[g.goName(Type{PkgPath: def.pkgPath, Name: name})] = true
	}
	for _, full := range slices.Sorted(maps.Keys(g.renames)) {
		if !registered[full] {
			return fmt.Errorf("wiregen: TSNames renames %s, which is not a registered type or enum", full)
		}
	}
	return nil
}

// isRegisteredType reports whether s is the registered type its TS name
// keys: a declared type is never an instantiation or a renamed type sharing
// its name.
func (g *generator) isRegisteredType(s *typeSpelling) bool {
	name := g.nameOf(s)
	pkg, ok := g.typeNames[name]
	if sp, spelled := g.spellings[name]; spelled {
		return ok && sp.text() == s.text()
	}
	return ok && len(s.args) == 0 && pkg == s.pkg
}

// registeredEnum is the TS name of the registered enum t is, if it is one.
func (g *generator) registeredEnum(t *types.Named) (string, bool) {
	sp, ok := spellingOf(t)
	if !ok || len(sp.args) > 0 {
		return "", false
	}
	name := g.nameOf(&sp)
	def, ok := g.enums[name]
	return name, ok && g.goName(Type{PkgPath: def.pkgPath, Name: name}) == sp.text()
}

// namedRef is the name a value of named type t is keyed by, its Go spelling
// for an error, and whether it is a registered type.
func (g *generator) namedRef(t *types.Named) (name, full string, registered bool) {
	sp, ok := spellingOf(t)
	if !ok {
		return "", types.TypeString(t, nil), false
	}
	return g.nameOf(&sp), sp.text(), g.isRegisteredType(&sp)
}

// goName spells registered type or enum wt, keyed by its TS name, in Go for
// an error: an instantiation with its type arguments, else importpath.Name.
func (g *generator) goName(wt Type) string {
	if sp, ok := g.spellings[wt.Name]; ok {
		return sp.text()
	}
	return wt.PkgPath + "." + wt.Name
}

func (g *generator) typeLabel(name string) string {
	return "type " + g.goName(Type{PkgPath: g.typeNames[name], Name: name})
}

func (g *generator) enumLabel(name string) string {
	return "enum " + g.goName(Type{PkgPath: g.enums[name].pkgPath, Name: name})
}

// declaration is the Go type declaration registered type or enum wt, keyed
// by its TS name, reads its fields from: an instantiation's origin, else
// the type its TS name stands for.
func (g *generator) declaration(wt Type) Type {
	if sp, ok := g.spellings[wt.Name]; ok {
		return Type{PkgPath: sp.pkg, Name: sp.name}
	}
	return wt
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
