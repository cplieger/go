// Package wiregen generates TypeScript types, validating decoders, a typed
// HTTP client and an OpenAPI 3.1 document from Go types and an endpoint table,
// reading the registered packages with go/packages and go/types. A consumer
// fills a [Registry] and calls [Registry.Generate] from a build-time command.
// A field's json tag shapes its TypeScript as encoding/json shapes its wire
// form; a wiregen:"const=<value>" tag pins a string field to one value.
package wiregen

import (
	"context"
	"encoding"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cplieger/go/httpwire"
)

// Type names a registered Go type by package path and name. An
// instantiation of a generic type is named as reflect names it
// (List[example.com/wire.Peer]) and generates under its derived name
// (docs/type-mapping.md "Generic types"). A Type from [TypeRef] or [TypeOf]
// also carries the type itself, through which Generate calls an enum's
// Values and a union's Cases; a Type spelled by hand names it alone.
type Type struct {
	rt      reflect.Type
	PkgPath string
	Name    string
}

// TypeRef names T, dereferencing one pointer level. A missing type is a
// compile error at the call site.
func TypeRef[T any]() Type {
	return TypeOf(reflect.TypeFor[T]())
}

// TypeOf names t, dereferencing one pointer level. A nil, unnamed or
// predeclared type yields a Type with no package, which
// [Registry.Generate] refuses.
func TypeOf(t reflect.Type) Type {
	if t == nil {
		return Type{}
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Name() == "" {
		return Type{Name: t.String()}
	}
	return Type{PkgPath: t.PkgPath(), Name: t.Name(), rt: t}
}

// named is t without the type it carries, the key Generate compares by.
func (t Type) named() Type { return Type{PkgPath: t.PkgPath, Name: t.Name} }

// Const is a named integer constant emitted into the constants file.
type Const struct {
	TSName string
	Value  int
}

// Registry is the wire contract: the table, types, enums, unions and events
// to generate from. Generate reads it and never modifies it. Every struct or
// named map a row, an event, a union or a listed type reaches through its
// fields, at any depth, is generated as if listed in Types. A registry with
// no Table writes types only, and no client.
type Registry struct {
	// Table is the table httpwire.Derive returned, which Generate refuses
	// otherwise and does not check again: each row generates one endpoint,
	// its union in Derive's order with each code's catalog entry, and every
	// error body is httpwire.Envelope. A Registry with a Table sets no
	// Events, and Generate needs [WithOpenAPIFiles], since the binder starts
	// from the document.
	Table *httpwire.Table
	// OpenAPI is the document's info and security schemes, read when
	// [WithOpenAPIFiles] names an output.
	OpenAPI   OpenAPIInfo
	Enums     []EnumRef
	Types     []Type
	Unions    []Union
	Constants []Const
	// Events are the frames a types-only registry writes into the events
	// module, by name; a Table gives its stream rows' own.
	Events []Event
}

// EnumRef registers an enum by its type, which lists its members in
// Values() []string on the value receiver, in the order the document lists
// them, as httpwire's binder reads them. Type comes from [TypeRef] or
// [TypeOf], through which Generate calls Values. Wire names an integer
// enum's constants, which pair with their members in the deadset edges; a
// constant Wire fails on (an invalid zero, say) pairs with none.
type EnumRef struct {
	// Wire names an integer enum's value on the wire; nil for a string enum.
	Wire func(value uint64) (string, error)
	Type Type
}

// StringEnum registers T, whose constants' values are its wire names.
func StringEnum[T ~string]() EnumRef { return EnumRef{Type: TypeRef[T]()} }

// TextEnum registers T, naming each constant through T's own MarshalText, so
// the wire spelling has one source: the owner's codec.
func TextEnum[T interface {
	~uint8
	encoding.TextMarshaler
}]() EnumRef {
	return EnumRef{Type: TypeRef[T](), Wire: func(value uint64) (string, error) {
		if value > math.MaxUint8 {
			return "", fmt.Errorf("value %d overflows uint8", value)
		}
		b, err := T(value).MarshalText()
		return string(b), err
	}}
}

// Option configures one [Registry.Generate] call. Every option takes its
// value; the last of two same options wins.
type Option func(*options)

type options struct {
	tsDir            string
	deadsetRoot      string
	deadsetEdgesFile string
	openAPIFiles     []string
	requireJSONTags  bool
	arbitraries      bool
}

// WithTSDir makes Generate write the TS files under dir; without it Generate
// writes none. It writes through an [os.Root] there, so no symlink can
// redirect a file out. The files' names, imports and header are fixed
// (docs/generated-files.md).
func WithTSDir(dir string) Option { return func(o *options) { o.tsDir = dir } }

// WithArbitraries makes Generate write the property-test arbitraries module,
// arbitraries.gen.ts, when write is true: one fast-check arbitrary per
// registered type and enum, plus the ARBITRARY_BY_TYPE table.
func WithArbitraries(write bool) Option {
	return func(o *options) { o.arbitraries = write }
}

// WithRequireJSONTags makes an exported field without a json tag name a
// generation error naming its path when require is true. Without it, or with
// require false, such a field takes the name encoding/json gives it, its Go
// name.
func WithRequireJSONTags(require bool) Option {
	return func(o *options) { o.requireJSONTags = require }
}

// WithOpenAPIFiles makes Generate write the OpenAPI 3.1 document of the
// registry to each path, relative to the working directory and outside the
// TS directory's confinement, in the same pass as any TS files.
// Registry.OpenAPI must name a title and a version.
func WithOpenAPIFiles(paths ...string) Option {
	return func(o *options) { o.openAPIFiles = slices.Clone(paths) }
}

// WithDeadsetEdges makes Generate write deadset-edges.json at targetRoot, the
// directory deadset analyses, relative to the working directory
// (https://github.com/cplieger/deadset-spec/blob/dev/docs/edges.md). It pairs
// each generated Go symbol with its TS symbol under "wiregen/" identifiers,
// keeps every other edge and refuses a hand-written one under that prefix.
// Only Go packages below targetRoot get edges, and a root yielding none while a
// type or enum is registered is an error. The TS directory must lie below the
// edges file's directory ([WithDeadsetEdgesFile]). Empty writes no file.
func WithDeadsetEdges(targetRoot string) Option {
	return func(o *options) { o.deadsetRoot = targetRoot }
}

// WithDeadsetEdgesFile makes Generate write the [WithDeadsetEdges] file at
// path, relative to the working directory, instead of
// targetRoot/deadset-edges.json, merging into the file there. The TS
// directory must lie below that file's directory, which roots the TS scopes;
// the Go packages still resolve against targetRoot, so another tree with the
// same package.json files, file description and hand-written edges generates
// as in place. Empty, the default, keeps targetRoot/deadset-edges.json.
func WithDeadsetEdgesFile(path string) Option {
	return func(o *options) { o.deadsetEdgesFile = path }
}

// generator is one Generate call's state: the registry, cloned so nothing the
// caller holds is written, the resolved options, and the derived tables.
type generator struct {
	// typeNames and enums map each registered bare Go name to its package;
	// enums also holds the members the engine discovered.
	typeNames map[string]string
	enums     map[string]enumDef
	// typeRoles names the first role an endpoint, event, union or
	// the error envelope gives each type, listed in Types or not, for the errors
	// that refuse it.
	typeRoles map[string]string
	// instances spells each registered instantiation, keyed by the wire
	// name nameInstances renamed it to.
	instances map[string]typeSpelling
	// streamEvents holds each table stream row's own events; nil without a
	// Table, when every stream lists every event.
	streamEvents map[string][]Event
	// endpoints are the table's rows as the generator reads them, and
	// errorEnvelope its every error body.
	endpoints     []endpoint
	errorEnvelope Type
	// schemeDocs is components.securitySchemes: the typed schemes the
	// rows' requirements name, so a declared scheme no row accepts is absent.
	schemeDocs map[string]any
	files      []genFile // every output, content unrendered
	// taken is the TS identifiers claimed before the packages load, which
	// claimTypeIdents joins.
	taken map[string]string
	// wireVersion is the hash of the document this run writes, which the
	// client holds; buildGenFiles sets it before rendering any file.
	wireVersion string
	Registry
	// bareNames maps every registered type's and enum's bare name to its
	// package; the engine claims a reached type's name in it.
	bareNames map[string]string
	o         options
}

// enumDef is one registered enum's package and wire members, in declaration
// order; consts are the Go constants on the wire, a repeated value's
// included.
type enumDef struct {
	pkgPath string
	values  []string
	consts  []string
}

func newGenerator(r *Registry, opts []Option) (*generator, error) {
	g := &generator{Registry: *r}
	for _, fn := range opts {
		if fn != nil {
			fn(&g.o)
		}
	}
	g.Unions = slices.Clone(r.Unions)
	for i := range g.Unions {
		g.Unions[i].PayloadTypes = maps.Clone(g.Unions[i].PayloadTypes)
	}
	g.Enums = slices.Clone(r.Enums)
	g.Types = slices.Clone(r.Types)
	g.Events = slices.Clone(r.Events)
	if err := g.checkOutputs(); err != nil {
		return nil, err
	}
	if err := g.fromTable(); err != nil {
		return nil, err
	}
	// Every file lists endpoints and events by name, so reordering them in
	// source changes no output and so no WIRE_VERSION.
	slices.SortStableFunc(g.endpoints, func(a, b endpoint) int { return strings.Compare(a.Name, b.Name) })
	slices.SortStableFunc(g.Events, func(a, b Event) int { return strings.Compare(a.Name, b.Name) })
	if err := g.validate(); err != nil {
		return nil, err
	}
	return g, nil
}

// validate rejects a registry or option set no file can be generated from.
// It rejects a duplicate bare type name because the engine keys types by it.
func (g *generator) validate() error {
	if err := g.registerNames(); err != nil {
		return err
	}
	if err := g.validateConstants(); err != nil {
		return err
	}
	if err := g.validateEvents(); err != nil {
		return err
	}
	for _, u := range g.Unions {
		if u.Type == (Type{}) {
			return fmt.Errorf("wiregen: union with tag %q names no Type", u.Tag)
		}
	}
	files, err := g.outputs()
	if err != nil {
		return err
	}
	g.files = files
	taken := map[string]string{}
	if g.o.tsDir != "" {
		if taken, err = g.claimIdents(); err != nil {
			return err
		}
	}
	if err := g.checkEndpoints(taken); err != nil {
		return err
	}
	g.taken = taken
	return g.validateOpenAPI()
}

// typeNames and enums share one bare-name space, each name also the type's
// TS name.
func (g *generator) registerNames() error {
	if err := g.nameInstances(); err != nil {
		return err
	}
	if err := g.registerTypes(); err != nil {
		return err
	}
	seen := g.bareNames
	g.enums = make(map[string]enumDef, len(g.Enums))
	for _, ref := range g.Enums {
		if role, ok := g.typeRoles[ref.Type.Name]; ok && g.typeNames[ref.Type.Name] == ref.Type.PkgPath {
			return fmt.Errorf("wiregen: %s %s.%s is an enum; it must be %s", role, ref.Type.PkgPath, ref.Type.Name, roleShape(role))
		}
		if err := g.registerName(seen, "enum", ref.Type); err != nil {
			return err
		}
		g.enums[ref.Type.Name] = enumDef{pkgPath: ref.Type.PkgPath}
	}
	return nil
}

// registerTypes fills typeNames from Types, then appends each type the
// endpoints, events, unions and the error envelope name that Types lacks, and
// records each referenced type's first role, filling bareNames for the enums
// to share.
func (g *generator) registerTypes() error {
	g.typeNames = make(map[string]string, len(g.Types))
	g.typeRoles = map[string]string{}
	seen := make(map[string]string, len(g.Types)+len(g.Enums))
	g.bareNames = seen
	for _, wt := range g.Types {
		if err := g.registerName(seen, "type", wt); err != nil {
			return err
		}
		g.typeNames[wt.Name] = wt.PkgPath
	}
	for _, ref := range g.referencedTypes() {
		if ref.wt == (Type{}) {
			continue
		}
		if pkg, ok := g.typeNames[ref.wt.Name]; ok && pkg == ref.wt.PkgPath {
			// Listed in Types too: the first role still names it in a refusal.
			if _, has := g.typeRoles[ref.wt.Name]; !has {
				g.typeRoles[ref.wt.Name] = ref.role
			}
			continue
		}
		if err := g.registerName(seen, ref.role, ref.wt); err != nil {
			return err
		}
		g.typeNames[ref.wt.Name] = ref.wt.PkgPath
		g.typeRoles[ref.wt.Name] = ref.role
		g.Types = append(g.Types, ref.wt)
	}
	return nil
}

// typeReference is a type the registry names outside Types, with the role
// an error about it names.
type typeReference struct {
	role string
	wt   Type
}

// referencedTypes lists the types the endpoints, events, unions and
// error envelope name, endpoints and events by name.
func (g *generator) referencedTypes() []typeReference {
	var refs []typeReference
	for i := range g.endpoints {
		e := &g.endpoints[i]
		for _, f := range []struct {
			role string
			wt   Type
		}{{roleParams, e.Params}, {roleQuery, e.Query}, {"Request", e.Request}} {
			refs = append(refs, typeReference{role: "endpoint " + e.Name + " " + f.role + " type", wt: f.wt})
		}
		for _, s := range e.successes() {
			refs = append(refs, typeReference{role: fmt.Sprintf("endpoint %s success %d Response type", e.Name, s.Status), wt: s.Response})
		}
		for _, er := range e.Errors {
			refs = append(refs, typeReference{role: fmt.Sprintf("error code %s detail type", er.Code), wt: er.detail})
		}
	}
	for _, ev := range g.Events {
		refs = append(refs, typeReference{role: fmt.Sprintf("event %q data type", ev.Name), wt: ev.Data})
	}
	for _, u := range g.Unions {
		refs = append(refs, typeReference{role: "union type", wt: u.Type})
		for _, c := range slices.Sorted(maps.Keys(u.PayloadTypes)) {
			refs = append(refs, typeReference{role: fmt.Sprintf("union case %q payload type", c), wt: u.PayloadTypes[c]})
		}
	}
	return append(refs, typeReference{role: "error envelope type", wt: g.errorEnvelope})
}

// eventsIdents are the names the events module exports.
var eventsIdents = []string{"EventFrame", "EventName", "EVENT_DECODERS", "decodeEventFrame"}

// checkOutputs refuses an option set that writes nothing, and an input only
// the TS files carry when no TS file is written.
func (g *generator) checkOutputs() error {
	if g.o.tsDir != "" {
		return nil
	}
	switch {
	case len(g.o.openAPIFiles) == 0:
		return errors.New("wiregen: Generate writes nothing: set WithOpenAPIFiles, WithTSDir or both")
	case g.Table == nil:
		return errors.New("wiregen: a Registry with no Table writes types only and needs WithTSDir")
	case len(g.Constants) > 0:
		return errors.New("wiregen: Registry.Constants are written to constants.gen.ts and need WithTSDir")
	case g.o.arbitraries:
		return errors.New("wiregen: WithArbitraries writes a TS file and needs WithTSDir")
	case g.o.deadsetRoot != "" || g.o.deadsetEdgesFile != "":
		return errors.New("wiregen: WithDeadsetEdges pairs Go symbols with TS files and needs WithTSDir")
	}
	return nil
}

// validateEvents rejects an event with no data, a duplicate name, or a name
// an SSE event field cannot carry (https://html.spec.whatwg.org/multipage/server-sent-events.html#parsing-an-event-stream).
func (g *generator) validateEvents() error {
	if len(g.Events) == 0 {
		return nil
	}
	seen := map[string]bool{}
	for _, ev := range g.Events {
		if ev.Name == "" || strings.ContainsAny(ev.Name, "\r\n") || !utf8.ValidString(ev.Name) {
			return fmt.Errorf("wiregen: event name %q must be non-empty valid UTF-8 with no line break", ev.Name)
		}
		if seen[ev.Name] {
			return fmt.Errorf("wiregen: event %q is registered twice", ev.Name)
		}
		seen[ev.Name] = true
		if ev.Data == (Type{}) {
			return fmt.Errorf("wiregen: event %q has no Data type", ev.Name)
		}
	}
	return nil
}

// registerName records wt's bare name in seen, keyed to its package, and
// rejects a type with no package or name, a bare name registered twice
// (wiregen keys types and enums by bare name), or, when TS files are
// written, a name TypeScript reserves, since the bare name is the TS name.
func (g *generator) registerName(seen map[string]string, role string, wt Type) error {
	if wt.PkgPath == "" || wt.Name == "" {
		return fmt.Errorf("wiregen: a registered %s %+v names no package-level type; register a named type", role, wt)
	}
	if g.o.tsDir != "" && tsReservedWords[wt.Name] {
		return fmt.Errorf("wiregen: %s takes the TS name %s, which TypeScript reserves; rename the Go type", g.goName(wt), wt.Name)
	}
	if prev, dup := seen[wt.Name]; dup {
		if prev == wt.PkgPath {
			return fmt.Errorf("wiregen: %s is registered twice", g.goName(wt))
		}
		return fmt.Errorf("wiregen: name %q is registered from two packages, %s and %s. wiregen keys types and enums by bare name, so rename one or register only one", wt.Name, prev, wt.PkgPath)
	}
	seen[wt.Name] = wt.PkgPath
	return nil
}

// Generate writes every generated file, bounded by ctx, which the package
// load runs under. Before creating anything it refuses two outputs that are
// one file, two generated identifiers of one name and, listing every field
// path, a field with no checked wire shape (docs/type-mapping.md). Every file is
// staged before any replaces its target; each replacement is atomic, a
// failure among them can leave a prefix replaced, and no temp outlives it.
// A nil r or ctx returns an error.
func (r *Registry) Generate(ctx context.Context, opts ...Option) error {
	if r == nil || ctx == nil {
		return errors.New("wiregen: Generate needs a non-nil Registry and context")
	}
	g, files, err := r.render(ctx, opts)
	if err != nil {
		return err
	}
	return writeFiles(ctx, g.o.tsDir, files)
}

func (r *Registry) render(ctx context.Context, opts []Option) (*generator, []genFile, error) {
	g, err := newGenerator(r, opts)
	if err != nil {
		return nil, nil, err
	}
	engine, err := newASTEngine(ctx, g)
	if err != nil {
		return nil, nil, err
	}
	if g.o.tsDir != "" {
		if claimErr := g.claimTypeIdents(engine, g.taken); claimErr != nil {
			return nil, nil, claimErr
		}
	}
	args, err := g.validateEndpointTypes(engine)
	if err != nil {
		return nil, nil, err
	}
	files, err := g.buildGenFiles(engine, args)
	return g, files, err
}

func (g *generator) buildGenFiles(engine *astEngine, args map[string]*endpointArgs) ([]genFile, error) {
	var doc string
	if len(g.o.openAPIFiles) > 0 {
		var err error
		if doc, err = g.renderOpenAPI(engine); err != nil {
			return nil, err
		}
		g.wireVersion = httpwire.WireVersion([]byte(doc))
	}
	files := slices.Clone(g.files)
	render := map[string]func(*strings.Builder){
		"types":       func(b *strings.Builder) { g.generateTypes(b, engine) },
		"decoders":    func(b *strings.Builder) { g.generateDecoders(b, engine) },
		"validators":  generateValidators,
		"events":      g.generateEvents,
		"constants":   g.generateConstants,
		"client":      func(b *strings.Builder) { g.generateClient(b, args, engine) },
		"arbitraries": func(b *strings.Builder) { g.generateArbitraries(b, engine) },
		roleOpenAPI:   func(b *strings.Builder) { b.WriteString(doc) },
	}
	if g.o.deadsetRoot != "" {
		edges, err := g.renderDeadsetEdges(engine, files)
		if err != nil {
			return nil, err
		}
		render[roleDeadsetEdges] = func(b *strings.Builder) { b.WriteString(edges) }
	}
	for i := range files {
		var b strings.Builder
		render[files[i].role](&b)
		files[i].content = b.String()
	}
	return files, nil
}

// validateConstants rejects a constant whose TS name, its TSName stripped to
// identifier characters, is empty, reserved for an ES-module binding or
// another constant's, and one past ±(2^53 - 1), which a TS number literal
// cannot hold exactly.
func (g *generator) validateConstants() error {
	claimed := map[string]string{}
	var errs []error
	for _, c := range g.Constants {
		id := sanitizeTSIdent(c.TSName)
		prev, taken := claimed[id]
		switch {
		case id == "":
			errs = append(errs, fmt.Errorf("wiregen: constant %q with value %d has no TS-identifier-safe characters in its TSName", c.TSName, c.Value))
		case esBindingReserved[id]:
			errs = append(errs, fmt.Errorf("wiregen: constant %q gives the TS name %q, which is reserved", c.TSName, id))
		case taken:
			errs = append(errs, fmt.Errorf("wiregen: constants %q and %q both give the TS name %q", prev, c.TSName, id))
		case int64(c.Value) < -maxSafeInteger || int64(c.Value) > maxSafeInteger:
			errs = append(errs, fmt.Errorf("wiregen: constant %q with value %d is past ±(2^53 - 1), which a TS number literal cannot hold exactly", c.TSName, c.Value))
		default:
			claimed[id] = c.TSName
		}
	}
	return errors.Join(errs...)
}
