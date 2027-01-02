package wiregen

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"math"
	"math/big"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cplieger/go/core/jsonx"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/jsonshape"
	"golang.org/x/tools/go/gcexportdata"
	"golang.org/x/tools/go/packages"
)

// typeInfo holds resolved type data extracted from AST.
type typeInfo struct {
	Union *unionInfo // set when Registry.Unions declares this type
	// Map is set for a named map type (type X map[K]V): the plan of
	// map[K]V as an inline map field, its Elem the plan of V. Such a type has
	// no Fields; a field of type X references it by name (fieldInfo.mapRef).
	Map *fieldInfo
	// decl is the declared type, whose closed sets and bounds typeRules
	// judges.
	decl types.Type
	// Type is the registered type ti plans, and Name its TS name.
	Type   Type
	Name   string
	Doc    string
	Fields []fieldInfo
	// InRefusals are why the generator refuses the type itself wherever a
	// request reaches it: the client sends the form encoding/json writes,
	// and the type's reader need not read that form back (a policy, since
	// such a reader may happen to).
	InRefusals []string
	// ownReader marks a type with a reader of its own: inRefusals then
	// reports only the reasons stored on the type itself.
	ownReader bool
}

// fieldInfo is one field's wire plan, decided once from encoding/json's
// rules; every emitter reads it and none re-derives a rule.
type fieldInfo struct {
	// Elem is a slice's element or a map's value, planned like a field.
	Elem   *fieldInfo
	Bounds *bounds // from the field type's bound methods; nil: none
	// KeyRange is a decimal map key's range as decimal text
	// (jsonshape.KeyDecimal), its kind's narrowed by the key type's Range,
	// and KeyPattern the decimal grammar of the key's sign; nil and "" for a
	// key named by its string or its text.
	KeyRange   *[2]string
	KeyPattern string
	// KeyText is a text key's domain as a string value (keyText), nil for a
	// key with none.
	KeyText *fieldInfo
	// IntRange is an integer value's Go kind range, a uint64's top held at
	// the int64 one; checkedBounds narrows it by a declared Range.
	IntRange *[2]int64
	// Quoted is the field as planned without its ,string option: the scalar
	// a path or query value carries, since the binder parses it unquoted.
	Quoted *fieldInfo
	// Refusals are why this field cannot cross the wire. Generate's error
	// lists those of a registered type's fields and map, an element's and a
	// map value's through inheritRefusals; a copy's (a union case's, a typed
	// payload's, Quoted) are never read.
	Refusals []string
	WireName string
	GoName   string // the Go selector a refusal's path names, through embeds
	TSType   string
	Doc      string // JSDoc for the field
	Const    string // the one value a wiregen const tag pins; "" for none
	// Ref is the registered struct, named map or enum a value names, and
	// RefName its TS name.
	Ref     Type
	RefName string
	// TextRefusal is why the generator refuses this value as a path or query
	// argument or a query list's item, which the binder reads through
	// UnmarshalText (instantRefusal); "" for none.
	TextRefusal string
	// InRefusals are why the generator refuses this field only in a type a
	// request carries: its type's reader need not read the form the
	// client sends, the one encoding/json writes, or holds it to a grammar
	// the plan misses (instantRefusal).
	InRefusals []string
	// OutRefusals are why the generator refuses this field only in a type
	// an answer carries: httpwire's binder holds what its type's writer
	// writes to a grammar the plan misses (instantRefusal).
	OutRefusals []string
	// Ptrs counts the pointer levels above the value, each of which can be
	// nil. presence.go derives every null and absence rule from it.
	Ptrs int
	Kind wireKind
	// Omittable: encoding/json leaves the key out of an empty value
	// (omitzero, or omitempty on a kind it can find empty).
	Omittable bool
	// ViaEmbedPtr: promoted through an embedded pointer, whose fields
	// encoding/json skips when it is nil.
	ViaEmbedPtr bool
	// Untrusted is the document's sentence on a text that others have written.
	Untrusted string
	// Format is the document's format of a text, "" for none.
	Format string
	// Secret: an httpwire.Secret, or a type that embeds one.
	Secret bool
	// RawNull: raw JSON typed as another shape (a union payload), whose bytes
	// can be JSON null, which no omit option drops.
	RawNull bool
	// CaseRequired: a union case's copy of a field its Required lists;
	// presence.go derives its rules.
	CaseRequired bool
	// Null: an httpwire.Null of the value, whose null is a value in both
	// directions; presence.go derives its rules.
	Null bool
	// Float is a float's width in bits, which httpwire's binder parses it
	// at; 0 for a json.Number, whose text it holds to the number grammar.
	Float int
}

// wireKind is the one wire form encoding/json gives a value.
type wireKind uint8

const (
	kindNone wireKind = iota // no wire shape a client can hold; Refusals say why
	kindString
	kindNumber // a float, or json.Number
	kindInt
	kindUint
	kindBool
	kindQuoted // the ,string option: text holding the scalar's JSON encoding
	kindBytes  // base64 text
	kindTime   // RFC 3339 text
	kindRaw    // any JSON value
	kindEnum
	kindStruct // a registered struct
	kindSlice
	kindMap
)

// refuse records why fi cannot cross the wire. fi keeps the shape it was
// planned as, which every later check reads.
func (fi *fieldInfo) refuse(reason string) {
	fi.Refusals = append(fi.Refusals, reason)
}

// astEngine loads Go packages and resolves type information from source.
type astEngine struct {
	byType map[Type]*typeInfo
	pkgs   map[string]*packages.Package
	// expanding holds the named slices and scalars being planned inline, so
	// one that reaches itself is refused rather than expanded without end.
	expanding map[string]bool
	// keys are the struct types the member selection has read, each its
	// handle there (typeKey).
	keys  []types.Type
	gen   *generator
	forms *inputs // requestForms' answer, once types are planned
	draws *draws  // the arbitrary model (planDraws)
	// ends maps each union form's model entry to its end case (rankEnds).
	ends map[string]int
	// generic holds each method with type parameters refuseGeneric refused,
	// so a declaration is refused once whatever reaches it.
	generic map[*types.Func]bool
	// sizes is the target's, from the loaded packages: int, uint and
	// uintptr are 32 or 64 bits by GOARCH.
	sizes types.Sizes
	// types are every registered and reached type, sorted by TS name.
	types []*typeInfo
	// unions are the registered unions resolveUnions installed, in order.
	unions   []*Union
	refusals []string
	// offers holds each struct of an httpwire.Offers met, which is planned as
	// the list it is on the wire (planOffers).
	offers map[Type]bool
	// drawing is set while a union case's member is planned for its draws
	// alone (planCaseMember): a type that would join the registry is refused.
	drawing bool
}

// requestForms answers the TS request forms of the planned types.
func (e *astEngine) requestForms() *inputs {
	if e.forms == nil {
		e.forms = newInputs(e)
	}
	return e.forms
}

func newASTEngine(ctx context.Context, g *generator) (*astEngine, error) {
	e := &astEngine{gen: g, byType: make(map[Type]*typeInfo), expanding: make(map[string]bool), draws: &draws{}, generic: map[*types.Func]bool{}}

	pkgPaths := g.rootPackages()
	if len(pkgPaths) == 0 {
		return e, nil
	}

	pkgs, err := loadPackages(ctx, pkgPaths)
	if err != nil {
		// go/packages formats a driver failure into a fresh error without %w,
		// so a cancelled load loses context.Canceled from the chain on most
		// runs (measured: 13 of 20 on go1.27.0 + x/tools v0.49.0, the other 7
		// coming back from Load's own pre-check with the sentinel intact).
		// Report the cancellation cause when there is one, so a caller with a
		// deadline can tell "you ran out of time" from "your packages are
		// broken" with errors.Is instead of a substring match on the message.
		if cause := context.Cause(ctx); cause != nil {
			return nil, fmt.Errorf("wiregen: load packages: %w", cause)
		}
		return nil, fmt.Errorf("wiregen: load packages: %w", err)
	}
	if err := packagesError(pkgs, pkgPaths); err != nil {
		return nil, err
	}
	if e.sizes = pkgs[0].TypesSizes; e.sizes == nil {
		return nil, errors.New("wiregen: load packages: go/packages knows no type sizes for the target; set GOARCH to an architecture the gc compiler supports")
	}
	allPkgs := indexPackages(pkgs)
	e.pkgs = allPkgs
	if err := e.discoverEnums(); err != nil {
		return nil, err
	}

	if err := e.resolvePending(); err != nil {
		return nil, err
	}
	// A union that does not fit its type is reported beside every other
	// reason and left uninstalled, so the passes after it read only the
	// installed ones.
	unionsErr := e.resolveUnions()
	used := e.usedDirections()
	errs := []error{unionsErr, e.checkUnionQuoting(used), e.planDraws(), e.rankEnds(), e.checkURLArguments()}
	e.typeRules(used)
	e.refuseBySide(used)
	if len(e.refusals) > 0 {
		slices.Sort(e.refusals)
		errs = append(errs, fmt.Errorf("wiregen: %d reason(s) a field or type cannot cross the wire with a checked shape:\n  %s",
			len(e.refusals), strings.Join(e.refusals, "\n  ")))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	// Sort by TS name for deterministic output, and by Go name among two
	// types claimTypeIdents refuses for sharing one.
	slices.SortFunc(e.types, func(a, b *typeInfo) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), compareTypes(a.Type, b.Type))
	})
	return e, nil
}

// resolvePending resolves every type in Types not yet resolved, in order:
// resolving one appends each type its fields reach to Types.
func (e *astEngine) resolvePending() error {
	for len(e.types) < len(e.gen.Types) {
		wt := e.gen.Types[len(e.types)]
		ti, err := e.resolveType(wt, e.pkgs)
		if err != nil {
			return err
		}
		e.byType[wt] = ti
		e.types = append(e.types, ti)
	}
	return nil
}

// refuseBySide refuses, in each type used reaches, the reasons of the side
// it crosses on: InRefusals where a request body carries it (an endpoint's
// Request type, or one it reaches; Params and Query are read from URL text,
// which no JSON reader takes), OutRefusals where an answer or the error
// envelope does.
func (e *astEngine) refuseBySide(used map[Type]map[direction]bool) {
	for _, ti := range e.types {
		if used[ti.Type][dirRequest] {
			e.refusals = append(e.refusals, ti.inRefusals(goName(ti.Type))...)
		}
		if used[ti.Type][dirResponse] {
			e.refusals = append(e.refusals, ti.outRefusals(goName(ti.Type))...)
		}
	}
}

// usedDirections returns the directions each type's component is emitted
// in: those it is reached in from the endpoints' bodies, events and the
// error envelope's fields, then the response form of every other type that
// is not only an endpoint's parameters, which become parameters instead.
// Every error response refers to the envelope. The walk visits every field of each form it emits, so
// every $ref resolves.
func (e *astEngine) usedDirections() map[Type]map[direction]bool {
	used := map[Type]map[direction]bool{}
	params := map[Type]bool{}
	for i := range e.gen.endpoints {
		ep := &e.gen.endpoints[i]
		e.reach(used, ep.Request, dirRequest)
		for _, s := range ep.Successes {
			e.reach(used, s.Response, dirResponse)
		}
		for _, er := range ep.Errors {
			e.reach(used, er.detail, dirResponse)
		}
		params[ep.Params.named()], params[ep.Query.named()] = true, true
	}
	for _, ev := range e.gen.Events {
		e.reach(used, ev.Data, dirResponse)
	}
	e.reach(used, e.gen.errorEnvelope, dirResponse)
	for _, wt := range e.gen.Types {
		if len(used[wt]) == 0 && !params[wt] {
			e.reach(used, wt, dirResponse)
		}
	}
	return used
}

// inRefusals lists why the generator refuses ti in a request, each
// prefixed with the field's path under name, or name alone for the type
// itself or a named map's value.
func (ti *typeInfo) inRefusals(name string) []string {
	out := make([]string, 0, len(ti.InRefusals))
	for _, why := range ti.InRefusals {
		out = append(out, name+": "+why+", and a request carries it")
	}
	if ti.ownReader {
		return out
	}
	for i := range ti.Fields {
		f := &ti.Fields[i]
		for _, why := range f.InRefusals {
			out = append(out, name+"."+f.GoName+": "+why+", and a request carries it")
		}
	}
	if ti.Map != nil {
		for _, why := range ti.Map.InRefusals {
			out = append(out, name+": "+why+", and a request carries it")
		}
	}
	return out
}

// outRefusals lists why the generator refuses ti in an answer, each
// prefixed with the field's path under name, or name alone for a named
// map's value. A registered type with a writer of its own is refused for it
// wherever it crosses (resolveType).
func (ti *typeInfo) outRefusals(name string) []string {
	var out []string
	for i := range ti.Fields {
		f := &ti.Fields[i]
		for _, why := range f.OutRefusals {
			out = append(out, name+"."+f.GoName+": "+why+", and an answer carries it")
		}
	}
	if ti.Map != nil {
		for _, why := range ti.Map.OutRefusals {
			out = append(out, name+": "+why+", and an answer carries it")
		}
	}
	return out
}

// reach records in used that wt, and every registered type its fields reach,
// crosses in direction d.
func (e *astEngine) reach(used map[Type]map[direction]bool, wt Type, d direction) {
	wt = wt.named()
	if wt == (Type{}) || used[wt][d] {
		return
	}
	if used[wt] == nil {
		used[wt] = map[direction]bool{}
	}
	used[wt][d] = true
	e.reachFields(used, wt, d)
}

// reachFields records in used every registered type wt's fields reach, in
// direction d.
func (e *astEngine) reachFields(used map[Type]map[direction]bool, wt Type, d direction) {
	if wt == (Type{}) {
		return
	}
	for _, top := range e.byType[wt.named()].graphFields() {
		for f := top; f != nil; f = f.Elem {
			if f.Kind == kindStruct || f.mapRef() {
				e.reach(used, f.Ref, d)
			}
		}
	}
}

// rootPackages returns the packages of every registered type and enum, in
// first-registration order, then those an instantiation's arguments name,
// a type's or an enum's.
func (g *generator) rootPackages() []string {
	var paths []string
	seen := map[string]bool{}
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	for _, wt := range g.Types {
		add(wt.PkgPath)
	}
	for _, ref := range g.Enums {
		add(ref.Type.PkgPath)
	}
	// An instantiation's origin package need not import its arguments'.
	var addArgs func(sp *typeSpelling)
	addArgs = func(sp *typeSpelling) {
		for i := range sp.args {
			add(sp.args[i].pkg)
			addArgs(&sp.args[i])
		}
	}
	instances := slices.Clone(g.Types)
	for _, ref := range g.Enums {
		instances = append(instances, ref.Type)
	}
	for _, wt := range instances {
		if sp, generic, err := parseInstance(wt); generic && err == nil {
			addArgs(&sp)
		}
	}
	return paths
}

// loadPackages loads paths and every module package they import, and
// type-checks them from source against every other package's export data:
// the engine reads syntax (field docs, Bounds bodies) only of those
// packages, and type-checking the standard library from source doubled each
// load's time and multiplied its memory tenfold. The engine only reads what
// it returns, which lets a test binary share one load across tests.
var loadPackages = func(ctx context.Context, paths []string) ([]*packages.Package, error) {
	cfg := loadConfig(ctx, packages.NeedName|packages.NeedImports|packages.NeedDeps|packages.NeedModule)
	graph, err := packages.Load(cfg, paths...)
	if err != nil {
		return nil, err
	}
	roots := slices.Clone(paths)
	packages.Visit(graph, nil, func(p *packages.Package) {
		if p.Module != nil && !slices.Contains(roots, p.PkgPath) {
			roots = append(roots, p.PkgPath)
		}
	})
	pkgs, err := packages.Load(loadConfig(ctx, packages.NeedSyntax|packages.NeedFiles|packages.NeedExportFile|
		packages.NeedName|packages.NeedImports|packages.NeedTypesSizes|packages.NeedModule), roots...)
	if err != nil {
		return nil, err
	}
	return pkgs, checkPackages(ctx, pkgs)
}

// checkPackages type-checks the parsed roots, each root's imports before it,
// through one package map: a root is its own check's package, and any other
// package is read from the export data go list wrote, so export data naming a
// root resolves to it and every type has one identity.
func checkPackages(ctx context.Context, roots []*packages.Package) error {
	if len(roots) == 0 {
		return nil // packagesError reports each missing root
	}
	isRoot := make(map[*packages.Package]bool, len(roots))
	for _, p := range roots {
		isRoot[p] = true
	}
	ex := &exportReader{fset: roots[0].Fset, files: make(map[string]string), known: make(map[string]*types.Package)}
	var order []*packages.Package
	packages.Visit(roots, nil, func(p *packages.Package) {
		ex.files[p.PkgPath] = p.ExportFile
		if isRoot[p] {
			order = append(order, p)
		}
	})
	// One root at a time: concurrent checks sharing export-data types race
	// inside go/types in Go 1.27.5 (https://go.dev/issue/81122).
	for _, p := range order {
		if err := ctx.Err(); err != nil {
			return err
		}
		p.Types = types.NewPackage(p.PkgPath, p.Name)
		ex.known[p.PkgPath] = p.Types
		checkPackage(p, ex)
	}
	return nil
}

// exportReader reads packages from go list's export files into one package
// map, which also holds every root checked from source.
type exportReader struct {
	fset  *token.FileSet
	files map[string]string // export file by package path
	known map[string]*types.Package
}

func (ex *exportReader) read(path string) (*types.Package, error) {
	if pkg := ex.known[path]; pkg != nil && pkg.Complete() {
		return pkg, nil
	}
	if ex.files[path] == "" {
		return nil, fmt.Errorf("go list wrote no export data for %s", path)
	}
	f, err := os.Open(ex.files[path])
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// Go 1.27's go list -export writes an archive, which only NewReader opens.
	r, err := gcexportdata.NewReader(f) //nolint:staticcheck // see above
	if err != nil {
		return nil, fmt.Errorf("export data for %s: %w", path, err)
	}
	return gcexportdata.Read(r, ex.fset, ex.known, path)
}

// importer answers p's imports: a package already typed (a root, or one read
// before) as it is, any other from export data.
func (ex *exportReader) importer(p *packages.Package) types.Importer {
	return importerFunc(func(path string) (*types.Package, error) {
		if path == "unsafe" {
			return types.Unsafe, nil
		}
		imp := p.Imports[path]
		if imp == nil {
			return nil, fmt.Errorf("no metadata for %s", path)
		}
		if imp.Types == nil {
			t, err := ex.read(imp.PkgPath)
			if err != nil {
				return nil, err
			}
			imp.Types = t
		}
		return imp.Types, nil
	})
}

// checkPackage type-checks p's syntax into p.Types, which the caller creates
// and registers, and p.TypesInfo, reporting each type error in p.Errors as
// go/packages does.
func checkPackage(p *packages.Package, ex *exportReader) {
	conf := &types.Config{
		Importer: ex.importer(p),
		Sizes:    p.TypesSizes,
		Error: func(err error) {
			if te, ok := errors.AsType[types.Error](err); ok {
				p.TypeErrors = append(p.TypeErrors, te)
				p.Errors = append(p.Errors, packages.Error{Pos: te.Fset.Position(te.Pos).String(), Msg: te.Msg, Kind: packages.TypeError})
			}
		},
	}
	if p.Module != nil && p.Module.GoVersion != "" {
		conf.GoVersion = "go" + p.Module.GoVersion
	}
	p.TypesInfo = &types.Info{
		Types:        make(map[ast.Expr]types.TypeAndValue),
		Defs:         make(map[*ast.Ident]types.Object),
		Uses:         make(map[*ast.Ident]types.Object),
		Implicits:    make(map[ast.Node]types.Object),
		Instances:    make(map[*ast.Ident]types.Instance),
		Scopes:       make(map[ast.Node]*types.Scope),
		Selections:   make(map[*ast.SelectorExpr]*types.Selection),
		FileVersions: make(map[*ast.File]string),
	}
	if err := types.NewChecker(conf, p.Fset, p.Types, p.TypesInfo).Files(p.Syntax); err != nil && len(p.Errors) == 0 {
		p.Errors = append(p.Errors, packages.Error{Pos: "-", Msg: err.Error(), Kind: packages.UnknownError})
	}
	p.IllTyped = len(p.Errors) > 0
	for _, imp := range p.Imports {
		p.IllTyped = p.IllTyped || imp.IllTyped
	}
}

type importerFunc func(path string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }

// loadConfig is the go/packages config used to load the registered packages
// with CGO disabled. ctx bounds the load, which runs the go command as a
// subprocess: cancelling it aborts the load rather than leaving the caller
// with no way to stop it.
func loadConfig(ctx context.Context, mode packages.LoadMode) *packages.Config {
	return &packages.Config{Context: ctx, Mode: mode, Env: append(defaultEnv(), "CGO_ENABLED=0")}
}

// packagesError aggregates every load/type error reported across the graph
// rooted at pkgs, so a consumer fixes them in one run; with none, it reports
// each requested root the load did not return or could not type-check. An
// export-data load can answer a failed go list with no packages and a nil
// error (https://github.com/golang/go/issues/83189).
func packagesError(pkgs []*packages.Package, roots []string) error {
	var errs []error
	packages.Visit(pkgs, func(pkg *packages.Package) bool {
		for _, e := range pkg.Errors {
			msg := e.Msg
			if e.Pos != "" {
				msg = e.Pos + ": " + e.Msg
			}
			errs = append(errs, fmt.Errorf("wiregen: package %s: %s", pkg.PkgPath, msg))
		}
		return true
	}, nil)
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	for _, root := range roots {
		i := slices.IndexFunc(pkgs, func(p *packages.Package) bool { return p.PkgPath == root })
		switch {
		case i < 0:
			errs = append(errs, fmt.Errorf("wiregen: package %s: the load returned no package", root))
		case pkgs[i].IllTyped:
			errs = append(errs, fmt.Errorf("wiregen: package %s: type-checking failed with no error reported", root))
		}
	}
	return errors.Join(errs...)
}

// indexPackages returns every package in the import graph rooted at pkgs,
// keyed by import path, so embedded/cross-package field types resolve.
func indexPackages(pkgs []*packages.Package) map[string]*packages.Package {
	all := make(map[string]*packages.Package)
	var visit func(*packages.Package)
	visit = func(p *packages.Package) {
		if _, ok := all[p.PkgPath]; ok {
			return
		}
		all[p.PkgPath] = p
		for _, imp := range p.Imports {
			visit(imp)
		}
	}
	for _, pkg := range pkgs {
		visit(pkg)
	}
	return all
}

// discoverEnums fills each registered enum's members from its Values and
// its constants from its own package, reporting every enum it cannot
// resolve.
func (e *astEngine) discoverEnums() error {
	g := e.gen
	var errs []error
	for _, ref := range g.Enums {
		def, err := e.enumMembers(ref)
		if err != nil {
			errs = append(errs, fmt.Errorf("wiregen: enum %s.%s: %w", ref.Type.PkgPath, ref.Type.Name, err))
			continue
		}
		g.enums[ref.Type.named()] = def
	}
	return errors.Join(errs...)
}

// enumValues returns the members wt's Values lists, the one source the
// binder also reads: on the value receiver, each listed once, at least one.
func enumValues(wt Type) ([]string, error) {
	if wt.rt == nil {
		return nil, errors.New("its Type names no Go type to call Values on; name it with TypeRef or TypeOf")
	}
	values, ok := httpwire.EnumValues(wt.rt)
	if !ok {
		return nil, errors.New("has no Values() []string on the value receiver listing its members, which the document, the client and httpwire's binder read")
	}
	if len(values) == 0 {
		return nil, errors.New("has Values listing no member")
	}
	seen := map[string]int{}
	for i, v := range values {
		if j, dup := seen[v]; dup {
			return nil, fmt.Errorf("has Values listing one member at positions %d and %d", j, i)
		}
		seen[v] = i
	}
	return values, nil
}

// enumMembers returns ref's members, its Values, and the Go constants of
// exactly ref's type in its package whose wire names, each its value or
// the name ref.Wire gives it, are among them, in declaration order.
func (e *astEngine) enumMembers(ref EnumRef) (def enumDef, err error) {
	pkg := e.pkgs[ref.Type.PkgPath]
	if pkg == nil || pkg.Types == nil {
		return def, errors.New("package not loaded")
	}
	t, err := e.enumType(pkg, ref.Type)
	if err != nil {
		return def, err
	}
	if kindErr := checkEnumKind(ref, t); kindErr != nil {
		return def, kindErr
	}
	var generic []string
	for _, d := range genericDeclarations(t, valueNames) {
		generic = append(generic, d.why())
	}
	if len(generic) > 0 {
		return def, errors.New(strings.Join(generic, "; "))
	}
	if _, cases := closedSets(t); cases != nil {
		return def, errors.New("declares Cases() (string, map[string]reflect.Type), the cases httpwire's binder holds a union to, and wiregen refuses it on an enum; drop Cases, or declare the union on a struct type of its own")
	}
	if def.values, err = enumValues(ref.Type); err != nil {
		return def, err
	}
	b, why := e.enumRules(t, def.values)
	if len(why) > 0 {
		return def, errors.New(strings.Join(why, "; "))
	}
	if def.open = httpwire.EnumOpen(ref.Type.rt); def.open {
		if b == nil || b.maxBytes == 0 {
			return def, errors.New("has Open and no Bytes, which bounds a value its Values lacks; declare Bytes")
		}
		def.bounds = b
	}
	def.consts, err = memberNames(ref, typedConsts(pkg, t), def.values)
	return def, err
}

// enumRules says why enum type t, whose members values lists, declares a
// rule its text does not take, or lists a member its Bytes refuses or that
// is no UTF-8 text, as httpwire's binder holds an answer's text. Each member
// is named by its position, never its value. It answers t's bounds too.
func (e *astEngine) enumRules(t types.Type, values []string) (b *bounds, why []string) {
	n, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return nil, nil
	}
	b, why = e.declaredBounds(n, crossText, false)
	for i, v := range values {
		switch {
		case !utf8.ValidString(v):
			why = append(why, fmt.Sprintf("has Values listing a member at position %d that is no UTF-8 text", i))
		case b != nil && b.maxBytes > 0 && (len(v) < b.minBytes || len(v) > b.maxBytes):
			why = append(why, fmt.Sprintf("has Values listing a member at position %d of %d bytes, outside its Bytes %d to %d", i, len(v), b.minBytes, b.maxBytes))
		}
	}
	return b, why
}

// enumType is the type wt names in pkg: a declared type, or an
// instantiation built from its generic origin and its arguments, each
// from its own package, whose kind and constants Generate checks.
func (e *astEngine) enumType(pkg *packages.Package, wt Type) (types.Type, error) {
	if sp, generic, err := parseInstance(wt); generic {
		if err != nil {
			return nil, err
		}
		return e.instantiate(&sp)
	}
	tn, ok := pkg.Types.Scope().Lookup(wt.Name).(*types.TypeName)
	if !ok {
		return nil, errors.New("no such type")
	}
	return tn.Type(), nil
}

// checkEnumKind rejects an enum type whose kind ref cannot name, or that
// encoding/json writes through another method than the one naming its
// members: a string enum names them by value and has no writer, an integer
// enum names them through Wire, which TextEnum takes from its value's
// MarshalText.
func checkEnumKind(ref EnumRef, t types.Type) error {
	basic, ok := t.Underlying().(*types.Basic)
	switch {
	case ok && basic.Info()&types.IsString != 0:
		if ref.Wire != nil {
			return errors.New("a string enum names its members by value; Wire is for an integer enum")
		}
	case ok && basic.Info()&types.IsInteger != 0:
		if ref.Wire == nil {
			return errors.New("an integer enum needs Wire to name its members; register it with TextEnum")
		}
	default:
		return errors.New("an enum's underlying type must be a string or an integer")
	}
	return enumWriterRefusal(ref, t)
}

// enumWriterRefusal refuses an enum encoding/json writes through another
// method than the one naming its members: a string enum with any writer, an
// integer enum whose value's MarshalText is not its preferred writer.
func enumWriterRefusal(ref EnumRef, t types.Type) error {
	c, m := jsonCodecs(t), preferredMethod(t, jsonshape.SideWrite)
	switch {
	case ref.Wire == nil && c.Write != jsonshape.CodecKind:
		return errors.New("a string enum's members are its constants' values, but it " + codecWhy(c.Write) + "; drop the method")
	case ref.Wire != nil && c.Write == jsonshape.CodecKind:
		return errors.New("an integer enum needs MarshalText on its value, or encoding/json writes it as a number")
	case ref.Wire != nil && c.Write == jsonshape.CodecJSON:
		return errors.New("an integer enum is named by its MarshalText, but it " + codecWhy(c.Write))
	case ref.Wire != nil && m != jsonshape.MethodMarshalText:
		return errors.New("an integer enum is named by its MarshalText, but encoding/json writes it through " + string(m) + ", which need not spell it alike; drop " + string(m))
	case ref.Wire != nil && c.WriteNeedsAddress:
		return errors.New("an integer enum is named by its value's MarshalText, but its MarshalText is on the pointer alone; move it to a value receiver")
	}
	return nil
}

// memberNames lists the constants whose wire names values holds, a repeated
// value's included, skipping a constant Wire refuses, and rejects two values
// encoding alike, which no decoder could tell apart.
func memberNames(ref EnumRef, consts []*types.Const, values []string) (goNames []string, err error) {
	byName := map[string]string{}
	onWire := map[string]bool{} // by value: whether its first constant is
	for _, c := range consts {
		val := c.Val().ExactString()
		if wired, seen := onWire[val]; seen {
			if wired {
				goNames = append(goNames, c.Name())
			}
			continue
		}
		name, member, err := wireName(ref, c)
		if err != nil {
			return nil, err
		}
		member = member && slices.Contains(values, name)
		onWire[val] = member
		if !member {
			continue
		}
		if prev, dup := byName[name]; dup {
			return nil, fmt.Errorf("constants %s and %s encode alike", prev, c.Name())
		}
		byName[name] = c.Name()
		goNames = append(goNames, c.Name())
	}
	return goNames, nil
}

// typedConsts returns the constants of exactly type t declared in pkg, by
// physical file name, then offset. Raw token.Pos order would follow the order
// the file set took the files in, which go/packages leaves to concurrent
// parsing; a //line-adjusted position would follow whatever name the
// directive gives, an absolute one sorting differently by checkout directory.
func typedConsts(pkg *packages.Package, t types.Type) []*types.Const {
	scope := pkg.Types.Scope()
	var out []*types.Const
	for _, nm := range scope.Names() {
		if c, ok := scope.Lookup(nm).(*types.Const); ok && types.Identical(c.Type(), t) {
			out = append(out, c)
		}
	}
	slices.SortStableFunc(out, func(a, b *types.Const) int {
		pa, pb := pkg.Fset.PositionFor(a.Pos(), false), pkg.Fset.PositionFor(b.Pos(), false)
		return cmp.Or(cmp.Compare(pa.Filename, pb.Filename), cmp.Compare(pa.Offset, pb.Offset))
	})
	return out
}

// wireName names constant c of ref's type on the wire; member is false for a
// constant ref.Wire refuses, which encoding/json could not encode either.
func wireName(ref EnumRef, c *types.Const) (name string, member bool, err error) {
	if ref.Wire == nil {
		return constant.StringVal(c.Val()), true, nil
	}
	v, exact := constant.Uint64Val(c.Val())
	if !exact {
		return "", false, fmt.Errorf("constant %s is negative", c.Name())
	}
	name, werr := ref.Wire(v)
	return name, werr == nil, nil
}

// lookupType finds wt's struct or named map, setting exactly one of st and
// mp; an instantiation is built from its origin in pkg. A type an endpoint,
// event, union or the error envelope names is refused under that role, with no
// hint a role cannot use.
func (e *astEngine) lookupType(pkg *packages.Package, wt Type) (t types.Type, st *types.Struct, mp *types.Named, err error) {
	role, named := e.gen.typeRoles[wt]
	full := goName(wt)
	if sp, generic, _ := parseInstance(wt); generic {
		if t, err = e.instantiate(&sp); err != nil {
			if named {
				return nil, nil, nil, fmt.Errorf("wiregen: %s %s: %w", role, full, err)
			}
			return nil, nil, nil, fmt.Errorf("wiregen: registered type %s: %w", full, err)
		}
	} else if t, err = lookupDeclared(pkg, wt, role, named); err != nil {
		return nil, nil, nil, err
	}
	switch u := t.Underlying().(type) {
	case *types.Struct:
		return t, u, nil, nil
	case *types.Map:
		return t, nil, t.(*types.Named), nil //nolint:errcheck // lookupDeclared refuses an alias, so a defined type or an instantiation is left, which go/types gives as a *types.Named
	}
	if named {
		return nil, nil, nil, fmt.Errorf("wiregen: %s %s is not %s", role, full, roleShape(role))
	}
	return nil, nil, nil, fmt.Errorf("wiregen: registered type %s is not a struct or a map; register it as an enum with StringEnum or TextEnum, or register the struct or named map that holds it", full)
}

// lookupDeclared finds the type wt declares in pkg, refusing it under role
// when the registry names it in one.
func lookupDeclared(pkg *packages.Package, wt Type, role string, named bool) (types.Type, error) {
	obj := pkg.Types.Scope().Lookup(wt.Name)
	switch {
	case obj == nil && named:
		return nil, fmt.Errorf("wiregen: %s %s.%s is not found in its package", role, wt.PkgPath, wt.Name)
	case obj == nil:
		return nil, fmt.Errorf("wiregen: type %s not found in package %s", wt.Name, wt.PkgPath)
	}
	tn, ok := obj.(*types.TypeName)
	switch {
	case !ok && named:
		return nil, fmt.Errorf("wiregen: %s %s.%s is not a type", role, wt.PkgPath, wt.Name)
	case !ok:
		return nil, fmt.Errorf("wiregen: %s in %s is not a type", wt.Name, wt.PkgPath)
	}
	// TypeRef resolves an alias to the type it names, so only a hand-written
	// Type names one; registering it would emit the named type twice.
	if tn.IsAlias() {
		if named {
			return nil, fmt.Errorf("wiregen: %s %s.%s is an alias; name the type it stands for", role, wt.PkgPath, wt.Name)
		}
		return nil, fmt.Errorf("wiregen: registered type %s.%s is an alias; register the type it stands for", wt.PkgPath, wt.Name)
	}
	if n, ok := tn.Type().(*types.Named); ok && n.TypeParams().Len() > 0 {
		return nil, fmt.Errorf("wiregen: %s.%s is generic; register an instantiation of it, such as TypeRef[%s[T]]() for a T registered or builtin", wt.PkgPath, wt.Name, wt.Name)
	}
	return tn.Type(), nil
}

func (e *astEngine) resolveType(wt Type, allPkgs map[string]*packages.Package) (*typeInfo, error) {
	pkg, ok := allPkgs[wt.PkgPath]
	if !ok {
		return nil, fmt.Errorf("wiregen: package %q not loaded, and type %s needs it", wt.PkgPath, wt.Name)
	}

	t, st, mp, err := e.lookupType(pkg, wt)
	if err != nil {
		return nil, err
	}

	ti := &typeInfo{Type: wt, Name: e.gen.names[wt], decl: t}
	full := goName(wt)

	ti.Doc = commentToJSDoc(typeDoc(pkg, declaredName(wt)))
	if e.offers[wt] {
		e.planOffers(ti, st, pkg, allPkgs)
		return ti, nil
	}
	e.refuseGeneric(t, valueNames)
	c := jsonCodecs(t)
	ti.ownReader = c.Read != jsonshape.CodecKind
	// A type with a writer is refused for it below, and is written through
	// that method, so only one written by its kind is checked here.
	if why := plainReadRefusal(t, c.Read); why != "" && c.Write == jsonshape.CodecKind {
		ti.InRefusals = append(ti.InRefusals, why)
	}

	switch role := e.gen.typeRoles[wt]; {
	case c.Write != jsonshape.CodecKind && role != "":
		e.refusals = append(e.refusals, full+": is the "+role+", but "+codecWhy(c.Write)+"; drop the method")
	case c.Write != jsonshape.CodecKind:
		e.refusals = append(e.refusals, full+": is registered, but "+codecWhy(c.Write)+"; drop the method")
	}
	if mp != nil {
		e.resolveMapTypeInfo(ti, mp, full)
		return ti, nil
	}
	ti.Fields = e.resolveStructFields(t, st, pkg, allPkgs)
	for i := range ti.Fields {
		for _, why := range ti.Fields[i].Refusals {
			e.refusals = append(e.refusals, full+"."+ti.Fields[i].GoName+": "+why)
		}
	}

	return ti, nil
}

// typeRules refuses, for each registered type that crosses as JSON in a
// direction of used, a closed set it is not registered for, and each bound
// (Range, Bytes, Count, Set) it declares when encoding/json writes it by its
// kind: a struct or a map crosses as an object, which takes none, and no
// Untrusted or Format either. A type
// that is only an endpoint's Params or Query crosses as URL text, whose
// fields alone the binder reads.
func (e *astEngine) typeRules(used map[Type]map[direction]bool) {
	for _, ti := range e.types {
		if len(used[ti.Type]) == 0 {
			continue
		}
		why := e.closedSetRefusals(ti.decl, ti.Type.named())
		if n, ok := ti.decl.(*types.Named); ok && jsonCodecs(n).Write == jsonshape.CodecKind {
			_, w := e.declaredBounds(n, crossOther, false)
			why = append(why, w...)
			for _, method := range []string{methodUntrusted, methodFormat} {
				if _, _, w := e.wordOf(n, crossOther, method); w != "" {
					why = append(why, w)
				}
			}
		}
		for _, w := range why {
			e.refusals = append(e.refusals, goName(ti.Type)+": "+w)
		}
	}
}

// roleShape is what a type named by role must be: a struct for URL
// arguments and a union, which need fields, else a struct or a map.
func roleShape(role string) string {
	if role == "union type" || strings.HasSuffix(role, " "+roleParams+" type") || strings.HasSuffix(role, " "+roleQuery+" type") {
		return "a struct"
	}
	return "a struct or a map"
}

// roleParams, roleQuery and roleHeaders name an endpoint's argument types
// in errors.
const (
	roleParams  = "Params"
	roleQuery   = "Query"
	roleHeaders = "Headers"
)

// checkURLArguments refuses an endpoint whose Params or Query type is a map:
// URL arguments are a plain struct's fields, which the client's arguments and
// the document's parameters both read. Derive refuses a union there.
func (e *astEngine) checkURLArguments() error {
	for i := range e.gen.endpoints {
		ep := &e.gen.endpoints[i]
		for _, a := range []struct {
			role string
			wt   Type
		}{{roleParams, ep.Params}, {roleQuery, ep.Query}} {
			if a.wt == (Type{}) {
				continue
			}
			if e.byType[a.wt.named()].Map != nil {
				return fmt.Errorf("wiregen: endpoint %s %s type %s is a map; URL arguments are a plain struct's fields", ep.Name, a.role, a.wt.Name)
			}
		}
	}
	return nil
}

// resolveMapTypeInfo plans a named map type as an inline field of its
// underlying map would be planned, its Elem the plan of the value, and lists
// its refusals; typeRules judges the rules the type declares.
func (e *astEngine) resolveMapTypeInfo(ti *typeInfo, named *types.Named, full string) {
	fi := fieldInfo{}
	e.resolveInto(named.Underlying(), &fi, byValue)
	for _, why := range fi.Refusals {
		e.refusals = append(e.refusals, full+": "+why)
	}
	ti.Map = &fi
}

// resolveStructFields plans struct type t's JSON members, as httpwire
// selects them for its binder, in field order.
func (e *astEngine) resolveStructFields(t types.Type, st *types.Struct, pkg *packages.Package, allPkgs map[string]*packages.Package) []fieldInfo {
	members, _ := jsonshape.Select(e.typeKey(t), e.jsonFields)
	fields := make([]fieldInfo, 0, len(members))
	for _, m := range members {
		fields = append(fields, e.resolveMember(st, m, pkg, allPkgs))
	}
	return fields
}

// resolveMember plans member m of struct st: the field at the end of m's
// path, then each embedded field on the path that promotes it, innermost
// first.
func (e *astEngine) resolveMember(st *types.Struct, m jsonshape.Member, pkg *packages.Package, allPkgs map[string]*packages.Package) fieldInfo {
	type embed struct {
		f   *types.Var
		tag string
	}
	embeds := make([]embed, 0, len(m.Path)-1)
	for _, i := range m.Path[:len(m.Path)-1] {
		f := st.Field(i)
		target := types.Unalias(f.Type())
		if p, ok := target.(*types.Pointer); ok {
			target = types.Unalias(p.Elem())
		}
		embeds = append(embeds, embed{f, st.Tag(i)})
		// jsonshape.Select flattens a field only when it names a struct, as
		// itself or through an unnamed pointer.
		st, _ = target.Underlying().(*types.Struct)
	}
	leaf := m.Path[len(m.Path)-1]
	f := st.Field(leaf)
	fi := e.resolveNamedField(f, m, st.Tag(leaf), pkg, allPkgs)
	fi.ViaEmbedPtr = m.ViaPointer
	for _, em := range slices.Backward(embeds) {
		_, viaPtr := types.Unalias(em.f.Type()).(*types.Pointer)
		_, tagged := reflect.StructTag(em.tag).Lookup("wiregen")
		promote(&fi, em.f, viaPtr, tagged)
	}
	return fi
}

// embedOptionWhy is why a field the json embed option marks is refused.
const embedOptionWhy = "has the json embed option and no json name, which encoding/json versions read differently: the default Go 1.27 build flattens the field or reads the struct's unknown members into it, and classic encoding/json keeps it one member; embed the field or drop the option"

// embedOption reports whether struct tag tag gives no json name and has the
// embed option.
func embedOption(tag string) bool {
	name, opts, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
	return name == "" && slices.Contains(strings.Split(opts, ","), "embed")
}

// jsonFields lists struct type t's fields for jsonshape.Select, a
// struct a field names by its key, and refuses a field the embed option
// marks, whether or not it gives a member.
func (e *astEngine) jsonFields(t types.Type) []jsonshape.Field[types.Type] {
	// Select passes the root, a struct, and the structs fields flatten.
	st, _ := t.Underlying().(*types.Struct)
	out := make([]jsonshape.Field[types.Type], 0, st.NumFields())
	for i := range st.NumFields() {
		f := st.Field(i)
		jf := jsonshape.Field[types.Type]{Name: f.Name(), Tag: reflect.StructTag(st.Tag(i)), Exported: f.Exported(), Embedded: f.Anonymous(), Kind: reflectKind(f.Type())}
		target := types.Unalias(f.Type())
		switch u := target.Underlying().(type) {
		case *types.Pointer:
			target = types.Unalias(u.Elem())
			jf.Elem = reflectKind(target)
		case *types.Array:
			jf.Len = int(u.Len())
		}
		// encoding/json flattens a struct or an unnamed pointer to one.
		_, unnamed := types.Unalias(f.Type()).(*types.Pointer)
		if _, isStruct := target.Underlying().(*types.Struct); isStruct && (jf.Kind != reflect.Pointer || unnamed) {
			jf.Struct = e.typeKey(target)
		}
		jf.Codecs = jsonCodecs(target)
		if embedOption(st.Tag(i)) {
			e.refuseOnce(t.String() + "." + f.Name() + ": " + embedOptionWhy)
		}
		out = append(out, jf)
	}
	return out
}

// typeKey is t's one handle for the member selection: the first type seen
// identical to it, since go/types may build an instantiation twice.
func (e *astEngine) typeKey(t types.Type) types.Type {
	for _, k := range e.keys {
		if types.Identical(k, t) {
			return k
		}
	}
	e.keys = append(e.keys, t)
	return t
}

// reflectKind is the reflect.Kind of a value of type t.
func reflectKind(t types.Type) reflect.Kind {
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return basicKinds[u.Kind()]
	case *types.Pointer:
		return reflect.Pointer
	case *types.Struct:
		return reflect.Struct
	case *types.Array:
		return reflect.Array
	case *types.Slice:
		return reflect.Slice
	case *types.Map:
		return reflect.Map
	case *types.Interface:
		return reflect.Interface
	case *types.Signature:
		return reflect.Func
	case *types.Chan:
		return reflect.Chan
	default:
		return reflect.Invalid
	}
}

// basicKinds are the reflect kinds of the typed basic types.
var basicKinds = map[types.BasicKind]reflect.Kind{
	types.Bool: reflect.Bool, types.String: reflect.String, types.UnsafePointer: reflect.UnsafePointer,
	types.Int: reflect.Int, types.Int8: reflect.Int8, types.Int16: reflect.Int16, types.Int32: reflect.Int32, types.Int64: reflect.Int64,
	types.Uint: reflect.Uint, types.Uint8: reflect.Uint8, types.Uint16: reflect.Uint16, types.Uint32: reflect.Uint32, types.Uint64: reflect.Uint64,
	types.Uintptr: reflect.Uintptr, types.Float32: reflect.Float32, types.Float64: reflect.Float64,
	types.Complex64: reflect.Complex64, types.Complex128: reflect.Complex128,
}

// promote applies to p, promoted through embedded field f, what the embed
// changes: its selector, and the refusals of a wiregen tag on the embed and
// of a const a nil embedded pointer leaves out.
func promote(p *fieldInfo, f *types.Var, viaPtr, tagged bool) {
	p.GoName = f.Name() + "." + p.GoName
	if tagged {
		p.refuse("the wiregen tag on embedded " + f.Name() + " pins no field; tag the field itself")
	}
	if viaPtr && p.Const != "" {
		p.refuse(constAbsent)
	}
}

// resolveNamedField plans field f as member m, under its struct tag.
func (e *astEngine) resolveNamedField(f *types.Var, m jsonshape.Member, tag string, pkg *packages.Package, allPkgs map[string]*packages.Package) fieldInfo {
	quoted := m.QuotedOn(jsonshape.SideWrite)
	fi := e.resolveFieldType(f.Type(), byValue)
	if quoted != m.QuotedOn(jsonshape.SideRead) {
		fi.InRefusals = append(fi.InRefusals, "has a marshaler or an unmarshaler without the other, so encoding/json applies its ,string option on one side only")
	}
	fi.WireName = m.Name
	if b := libraryBounds(f, fi.WireName); b != nil && fi.Bounds == nil {
		fi.Bounds = b
	}
	if quoted {
		fi.quote()
	}
	fi.refuseWide()
	fi.GoName = f.Name()
	fi.Doc = findFieldDoc(f, pkg, allPkgs)
	fi.Omittable = m.Omittable
	if m.BadName {
		fi.Refusals = append(fi.Refusals, fmt.Sprintf("json tag name %q has a character outside letters, digits and !#$%%&()*+-./:;<=>?@[]^_{|}~ and space, which encoding/json versions read differently", m.Name))
	}
	if m.StringOption && !quoted {
		fi.Refusals = append(fi.Refusals, "the ,string option applies only to a boolean, number or string with no marshaler, under at most one pointer; encoding/json ignores it here")
	}
	if !m.Tagged && e.gen.o.requireJSONTags {
		fi.Refusals = append(fi.Refusals, "no json tag names it")
	}
	if wg, ok := reflect.StructTag(tag).Lookup("wiregen"); ok {
		e.applyConst(wg, &fi)
	}
	return fi
}

// constAbsent refuses a const on a field encoding/json can leave out.
const constAbsent = "the wiregen const tag pins a field encoding/json always writes, but this one can be left out"

// applyConst pins fi to the value a wiregen tag of the form const=<value>
// names, so its TS type is that literal, or refuses a tag wiregen cannot
// hold the field to: the value must be what encoding/json writes for it
// every time.
func (e *astEngine) applyConst(tag string, fi *fieldInfo) {
	v, ok := strings.CutPrefix(tag, "const=")
	switch {
	case !ok:
		fi.refuse(fmt.Sprintf("wiregen tag %q is not const=<value>", tag))
	case v == "":
		fi.refuse("the wiregen const tag names no value")
	case fi.Kind != kindString && fi.Kind != kindEnum:
		fi.refuse("the wiregen const tag pins a string or string enum field")
	case fi.Ptrs > 0:
		fi.refuse("the wiregen const tag pins a field encoding/json always writes as its value, but a pointer can be null")
	case fi.Null:
		fi.refuse("the wiregen const tag pins a field encoding/json always writes as its value, but an httpwire.Null can be null")
	case fi.Omittable:
		fi.refuse(constAbsent)
	case fi.Bounds != nil:
		fi.refuse("the wiregen const tag pins one value, which leaves its bounds nothing to check; drop one")
	case fi.Kind == kindEnum && !slices.Contains(e.gen.enums[fi.Ref].values, v):
		fi.refuse(fmt.Sprintf("the wiregen const %q is no member of enum %s", v, fi.Ref.Name))
	default:
		fi.Const, fi.TSType = v, "\""+tsStringLiteral(v)+"\""
	}
}

// quote plans fi under the ,string option, which encoding/json applies to
// the scalar it resolved to: the value crosses as the text of its JSON
// encoding, held to that encoding's grammar. A signed integer keeps its
// Range, which the binder checks on the number the text carries; any other
// bound is refused, and the field is still planned quoted.
func (fi *fieldInfo) quote() {
	if fi.Kind == kindNone {
		return
	}
	if fi.Bounds != nil && (fi.Kind != kindInt || !fi.Bounds.hasRange) {
		fi.refuse("is bounded, and a ,string field crosses as text its bounds do not describe")
	}
	plain := *fi
	fi.Quoted = &plain
	fi.Bounds = &bounds{pattern: quotedPatterns[fi.Kind], decimal: plain.decimalRange()}
	fi.Kind, fi.TSType = kindQuoted, tsString
}

// decimalRange is integer fi's text range as decimal text, a 64-bit
// unsigned kind's top past the int64 one IntRange holds; nil for any other
// kind.
func (fi *fieldInfo) decimalRange() *[2]string {
	if fi.Kind != kindInt && fi.Kind != kindUint {
		return nil
	}
	return decimalText(fi.Bounds.textRange(fi.IntRange), fi.Kind == kindUint)
}

// decimalText is integer range r as decimal text, an unsigned top held at
// the int64 one (kindRange) written as 2^64-1.
func decimalText(r *[2]int64, unsigned bool) *[2]string {
	if unsigned && r[1] == math.MaxInt64 {
		return &[2]string{"0", strconv.FormatUint(math.MaxUint64, 10)}
	}
	return &[2]string{strconv.FormatInt(r[0], 10), strconv.FormatInt(r[1], 10)}
}

// quotedPatterns are the texts encoding/json writes under ,string, by the
// quoted value's kind: the JSON grammar of a string, number or boolean
// (https://www.rfc-editor.org/rfc/rfc8259#section-6).
var quotedPatterns = map[wireKind]string{
	kindString: httpwire.PatternJSONString,
	kindEnum:   httpwire.PatternJSONString,
	kindNumber: httpwire.PatternJSONNumber,
	kindInt:    httpwire.PatternJSONInt,
	kindUint:   httpwire.PatternJSONUint,
	kindBool:   httpwire.PatternJSONBool,
}

// refuseOnce adds refusal r, unless an earlier struct read already has.
func (e *astEngine) refuseOnce(r string) {
	if !slices.Contains(e.refusals, r) {
		e.refusals = append(e.refusals, r)
	}
}

// place is where encoding/json meets a value it writes: addressed behind a
// pointer or as a slice item, or by value as a struct member, a map value or
// a Null's V, where the binder refuses a writer that needs an address.
type place uint8

const (
	byValue place = iota
	addressed
)

func (e *astEngine) resolveFieldType(t types.Type, at place) fieldInfo {
	var fi fieldInfo
	e.resolveInto(t, &fi, at)
	return fi
}

// resolveBasic fills fi from a basic type: its kind and TypeScript type,
// an integer's range, or the refusal of a kind JSON cannot encode.
func (e *astEngine) resolveBasic(ut *types.Basic, fi *fieldInfo) {
	fi.Kind, fi.TSType = basicKind(ut)
	switch fi.Kind {
	case kindNone:
		fi.refuse("a " + ut.Name() + " has no JSON encoding")
	case kindInt, kindUint:
		fi.IntRange = e.integerRange(ut.Kind())
	case kindNumber:
		fi.Float = 64
		if ut.Kind() == types.Float32 {
			fi.Float = 32
		}
	case kindString, kindBool, kindQuoted, kindBytes, kindTime, kindRaw, kindEnum, kindStruct, kindSlice, kindMap:
		// basicKind's answer needs nothing more.
	}
}

func (e *astEngine) resolveInto(t types.Type, fi *fieldInfo, at place) {
	if isNamed(types.Unalias(t), "time", "Duration") {
		fi.refuse("a time.Duration encodes as integer nanoseconds; send int64 milliseconds")
		return
	}
	if n, ok := t.(*types.Named); ok && isNamed(n, httpwirePath, "Null") {
		e.resolveNull(n, fi)
		return
	} else if ok && isNamed(n, httpwirePath, "Offers") {
		e.resolveOffers(n, fi)
		return
	}
	switch ut := t.(type) {
	case *types.Alias:
		e.resolveInto(types.Unalias(ut), fi, at)
	case *types.Pointer:
		fi.Ptrs++
		e.resolveInto(ut.Elem(), fi, addressed)
	case *types.Named:
		e.resolveNamedType(ut, fi, at)
	case *types.Basic:
		e.resolveBasic(ut, fi)
	case *types.Slice:
		e.resolveSliceType(ut, fi, false)
	case *types.Map:
		e.resolveMapType(ut, fi)
	case *types.Interface:
		fi.refuse("an interface or any has no checked shape; use json.RawMessage")
	case *types.Struct:
		fi.refuse("an inline anonymous struct; declare and register a named type")
	case *types.Array:
		fi.refuse("a fixed-size array; use a slice")
	default:
		fi.refuse("a " + t.String() + " has no JSON encoding")
	}
}

// resolveNamedType resolves a named type at place at in encoding/json's
// order: the standard-library special cases, a registered enum (whose codec
// discoverEnums checked), a registered struct or map, a writer, otherwise
// its underlying type.
func (e *astEngine) resolveNamedType(ut *types.Named, fi *fieldInfo, at place) {
	ref, key, fullName, registered := e.gen.namedRef(ut)

	if e.offers[ref] {
		fi.refuse(fullName + " is what an httpwire.Offers offers, and a field holds it as a type of its own too; give one of them a type of its own")
		return
	}
	if declaresPattern(ut) {
		fi.refuse(fullName + " " + patternRefusal)
	}
	if e.resolveKnown(ut, ref, fi, fullName) {
		return
	}
	c := jsonCodecs(ut)
	unplanned := false
	if !registered && c.Write == jsonshape.CodecKind && structOrMap(ut) {
		why := e.registerReached(ut)
		if unplanned = why != ""; unplanned {
			fi.refuse(why)
		}
		ref, key, fullName, registered = e.gen.namedRef(ut)
	}
	// A registered type is judged at its own path (typeRules, resolveType).
	if !registered {
		for _, why := range e.closedSetRefusals(ut, ref) {
			fi.refuse(fullName + " " + why)
		}
		e.refuseGeneric(ut, valueNames)
	}
	if unplanned {
		return
	}
	if _, ok := e.gen.enums[ref]; ok {
		fi.Kind, fi.TSType, fi.Ref, fi.RefName = kindEnum, key, ref, key
		fi.needDecoder(ut, c)
		return
	}
	// An interface's dynamic value picks its own encoding, MarshalText or not.
	if _, ok := ut.Underlying().(*types.Interface); ok {
		fi.refuse("interface " + fullName + " has no checked shape; use json.RawMessage")
		return
	}
	if registered {
		referenceRegistered(ut, ref, key, fullName, c.Write, fi)
		return
	}
	e.resolveByWriter(ut, fi, c, fullName, at)
}

// resolveKnown plans ut where it is a type of the standard library that
// encoding/json encodes specially, or a secret, and reports whether it is.
func (e *astEngine) resolveKnown(ut *types.Named, ref Type, fi *fieldInfo, fullName string) bool {
	pkgPath := ""
	if ut.Obj().Pkg() != nil {
		pkgPath = ut.Obj().Pkg().Path()
	}
	return stdlibWireType(pkgPath, ut.Obj().Name(), fi) || e.resolveSecret(ut, ref, fi, fullName)
}

var secretMark = types.NewPackage(httpwirePath, "httpwire")

// isSecret is httpwire.IsSecret over go/types.
func isSecret(t *types.Named) bool {
	return types.NewMethodSet(t).Lookup(secretMark, "secretText") != nil
}

// resolveSecret plans ut, where it is a secret, as the text a request carries,
// and reports whether it is one. Its writer masks it, so the plan rests on its
// reader alone.
func (e *astEngine) resolveSecret(ut *types.Named, ref Type, fi *fieldInfo, fullName string) bool {
	if !isSecret(ut) {
		return false
	}
	fi.Kind, fi.TSType, fi.Secret = kindString, tsString, true
	fi.OutRefusals = append(fi.OutRefusals, fullName+" is an httpwire.Secret, which a request carries and no answer; answer whether one is stored")
	if jsonCodecs(ut).Read != jsonshape.CodecText {
		fi.refuse(fullName + " is an httpwire.Secret but reads through json.Unmarshaler or json/v2's UnmarshalerFrom, which need not read its text")
	}
	if why := embeddedMethodRefusal(ut, jsonshape.MethodUnmarshalText); why != "" {
		fi.refuse(fullName + " " + why)
	}
	for _, why := range e.closedSetRefusals(ut, ref) {
		fi.refuse(fullName + " " + why)
	}
	e.applyBounds(ut, fullName, fi)
	return true
}

// resolveByWriter plans unregistered named type ut, whose codecs are c, at
// place at by its preferred writer: a text writer's string, or its
// underlying type when its kind writes it, then its bounds. A URL
// argument's text reader is judged first, whatever the writer.
func (e *astEngine) resolveByWriter(ut *types.Named, fi *fieldInfo, c jsonshape.Codecs, fullName string, at place) {
	if why := instantRefusal(ut, jsonshape.MethodUnmarshalText); why != "" {
		fi.TextRefusal = fullName + " " + why
	}
	if why := writerRefusal(ut, c, at); why != "" {
		fi.refuse(fullName + " " + why)
		return
	}
	if why := instantRefusal(ut, preferredMethod(ut, jsonshape.SideWrite)); why != "" {
		fi.OutRefusals = append(fi.OutRefusals, fullName+" "+why)
	}
	if c.Write == jsonshape.CodecText {
		fi.Kind, fi.TSType = kindString, tsString
	} else if !e.resolveInline(ut, fullName, fi, at) {
		return
	}
	fi.needDecoder(ut, c)
	e.applyBounds(ut, fullName, fi)
}

// writerRefusal says why the generator refuses a value of t at place at for
// its preferred writer, read after t's name, or "": a JSON writer's output
// has no checked shape, a writer that needs an address is skipped where
// encoding/json does not address the value, and one promoted through an
// embedded pointer or interface may run on nil.
func writerRefusal(t *types.Named, c jsonshape.Codecs, at place) string {
	m := preferredMethod(t, jsonshape.SideWrite)
	switch {
	case c.Write == jsonshape.CodecJSON:
		return codecWhy(c.Write)
	case c.WriteNeedsAddress && at == byValue:
		return "is held by value, where encoding/json may not address it, and its preferred writer " + string(m) + " needs an address; hold a pointer, or move the method to a value receiver"
	}
	return embeddedMethodRefusal(t, m)
}

// instantRefusal says why the generator refuses t at a place where
// httpwire's binder reads or writes it through m, read after t's name, or
// "": m is time.Time's, reached through embedded values alone, so the binder
// holds t's text to the instant grammar (its isInstant), which wiregen plans
// for time.Time alone. The places: UnmarshalText for a path or query
// argument and a query list's item, the preferred reader of a request value,
// the preferred writer of an answer value, and a map key's plan's method on
// each side.
func instantRefusal(t types.Type, m jsonshape.Method) string {
	if m == "" || isNamed(types.Unalias(t), "time", "Time") {
		return ""
	}
	sel := types.NewMethodSet(types.NewPointer(t)).Lookup(nil, string(m))
	if sel == nil {
		return ""
	}
	if _, indirect := indirectOwner(t, sel); indirect {
		return ""
	}
	sig, ok := sel.Obj().Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return ""
	}
	recv := sig.Recv().Type()
	if p, isPtr := recv.(*types.Pointer); isPtr {
		recv = p.Elem()
	}
	if !isNamed(recv, "time", "Time") {
		return ""
	}
	return "has time.Time's " + string(m) + " through an embedded field, so httpwire's binder holds its text to the instant grammar; use time.Time"
}

var httpwirePath = reflect.TypeFor[httpwire.Envelope]().PkgPath()

// valuesUnregistered is why the generator refuses a type declaring Values
// that is no registered enum, whose members the client would not know.
const valuesUnregistered = "declares Values() []string, the members httpwire's binder holds it to, but is no registered enum; register it with StringEnum or TextEnum, or drop Values"

// closedSetRefusals are why the generator refuses t, registered as ref,
// each read after its name: t declares a closed set httpwire's binder holds
// its values to (closedSets) and is not registered as that enum or union,
// so the client would carry it as a plain value.
func (e *astEngine) closedSetRefusals(t types.Type, ref Type) []string {
	values, cases := closedSets(t)
	var why []string
	if _, ok := e.gen.enums[ref]; values != nil && !ok {
		why = append(why, valuesUnregistered)
	}
	if cases != nil && !e.isUnion(ref) {
		why = append(why, "declares Cases() (string, map[string]reflect.Type), the cases httpwire's binder holds it to, but is no registered union; register its Union, or drop Cases")
	}
	return why
}

// isUnion reports whether ref is a registered Union's type.
func (e *astEngine) isUnion(ref Type) bool {
	return slices.ContainsFunc(e.gen.Unions, func(u Union) bool { return u.Type.named() == ref })
}

// closedSets returns t's closed-set methods, nil where it has none: the
// Values() []string and Cases() (string, map[string]reflect.Type) of t's
// value or pointer, or of an interface t itself, its own or promoted, with
// the signature the binder reads. It counts a method the binder does not
// read, on the pointer receiver or promoted through an embedded pointer or
// interface: wiregen's policy refuses such a type rather than carry a
// declared closed set as a plain value.
func closedSets(t types.Type) (values, cases *types.Func) {
	ms := types.NewMethodSet(types.NewPointer(t))
	if types.IsInterface(t) {
		ms = types.NewMethodSet(t)
	}
	method := func(name string) (*types.Func, *types.Tuple) {
		sel := ms.Lookup(nil, name)
		if sel == nil {
			return nil, nil
		}
		fn, isFunc := sel.Obj().(*types.Func)
		sig, ok := sel.Type().(*types.Signature)
		if !isFunc || !ok || sig.TypeParams().Len() != 0 || sig.Params().Len() != 0 {
			return nil, nil
		}
		return fn, sig.Results()
	}
	if fn, r := method(methodValues); r.Len() == 1 && types.Identical(r.At(0).Type(), types.NewSlice(types.Typ[types.String])) {
		values = fn
	}
	if fn, r := method(methodCases); r.Len() == 2 && types.Identical(r.At(0).Type(), types.Typ[types.String]) {
		if m, ok := types.Unalias(r.At(1).Type()).(*types.Map); ok && types.Identical(m.Key(), types.Typ[types.String]) && isNamed(types.Unalias(m.Elem()), "reflect", "Type") {
			cases = fn
		}
	}
	return values, cases
}

// resolveNull plans httpwire.Null[T] as T that may also be null, refusing a
// T that can itself encode as null, which would decode as Valid false.
func (e *astEngine) resolveNull(ut *types.Named, fi *fieldInfo) {
	ptrs := fi.Ptrs
	e.resolveInto(ut.TypeArgs().At(0), fi, byValue)
	if fi.Kind != kindNone && (fi.Null || fi.Ptrs > ptrs || fi.Kind == kindRaw || fi.nilValue()) {
		fi.refuse(types.TypeString(ut, nil) + " holds a value encoding/json can write as null, which would read back as Valid false; use a type that is never null")
	}
	fi.Null = true
}

// structOrMap reports whether named type t is a struct or a map, which a
// field reaching it registers.
func structOrMap(t *types.Named) bool {
	switch t.Underlying().(type) {
	case *types.Struct, *types.Map:
		return true
	}
	return false
}

// registerReached registers the struct or named map ut a field reaches as if
// Types listed it, so resolvePending resolves it; it returns why it cannot:
// no TS name spells it, or TypeScript reserves its name.
func (e *astEngine) registerReached(ut *types.Named) string {
	if e.drawing {
		return types.TypeString(ut, nil) + " is no type the registry lists or reaches; list it in Types"
	}
	g := e.gen
	sp, ok := spellingOf(ut)
	if !ok {
		return types.TypeString(ut, nil) + " has a type argument no generated name can spell; declare a named type for it"
	}
	name := g.nameOf(&sp)
	if g.o.tsDir != "" && tsReservedWords[name] {
		return sp.text() + " takes the TS name " + name + ", which TypeScript reserves; rename the Go type or give it a TSNames entry"
	}
	wt := sp.key()
	g.names[wt] = name
	g.Types = append(g.Types, wt)
	return ""
}

// resolveInline plans an unregistered named slice or scalar's underlying
// type into fi, refusing a slice that reaches itself, which would expand
// without end. The key is the instance, so GL[GL[int]] is two types, not a
// cycle. It reports whether fi was planned.
func (e *astEngine) resolveInline(ut *types.Named, fullName string, fi *fieldInfo, at place) bool {
	key := types.TypeString(ut, nil)
	if e.expanding[key] {
		fi.refuse(fullName + " reaches itself, which no inline shape can hold; route the cycle through a struct or named map")
		return false
	}
	e.expanding[key] = true
	// A named struct or map is registered (resolveNamedType), so a slice is
	// the one collection planned inline under its own name.
	if s, ok := ut.Underlying().(*types.Slice); ok {
		e.resolveSliceType(s, fi, jsonCodecs(ut).Read != jsonshape.CodecKind)
	} else {
		e.resolveInto(ut.Underlying(), fi, at)
	}
	delete(e.expanding, key)
	return true
}

// referenceRegistered makes fi a reference to the registered type ut names.
// A registered named map is referenced by name, as a registered struct is,
// and keeps a map's null rules: Elem stays nil and the value's plan lives on
// the registered type.
func referenceRegistered(ut *types.Named, ref Type, name, fullName string, write jsonshape.Codec, fi *fieldInfo) {
	fi.Kind, fi.TSType, fi.Ref, fi.RefName = kindStruct, name, ref, name
	if _, isMap := ut.Underlying().(*types.Map); isMap {
		fi.Kind = kindMap
	}
	if write != jsonshape.CodecKind {
		fi.refuse(fullName + " is registered, but " + codecWhy(write))
	}
}

// applyBounds gives fi the bounds named type t declares that fit the form
// fi crosses in, refusing every one that does not; a value with no wire
// shape takes no rule check. A defined pointer type declares no method, so
// the bounds, the Untrusted and the Format its pointee gave fi stay.
func (e *astEngine) applyBounds(t *types.Named, fullName string, fi *fieldInfo) {
	form, ok := fi.crossing()
	if !ok {
		return
	}
	b, why := e.declaredBounds(t, form, true)
	if b != nil {
		fi.Bounds = b
	}
	if b != nil && b.unique {
		b.members = e.setMembers(fi.Elem)
		members := b.members
		if elem := fi.Elem; elem != nil && elem.Kind == kindEnum {
			// Whoever fills it has the listed values alone, of an open enum too.
			members = int64(len(e.gen.enums[elem.Ref].values))
		}
		if b.hasCount && members > 0 && int64(b.minItems) > members {
			why = append(why, fmt.Sprintf("declares Count of at least %d items over a set whose members take %d values, so no value fills it", b.minItems, members))
		}
	}
	text, w1 := e.untrusted(t, form)
	format, w2 := e.format(t, form)
	why = append(why, slices.DeleteFunc([]string{w1, w2}, func(w string) bool { return w == "" })...)
	fi.Untrusted, fi.Format = cmp.Or(text, fi.Untrusted), cmp.Or(format, fi.Format)
	for _, w := range why {
		fi.refuse(fullName + " " + w)
	}
}

// setMembers is the number of distinct values set member elem can take: a
// bool's two, a registered enum's values, an integer's checked range, or
// the texts within a string's or an open enum's Bytes, at most 2^53 - 1, which no
// Count passes; 0 for a member no set takes (setMembersRefusal).
func (e *astEngine) setMembers(elem *fieldInfo) int64 {
	if elem == nil || elem.Ptrs > 0 || elem.Null {
		return 0
	}
	switch elem.Kind {
	case kindBool:
		return 2
	case kindEnum:
		def := e.gen.enums[elem.Ref]
		if def.open {
			return utf8Texts(def.bounds.minBytes, def.bounds.maxBytes)
		}
		return int64(len(def.values))
	case kindInt, kindUint:
		c := elem.checkedBounds()
		if span := c.max - c.min; span >= 0 && span < math.MaxInt64 {
			return span + 1
		}
	case kindString:
		if b := elem.Bounds; b != nil && b.maxBytes > 0 {
			return utf8Texts(b.minBytes, b.maxBytes)
		}
		return jsonx.MaxSafeInteger
	}
	return 0
}

// utf8Texts is the number of UTF-8 texts of lo to hi bytes, at most 2^53 - 1.
// A text of n bytes ends in a sequence of 1 to 4 bytes, which encodes 128,
// 1920, 61440 or 1048576 code points; a longer text has more texts, so the
// count stops at the first length past the cap.
func utf8Texts(lo, hi int) int64 {
	limit := big.NewInt(jsonx.MaxSafeInteger)
	texts := []*big.Int{big.NewInt(1)}
	total := new(big.Int)
	for n := 0; n <= hi; n++ {
		if n > 0 {
			c := new(big.Int)
			for k, points := range [...]int64{128, 1920, 61440, 1048576} {
				if n > k {
					c.Add(c, new(big.Int).Mul(big.NewInt(points), texts[n-1-k]))
				}
			}
			texts = append(texts, c)
		}
		if n >= lo {
			total.Add(total, texts[n])
		}
		if texts[n].Cmp(limit) > 0 || total.Cmp(limit) > 0 {
			return jsonx.MaxSafeInteger
		}
	}
	return total.Int64()
}

// needDecoder records an InRefusal when encoding/json may read t, whose
// codecs are c, in another form than the one it writes, which the client
// plans and sends: a text writer's output needs UnmarshalText on *t, and a
// kind's shape needs a read by its kind or, for a string type alone,
// UnmarshalText (plainReadRefusal). It records one too when t's preferred
// reader is time.Time's (instantRefusal).
func (fi *fieldInfo) needDecoder(t types.Type, c jsonshape.Codecs) {
	if why := instantRefusal(t, preferredMethod(t, jsonshape.SideRead)); why != "" {
		fi.InRefusals = append(fi.InRefusals, t.String()+" "+why)
	}
	switch c.Write {
	case jsonshape.CodecText:
		switch c.Read {
		case jsonshape.CodecKind:
			fi.InRefusals = append(fi.InRefusals, t.String()+" implements encoding.TextMarshaler or encoding.TextAppender but no unmarshaler, so encoding/json cannot decode it")
		case jsonshape.CodecJSON:
			fi.InRefusals = append(fi.InRefusals, t.String()+" writes its text through encoding.TextMarshaler or encoding.TextAppender but reads through json.Unmarshaler or json/v2's UnmarshalerFrom, which need not read that text")
		case jsonshape.CodecText:
		}
	case jsonshape.CodecKind:
		if why := plainReadRefusal(t, c.Read); why != "" {
			fi.InRefusals = append(fi.InRefusals, why)
		}
	case jsonshape.CodecJSON:
		// writerRefusal refuses a JSON writer before a decoder is needed.
	}
}

// plainReadRefusal explains why the generator refuses, in a request, a type
// encoding/json writes by its kind and reads through read, or returns "": a
// JSON reader need not read that shape, and a pointer UnmarshalText with no
// JSON reader is called only for a JSON string, which for a type that is not
// a string holds base64 or decimal text the method need not read, if the
// type writes one at all.
func plainReadRefusal(t types.Type, read jsonshape.Codec) string {
	b, basic := t.Underlying().(*types.Basic)
	switch {
	case read == jsonshape.CodecJSON:
		return t.String() + " writes its plain shape but reads through json.Unmarshaler or json/v2's UnmarshalerFrom, which need not read that shape"
	case read == jsonshape.CodecKind || basic && b.Info()&types.IsString != 0:
		return ""
	}
	return t.String() + " reads through UnmarshalText alone, so encoding/json reads it only from a JSON string, through a method that need not read the form it writes"
}

// stdlibWireType resolves the standard-library types encoding/json encodes
// specially into fi, reporting whether pkgPath.name is one of them.
func stdlibWireType(pkgPath, name string, fi *fieldInfo) bool {
	switch pkgPath + "." + name {
	case "time.Time":
		fi.Kind, fi.TSType = kindTime, tsString
	// Both identities are recognized because the stdlib re-homes the type:
	// through Go 1.26 it is `type RawMessage []byte` in encoding/json, and from
	// Go 1.27 it is `type RawMessage = jsontext.Value`, an alias go/types
	// resolves past its name, so a check keyed only on "encoding/json" would
	// send the field down the named-[]byte path to a TS `string`.
	case "encoding/json.RawMessage", "encoding/json/jsontext.Value":
		fi.Kind, fi.TSType = kindRaw, tsUnknown
	case "encoding/json.Number":
		fi.Kind, fi.TSType = kindNumber, tsNumber
	default:
		return false
	}
	return true
}

// isNamed reports whether t is the named type pkgPath.name.
func isNamed(t types.Type, pkgPath, name string) bool {
	n, ok := t.(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == pkgPath && n.Obj().Name() == name
}

// codecWhy says how encoding/json writes a type whose preferred writer gives
// codec c, read after the type's name; "" for a type written by its kind.
func codecWhy(c jsonshape.Codec) string {
	switch c {
	case jsonshape.CodecText:
		return "implements encoding.TextMarshaler or encoding.TextAppender, so encoding/json writes it as a string, not its fields"
	case jsonshape.CodecJSON:
		return "implements json.Marshaler or json/v2's MarshalerTo, so encoding/json writes that method's output, whose shape is unchecked"
	case jsonshape.CodecKind:
		// No method writes it.
	}
	return ""
}

// marshalerIface is the interface of one `name() ([]byte, error)` method,
// which json.Marshaler and encoding.TextMarshaler each are. Building it here
// keeps the check off whether the loaded packages import either.
func marshalerIface(name string) *types.Interface {
	results := types.NewTuple(
		types.NewVar(token.NoPos, nil, "", types.NewSlice(types.Typ[types.Byte])),
		types.NewVar(token.NoPos, nil, "", types.Universe.Lookup("error").Type()),
	)
	sig := types.NewSignatureType(nil, nil, nil, nil, results, false)
	return types.NewInterfaceType([]*types.Func{types.NewFunc(token.NoPos, nil, name, sig)}, nil).Complete()
}

// appenderIface is encoding.TextAppender's interface, one
// `AppendText([]byte) ([]byte, error)` method.
func appenderIface() *types.Interface {
	bytes := types.NewSlice(types.Typ[types.Byte])
	params := types.NewTuple(types.NewVar(token.NoPos, nil, "", bytes))
	results := types.NewTuple(types.NewVar(token.NoPos, nil, "", bytes), types.NewVar(token.NoPos, nil, "", types.Universe.Lookup("error").Type()))
	sig := types.NewSignatureType(nil, nil, nil, params, results, false)
	return types.NewInterfaceType([]*types.Func{types.NewFunc(token.NoPos, nil, "AppendText", sig)}, nil).Complete()
}

// unmarshalerIface is the interface of one `name([]byte) error` method,
// which json.Unmarshaler and encoding.TextUnmarshaler each are.
func unmarshalerIface(name string) *types.Interface {
	params := types.NewTuple(types.NewVar(token.NoPos, nil, "", types.NewSlice(types.Typ[types.Byte])))
	results := types.NewTuple(types.NewVar(token.NoPos, nil, "", types.Universe.Lookup("error").Type()))
	sig := types.NewSignatureType(nil, nil, nil, params, results, false)
	return types.NewInterfaceType([]*types.Func{types.NewFunc(token.NoPos, nil, name, sig)}, nil).Complete()
}

var (
	jsonMarshaler   = marshalerIface("MarshalJSON")
	textMarshaler   = marshalerIface("MarshalText")
	textAppender    = appenderIface()
	jsonUnmarshaler = unmarshalerIface("UnmarshalJSON")
	textUnmarshaler = unmarshalerIface("UnmarshalText")
)

// jsonCodecs is jsonshape.Classify's answer for t, read from t's and
// *t's method sets with each method's standard signature; promoted methods
// count, as they do for encoding/json.
func jsonCodecs(t types.Type) jsonshape.Codecs {
	t = types.Unalias(t)
	var pkgPath, name string
	if n, ok := t.(*types.Named); ok && n.Obj().Pkg() != nil {
		pkgPath, name = n.Obj().Pkg().Path(), n.Obj().Name()
	}
	return jsonshape.Classify(pkgPath, name, methodsOf(t))
}

// methodsOf reports whether t's value, and a pointer to it, has a method
// with its standard signature.
func methodsOf(t types.Type) func(m jsonshape.Method) (onValue, onPointer bool) {
	ptr := types.NewPointer(t)
	return func(m jsonshape.Method) (onValue, onPointer bool) {
		if iface, ok := jsonMethodIfaces[m]; ok {
			return types.Implements(t, iface), types.Implements(ptr, iface)
		}
		param := jsontextParams[m]
		return hasStreamMethod(t, string(m), param), hasStreamMethod(ptr, string(m), param)
	}
}

// jsonMethodIfaces is the interface of each byte-slice method; the stream
// methods name jsontext's types, matched by hasStreamMethod.
var jsonMethodIfaces = map[jsonshape.Method]*types.Interface{
	jsonshape.MethodMarshalJSON:   jsonMarshaler,
	jsonshape.MethodAppendText:    textAppender,
	jsonshape.MethodMarshalText:   textMarshaler,
	jsonshape.MethodUnmarshalJSON: jsonUnmarshaler,
	jsonshape.MethodUnmarshalText: textUnmarshaler,
}

// preferredMethod is the method encoding/json prefers to write (SideWrite)
// or read (SideRead) an addressable t through: the first of jsonOrder's that
// t or *t has, as jsonshape.PreferredMethod picks it over reflect
// (TestPreferredMethodMatchesJSONShape holds the two alike); "" for none.
func preferredMethod(t types.Type, side jsonshape.Side) jsonshape.Method {
	has := methodsOf(t)
	for _, m := range jsonOrder[side] {
		if v, p := has(m); v || p {
			return m
		}
	}
	return ""
}

// jsonOrder is each side's methods in the order the default Go 1.27
// encoding/json tries them.
var jsonOrder = map[jsonshape.Side][]jsonshape.Method{
	jsonshape.SideWrite: {jsonshape.MethodMarshalJSONTo, jsonshape.MethodMarshalJSON, jsonshape.MethodAppendText, jsonshape.MethodMarshalText},
	jsonshape.SideRead:  {jsonshape.MethodUnmarshalJSONFrom, jsonshape.MethodUnmarshalJSON, jsonshape.MethodUnmarshalText},
}

// embeddedMethodRefusal says why encoding/json may call t's method m on a
// nil receiver, read after t's name: a step of its promotion is an embedded
// pointer or interface, as httpwire's binder refuses it; "" when m is "",
// t's own, or promoted through embedded values alone.
func embeddedMethodRefusal(t types.Type, m jsonshape.Method) string {
	if m == "" {
		return ""
	}
	sel := types.NewMethodSet(types.NewPointer(t)).Lookup(nil, string(m))
	if sel == nil {
		return ""
	}
	owner, ok := indirectOwner(t, sel)
	if !ok {
		return ""
	}
	o, q := types.TypeString(owner, pkgName), types.TypeString(t, pkgName)
	return fmt.Sprintf("has %s's %s through an embedded pointer or interface, which may be nil when encoding/json calls it; hold %s as a named member, embed a concrete type by value, or declare %s on %s", o, m, o, m, q)
}

// valueNames and textNames are the method names wiregen reads from a
// type's source as a JSON value and as a map key's text: the rules and
// closed sets httpwire's binder reads, Pattern, and each codec
// encoding/json may call in that role.
var (
	valueNames = readNames(jsonOrder[jsonshape.SideWrite], jsonOrder[jsonshape.SideRead])
	textNames  = readNames([]jsonshape.Method{jsonshape.MethodAppendText, jsonshape.MethodMarshalText, jsonshape.MethodUnmarshalText})
)

func readNames(codecs ...[]jsonshape.Method) map[string]bool {
	names := map[string]bool{methodValues: true, methodOpen: true, methodCases: true, "Pattern": true}
	for _, m := range ruleMethods {
		names[m.name] = true
	}
	for _, side := range codecs {
		for _, m := range side {
			names[string(m)] = true
		}
	}
	return names
}

type genericDecl struct {
	owner *types.TypeName
	m     *types.Func
}

func (d genericDecl) why() string {
	return "declares " + d.m.Name() + " with type parameters, which neither httpwire's binder nor encoding/json ever calls; rename the generic method"
}

// genericDeclarations are the methods with type parameters under names that
// t or a type it embeds declares, through the embedded fields of any
// struct, named or not. Neither httpwire's binder nor encoding/json ever
// calls a generic method, yet one can hide an embedded method of its name
// from go/types while the compiled program still promotes that one, so
// wiregen and the binder could judge different methods.
func genericDeclarations(t types.Type, names map[string]bool) []genericDecl {
	w := genericWalk{names: names, seen: map[*types.Named]bool{}}
	w.visit(t)
	return w.found
}

// genericWalk gathers genericDeclarations, visiting each declared type once.
type genericWalk struct {
	names map[string]bool
	seen  map[*types.Named]bool
	found []genericDecl
}

func (w *genericWalk) visit(t types.Type) {
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	if n, ok := t.(*types.Named); ok {
		if w.seen[n.Origin()] {
			return
		}
		w.seen[n.Origin()] = true
		w.found = append(w.found, genericMethods(n.Origin(), w.names)...)
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return
	}
	for f := range st.Fields() {
		if f.Embedded() {
			w.visit(f.Type())
		}
	}
}

func genericMethods(n *types.Named, names map[string]bool) []genericDecl {
	var found []genericDecl
	for m := range n.Methods() {
		if names[m.Name()] && m.Signature().TypeParams().Len() > 0 {
			found = append(found, genericDecl{n.Obj(), m})
		}
	}
	return found
}

// refuseGeneric refuses each of t's genericDeclarations under names once
// in the run, under its owner's name, and reports whether t has one.
func (e *astEngine) refuseGeneric(t types.Type, names map[string]bool) bool {
	found := genericDeclarations(t, names)
	for _, d := range found {
		if !e.generic[d.m] {
			e.generic[d.m] = true
			e.refusals = append(e.refusals, d.owner.Pkg().Path()+"."+d.owner.Name()+": "+d.why())
		}
	}
	return len(found) > 0
}

// indirectOwner answers the type declaring sel's method, a method of t's
// pointer method set, when its promotion steps through an embedded pointer
// or interface, which t's zero value holds nil; ok is false for t's own
// method or one promoted through embedded values alone.
func indirectOwner(t types.Type, sel *types.Selection) (owner types.Type, ok bool) {
	path, cur := sel.Index(), t
	for _, i := range path[:len(path)-1] {
		st, isStruct := cur.Underlying().(*types.Struct)
		if !isStruct {
			return nil, false
		}
		f := st.Field(i)
		if _, ptr := types.Unalias(f.Type()).(*types.Pointer); ptr || types.IsInterface(f.Type()) {
			owner = f.Type()
			if sig, isSig := sel.Obj().Type().(*types.Signature); isSig && sig.Recv() != nil {
				owner = sig.Recv().Type()
			}
			if p, isPtr := types.Unalias(owner).(*types.Pointer); isPtr {
				owner = p.Elem()
			}
			return owner, true
		}
		cur = f.Type()
	}
	return nil, false
}

// pkgName qualifies a type by its package's name.
func pkgName(p *types.Package) string { return p.Name() }

// jsontextParams is the jsontext type each stream method takes a pointer
// to.
var jsontextParams = map[jsonshape.Method]string{
	jsonshape.MethodMarshalJSONTo:     "Encoder",
	jsonshape.MethodUnmarshalJSONFrom: "Decoder",
}

// hasStreamMethod reports whether t's method set has the method name of
// signature func(*jsontext.<param>) error; a method with type parameters
// satisfies no interface, so encoding/json never calls it.
func hasStreamMethod(t types.Type, name, param string) bool {
	sel := types.NewMethodSet(t).Lookup(nil, name)
	if sel == nil {
		return false
	}
	sig, _ := sel.Type().(*types.Signature)
	if sig == nil || sig.TypeParams().Len() != 0 || sig.Params().Len() != 1 || sig.Results().Len() != 1 || !types.Identical(types.Unalias(sig.Results().At(0).Type()), types.Universe.Lookup("error").Type()) {
		return false
	}
	p, ok := types.Unalias(sig.Params().At(0).Type()).(*types.Pointer)
	if !ok {
		return false
	}
	n, ok := types.Unalias(p.Elem()).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "encoding/json/jsontext" && n.Obj().Name() == param
}

// A slice of a uint8 kind whose element has no writer is base64 text, as in
// encoding/json's newSliceEncoder, whatever closed set the element declares;
// any other slice's items are addressed. ownReader marks a named slice with
// a reader of its own, which reads a request in place of its element's form
// (inheritRefusals).
func (e *astEngine) resolveSliceType(ut *types.Slice, fi *fieldInfo, ownReader bool) {
	elem := ut.Elem()
	b, ok := elem.Underlying().(*types.Basic)
	byteElem := ok && b.Kind() == types.Uint8
	c := jsonCodecs(elem)
	if byteElem && !ownReader && (c.Write == jsonshape.CodecKind) != (c.Read == jsonshape.CodecKind) {
		// The binder holds such a slice, on each side, to base64 where the
		// element has no codec of its own there and to an array elsewhere;
		// the plan below is the write side's.
		fi.InRefusals = append(fi.InRefusals, "has element "+elem.String()+" with a reader or a writer of its own but not both, so httpwire's binder reads the slice in another form than encoding/json writes it")
	}
	if byteElem && c.Write == jsonshape.CodecKind {
		fi.Kind, fi.TSType = kindBytes, tsString
		if n, ok := types.Unalias(elem).(*types.Named); ok {
			for _, w := range e.base64ElemRefusals(n) {
				fi.refuse("element: " + n.String() + " " + w)
			}
			e.refuseGeneric(n, valueNames)
		}
		return
	}
	elemFI := e.resolveFieldType(elem, addressed)
	elemFI.refuseWide()
	ts := elemFI.memberTS()
	if elemFI.nullable() {
		ts = "(" + ts + ")"
	}
	fi.Kind, fi.TSType, fi.Elem = kindSlice, ts+"[]", &elemFI
	fi.inheritRefusals("element", &elemFI, ownReader)
}

func (e *astEngine) resolveMapType(ut *types.Map, fi *fieldInfo) {
	valFI := e.resolveFieldType(ut.Elem(), byValue)
	valFI.refuseWide()
	fi.Kind, fi.TSType, fi.Elem = kindMap, "{ [key: string]: "+valFI.memberTS()+" }", &valFI
	fi.inheritRefusals("map value", &valFI, false)
	e.planMapKey(ut.Key(), fi)
}

// planMapKey plans fi's key by jsonshape.PlanKey on the side wiregen writes,
// the plan the binder holds each written name to, holding the key to
// httpwire's keyProblem: no text method promoted through an embedded pointer
// or interface, and only the rules its form takes. A key whose plan's method
// on a side is time.Time's is refused on that side (instantRefusal). A
// decimal key is checked against its kind's range narrowed by its Range; a
// key named by its string or text is typed string, with the rules keyText
// plans. A key with a generic text codec is refused unplanned.
func (e *astEngine) planMapKey(key types.Type, fi *fieldInfo) {
	if e.refuseGeneric(key, textNames) {
		return
	}
	kind, iface, has := reflectKind(key), holdsInterface(key), methodsOf(key)
	plan, why := jsonshape.PlanKey(kind, iface, jsonshape.SideWrite, has)
	if why == "" {
		why = embeddedMethodRefusal(key, plan.Method)
	}
	if why != "" {
		fi.Refusals = append(fi.Refusals, "map key "+key.String()+" "+why)
		return
	}
	if why := instantRefusal(key, plan.Method); why != "" {
		fi.OutRefusals = append(fi.OutRefusals, "map key "+key.String()+" "+why)
	}
	if read, refused := jsonshape.PlanKey(kind, iface, jsonshape.SideRead, has); refused == "" {
		if why := instantRefusal(key, read.Method); why != "" {
			fi.InRefusals = append(fi.InRefusals, "map key "+key.String()+" "+why)
		}
	}
	var b *bounds
	if n, ok := types.Unalias(key).(*types.Named); ok {
		b = e.keyRules(n, plan.Form, fi)
		if plan.Form != jsonshape.KeyDecimal {
			fi.KeyText = e.keyText(n, b)
		}
	}
	if plan.Form != jsonshape.KeyDecimal {
		return
	}
	// PlanKey names a key by its decimal only for an integer kind.
	bt, _ := key.Underlying().(*types.Basic)
	unsigned := bt.Info()&types.IsUnsigned != 0
	fi.KeyRange, fi.KeyPattern = decimalText(b.textRange(e.integerRange(bt.Kind())), unsigned), httpwire.PatternJSONInt
	if unsigned {
		fi.KeyPattern = httpwire.PatternJSONUint
	}
}

// keyText plans text key type t, whose checked rules are b, as a string
// value: a time.Time's instant, a registered enum's members, or a string
// within its Bytes; nil when t takes none.
func (e *astEngine) keyText(t *types.Named, b *bounds) *fieldInfo {
	if isNamed(t, "time", "Time") {
		return &fieldInfo{Kind: kindTime, TSType: tsString}
	}
	ref, name, _, _ := e.gen.namedRef(t)
	if _, enum := e.gen.enums[ref]; enum {
		return &fieldInfo{Kind: kindEnum, TSType: name, Ref: ref, RefName: name}
	}
	if b != nil && b.maxBytes > 0 {
		return &fieldInfo{Kind: kindString, TSType: tsString, Bounds: b}
	}
	return nil
}

// keyRules refuses on map fi each rule key type t declares that a key of
// form does not take (httpwire's keyProblem), and returns the bounds fit to
// check: a decimal key takes Range, a key named by its string or text takes
// Bytes and the Values of a registered enum, whose members enum discovery
// checks, and no key takes Count, Set or Cases.
func (e *astEngine) keyRules(t *types.Named, form jsonshape.KeyForm, fi *fieldInfo) *bounds {
	c := crossText
	if form == jsonshape.KeyDecimal {
		c = crossNumber
	}
	ref, _, _, _ := e.gen.namedRef(t)
	_, enum := e.gen.enums[ref]
	b, why := e.declaredBounds(t, c, !enum)
	values, cases := closedSets(t)
	if cases != nil {
		why = append(why, "declares Cases, which no map key takes; drop Cases")
	}
	switch {
	case values != nil && form == jsonshape.KeyDecimal:
		why = append(why, "declares Values, which a key named by its decimal does not take; drop Values")
	case values != nil && !enum:
		why = append(why, valuesUnregistered)
	}
	for _, w := range why {
		fi.Refusals = append(fi.Refusals, "map key "+t.String()+" "+w)
	}
	return b
}

// holdsInterface reports whether t's equality reaches an interface: t is
// one, or holds one in a struct field or an array item, not behind a
// pointer, whose equality is its address.
func holdsInterface(t types.Type) bool {
	switch u := t.Underlying().(type) {
	case *types.Interface:
		return true
	case *types.Array:
		return holdsInterface(u.Elem())
	case *types.Struct:
		for f := range u.Fields() {
			if holdsInterface(f.Type()) {
				return true
			}
		}
	default:
		// Any other type compares as itself.
	}
	return false
}

// integerRange is kindRange for the target's width of a machine-sized kind.
func (e *astEngine) integerRange(k types.BasicKind) *[2]int64 {
	if e.sizes.Sizeof(types.Typ[k]) == 4 {
		switch k {
		case types.Int:
			k = types.Int32
		case types.Uint, types.Uintptr:
			k = types.Uint32
		default:
			// Every other kind keeps its own size.
		}
	}
	return kindRange(k)
}

// kindRange is the range of an integer kind, a machine-sized one at 64 bits.
func kindRange(k types.BasicKind) *[2]int64 {
	switch k {
	case types.Int8:
		return &[2]int64{-1 << 7, 1<<7 - 1}
	case types.Int16:
		return &[2]int64{-1 << 15, 1<<15 - 1}
	case types.Int32:
		return &[2]int64{-1 << 31, 1<<31 - 1}
	case types.Uint8:
		return &[2]int64{0, 1<<8 - 1}
	case types.Uint16:
		return &[2]int64{0, 1<<16 - 1}
	case types.Uint32:
		return &[2]int64{0, 1<<32 - 1}
	case types.Uint, types.Uint64, types.Uintptr:
		return &[2]int64{0, math.MaxInt64}
	default:
		return &[2]int64{math.MinInt64, math.MaxInt64}
	}
}

// mapRef reports that f references a registered named map by name, its value
// planned on that type.
func (fi *fieldInfo) mapRef() bool { return fi.Kind == kindMap && fi.Elem == nil }

// inheritRefusals carries a collection element's refusals onto its field,
// its request refusals only when the collection has no reader of its own,
// which reads a request whole in place of its elements. A collection with a
// writer of its own plans no element, so an element's answer refusals
// always carry.
func (fi *fieldInfo) inheritRefusals(role string, elem *fieldInfo, ownReader bool) {
	for _, why := range elem.Refusals {
		fi.Refusals = append(fi.Refusals, role+": "+why)
	}
	for _, why := range elem.OutRefusals {
		fi.OutRefusals = append(fi.OutRefusals, role+": "+why)
	}
	if ownReader {
		return
	}
	for _, why := range elem.InRefusals {
		fi.InRefusals = append(fi.InRefusals, role+": "+why)
	}
}

func findFieldDoc(fieldObj *types.Var, fallback *packages.Package, allPkgs map[string]*packages.Package) string {
	pos := fieldObj.Pos()
	if !pos.IsValid() {
		return ""
	}
	// Search the package where the field is declared (handles fields embedded
	// from another package); fall back to the type's own package.
	pkg := fallback
	if fieldObj.Pkg() != nil {
		if p, ok := allPkgs[fieldObj.Pkg().Path()]; ok {
			pkg = p
		}
	}
	if pkg == nil {
		return ""
	}
	for _, f := range pkg.Syntax {
		if doc := fieldDocAtPos(f, pos); doc != "" {
			return doc
		}
	}
	return ""
}

// fieldDocAtPos returns the JSDoc for the struct field whose name identifier is
// at pos. Position-scoping ties the doc to the exact field declaration, so a
// field doc is never taken from a different same-named field elsewhere in the
// package.
func fieldDocAtPos(file *ast.File, pos token.Pos) string {
	var result string
	ast.Inspect(file, func(n ast.Node) bool {
		if result != "" {
			return false
		}
		field, ok := n.(*ast.Field)
		if !ok {
			return true
		}
		for _, name := range field.Names {
			if name.Pos() == pos {
				if field.Doc != nil {
					result = commentToJSDoc(field.Doc)
				}
				return false
			}
		}
		return true
	})
	return result
}

// typeDoc returns the doc comment of the type declaration name in pkg: its
// spec's, else its declaration group's, or nil.
func typeDoc(pkg *packages.Package, name string) *ast.CommentGroup {
	for _, file := range pkg.Syntax {
		for _, decl := range file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				if ts, ok := spec.(*ast.TypeSpec); ok && ts.Name.Name == name {
					return cmp.Or(ts.Doc, gd.Doc)
				}
			}
		}
	}
	return nil
}

// spaceSuppression matches a linter suppression written with a space after the
// slashes, which go/ast keeps as prose: golangci-lint's "// nolint" and gosec's
// "// #nosec". Both read it from a doc comment, so it must not reach the JSDoc.
var spaceSuppression = regexp.MustCompile(`^(nolint( |:|$)|#nosec)`)

// commentToJSDoc renders a Go doc comment as JSDoc from go/ast's own text, so
// tool directives drop by go/ast's rule (gofmt's "//" line before them with
// them), a "//" paragraph break becomes a bare " *" line, and "*/" is escaped.
func commentToJSDoc(cg *ast.CommentGroup) string {
	if cg == nil {
		return ""
	}
	kept := &ast.CommentGroup{}
	for _, c := range cg.List {
		if !spaceSuppression.MatchString(strings.TrimLeft(c.Text, "/ ")) {
			kept.List = append(kept.List, c)
		}
	}
	text := strings.TrimSuffix(kept.Text(), "\n")
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	// Drop the indent every line shares, as go/doc's unindent does: Text keeps a block
	// comment's inner space. The first line is never blank, since Text trims those.
	indent := lines[0][:len(lines[0])-len(strings.TrimLeft(lines[0], " \t"))]
	for _, l := range lines[1:] {
		for l != "" && !strings.HasPrefix(l, indent) {
			indent = indent[:len(indent)-1]
		}
	}
	for i, l := range lines {
		lines[i] = strings.TrimPrefix(l, indent)
	}
	return linesToJSDoc(lines)
}

// linesToJSDoc renders lines, the first not blank, as `/** x */` for one
// line and a block otherwise, a blank line as a bare " *". Trailing space is
// dropped and "*/" is broken so it cannot close the comment.
func linesToJSDoc(lines []string) string {
	for i, l := range lines {
		lines[i] = strings.ReplaceAll(strings.TrimRight(l, " \t"), "*/", "*\\/")
	}
	if len(lines) == 1 {
		return "/** " + lines[0] + " */\n"
	}
	var b strings.Builder
	b.WriteString("/**\n")
	for _, l := range lines {
		if l == "" {
			b.WriteString(" *\n")
		} else {
			b.WriteString(" * " + l + "\n")
		}
	}
	b.WriteString(" */\n")
	return b.String()
}

func basicKind(b *types.Basic) (kind wireKind, ts string) {
	info := b.Info()
	switch {
	case info&types.IsBoolean != 0:
		return kindBool, tsBoolean
	case info&types.IsString != 0:
		return kindString, tsString
	case info&types.IsUnsigned != 0:
		return kindUint, tsNumber
	case info&types.IsInteger != 0:
		return kindInt, tsNumber
	case info&types.IsFloat != 0:
		return kindNumber, tsNumber
	}
	return kindNone, tsUnknown
}

func defaultEnv() []string {
	env := os.Environ()
	// Filter out CGO_ENABLED if already set
	var filtered []string
	for _, e := range env {
		if !strings.HasPrefix(e, "CGO_ENABLED=") {
			filtered = append(filtered, e)
		}
	}
	return filtered
}
