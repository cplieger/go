package wiregen

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/types"
	"reflect"
	"strconv"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/jsonshape"
	"github.com/cplieger/go/jsonx/v2"
)

// bounds are the limits a field type declares through its bound methods.
// The binder calls the same methods, so the schema keywords and the
// generated validator checks have one source. pattern is never an app's: only
// the ,string option sets it, to one of httpwire's fixed patterns.
type bounds struct {
	// decimal is a ,string integer's lowest and highest value as decimal
	// text, which a uint64's top needs; nil for any other field.
	decimal  *[2]string
	pattern  string
	min, max int64
	minBytes int
	maxBytes int
	minItems int
	maxItems int
	hasRange bool
	hasCount bool
	// unique marks a set: Set() true, whose order and repeats carry no
	// meaning, so the binder sorts and deduplicates it.
	unique bool
}

// boundMethod is one method wiregen reads a bound from: its name and the
// basic kinds of its results.
type boundMethod struct {
	name    string
	results []types.BasicKind
}

// The bound method names, as httpwire's binder reads them.
const (
	methodRange = "Range"
	methodBytes = "Bytes"
	methodCount = "Count"
	methodSet   = "Set"
)

var boundMethods = []boundMethod{
	{methodRange, []types.BasicKind{types.Int64, types.Int64}},
	{methodBytes, []types.BasicKind{types.Int, types.Int}},
	{methodCount, []types.BasicKind{types.Int, types.Int}},
	{methodSet, []types.BasicKind{types.Bool}},
}

// namedBounds reads t's bound methods. Each must have a value receiver, its
// boundMethods signature, and a body that is one return of constants, which
// is what lets wiregen read the value without running the code.
func (e *astEngine) namedBounds(t *types.Named) (b *bounds, refusals []string) {
	for _, m := range boundMethods {
		vals, why, ok := e.boundValues(t, m)
		if why != "" {
			refusals = append(refusals, why)
		}
		if !ok {
			continue
		}
		if b == nil {
			b = &bounds{}
		}
		if why := b.set(m.name, vals); why != "" {
			refusals = append(refusals, why)
		}
	}
	return b, refusals
}

// patternRefusal is why a wire type may not declare Pattern() string: a
// document carries only httpwire's fixed patterns (httpwire.IsWirePattern),
// which both halves check alike, so no app pattern reaches a document.
const patternRefusal = "declares Pattern, which no check reads: a document carries only httpwire's fixed patterns, so make a fixed set of values an enum and any other shape an encoding.TextUnmarshaler with Bytes"

// declaresPattern reports whether t has a Pattern() string method, under
// either receiver.
func declaresPattern(t *types.Named) bool {
	obj, _, _ := types.LookupFieldOrMethod(t, true, t.Obj().Pkg(), "Pattern")
	fn, ok := obj.(*types.Func)
	return ok && boundSignature(fn.Signature(), []types.BasicKind{types.String})
}

// boundValues returns the constants method m of t returns; ok is false when
// t has no such method or it cannot be read, why saying which.
func (e *astEngine) boundValues(t *types.Named, m boundMethod) (vals []constant.Value, why string, ok bool) {
	obj, _, _ := types.LookupFieldOrMethod(t, true, t.Obj().Pkg(), m.name)
	fn, isFunc := obj.(*types.Func)
	if !isFunc {
		return nil, "", false
	}
	if _, ptr := fn.Signature().Recv().Type().(*types.Pointer); ptr {
		return nil, "has a pointer-receiver " + m.name + "; bound methods take a value receiver", false
	}
	if !boundSignature(fn.Signature(), m.results) {
		return nil, m.name + " is not a bound method's signature", false
	}
	vals, err := e.constReturns(fn)
	if err != nil {
		return nil, m.name + " " + err.Error(), false
	}
	return vals, "", true
}

// boundSignature reports whether sig takes nothing and returns exactly the
// basic kinds want.
func boundSignature(sig *types.Signature, want []types.BasicKind) bool {
	if sig.Params().Len() != 0 || sig.Results().Len() != len(want) {
		return false
	}
	for i, k := range want {
		b, ok := sig.Results().At(i).Type().(*types.Basic)
		if !ok || b.Kind() != k {
			return false
		}
	}
	return true
}

// constReturns returns the constant values of fn's body, which must be one
// return statement of constant expressions.
func (e *astEngine) constReturns(fn *types.Func) ([]constant.Value, error) {
	pkg := e.pkgs[fn.Pkg().Path()]
	if pkg == nil || pkg.TypesInfo == nil {
		return nil, fmt.Errorf("is declared in %s, which was not loaded from source", fn.Pkg().Path())
	}
	decl := funcDeclAt(pkg.Syntax, fn)
	if decl == nil || decl.Body == nil || len(decl.Body.List) != 1 {
		return nil, errNotConstReturn
	}
	ret, ok := decl.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != fn.Signature().Results().Len() {
		return nil, errNotConstReturn
	}
	vals := make([]constant.Value, 0, len(ret.Results))
	for _, expr := range ret.Results {
		tv, ok := pkg.TypesInfo.Types[expr]
		if !ok || tv.Value == nil {
			return nil, errNotConstReturn
		}
		vals = append(vals, tv.Value)
	}
	return vals, nil
}

var errNotConstReturn = errors.New("must be one return of constants")

// funcDeclAt returns the declaration of fn in files, or nil.
func funcDeclAt(files []*ast.File, fn *types.Func) *ast.FuncDecl {
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Pos() == fn.Pos() {
				return fd
			}
		}
	}
	return nil
}

// set records method name's values, returning why they are not a bound.
func (b *bounds) set(name string, vals []constant.Value) string {
	if name == methodSet {
		return b.markSet(vals[0])
	}
	ints := make([]int64, 0, len(vals))
	for _, v := range vals {
		n, exact := constant.Int64Val(v)
		if !exact {
			return name + " returns a constant outside int64"
		}
		ints = append(ints, n)
	}
	switch name {
	case methodRange:
		b.hasRange, b.min, b.max = true, ints[0], ints[1]
		if b.min > b.max {
			return fmt.Sprintf("Range %d to %d is empty", b.min, b.max)
		}
	case methodBytes, methodCount:
		lo, hi := ints[0], ints[1]
		// httpwire's Derive refuses the same ends (docs/binder.md). An end
		// is also written as a TypeScript number literal, exact only up
		// to 2^53 - 1.
		if lo < 0 || lo > hi || hi < 1 {
			return fmt.Sprintf("%s %d to %d is not 0 <= lo <= hi with hi >= 1", name, lo, hi)
		}
		if hi > jsonx.MaxSafeInteger {
			return fmt.Sprintf("%s ends at %d, past 2^53 - 1, the largest integer a TypeScript number holds exactly", name, hi)
		}
		if name == methodBytes {
			b.minBytes, b.maxBytes = int(lo), int(hi)
		} else {
			b.hasCount, b.minItems, b.maxItems = true, int(lo), int(hi)
		}
	}
	return ""
}

// markSet records a Set method's value, returning why it marks no set.
func (b *bounds) markSet(v constant.Value) string {
	if !constant.BoolVal(v) {
		return "Set answers false; an ordered list declares no Set"
	}
	b.unique = true
	return ""
}

// addKeywords writes b's JSON Schema keywords into s.
func (b *bounds) addKeywords(s map[string]any) {
	if b == nil {
		return
	}
	if b.hasRange {
		s["minimum"], s["maximum"] = b.min, b.max
	}
	if b.maxBytes > 0 {
		s["maxLength"], s[maxBytesKeyword] = b.maxBytes, b.maxBytes
		if b.minBytes > 0 {
			s[minBytesKeyword] = b.minBytes
		}
	}
	if b.pattern != "" {
		s[kwPattern] = b.pattern
	}
	if b.hasCount {
		s["minItems"], s["maxItems"] = b.minItems, b.maxItems
	}
	if b.unique {
		s[kwUniqueItems] = true
	}
}

// misfits returns why b, declared by t, cannot bound a value of fi's shape,
// one reason per bound: Range bounds a signed integer within its kind's
// range, Bytes a string, Count a slice, and Set a slice of members with wire
// text of their own.
func (b *bounds) misfits(t *types.Named, fi *fieldInfo) []string {
	var why []string
	switch r := fi.IntRange; {
	case !b.hasRange:
	case fi.Kind == kindUint:
		// httpwire refuses it on every table type (typeRangeProblem).
		why = append(why, "declares Range, which only a signed integer type takes")
	case fi.Kind != kindInt:
		why = append(why, "declares Range, which bounds an integer type")
	case b.min > b.max:
		// namedBounds refused it as empty.
	case r != nil && (b.min < r[0] || b.max > r[1]):
		why = append(why, fmt.Sprintf("Range %d to %d is not within %d to %d, its kind's range", b.min, b.max, r[0], r[1]))
	}
	if b.maxBytes > 0 && fi.Kind != kindString {
		why = append(why, "declares Bytes, which bounds a string type")
	}
	if b.hasCount && fi.Kind != kindSlice {
		why = append(why, "declares Count, which bounds a slice type")
	}
	switch {
	case !b.unique:
	case fi.Kind != kindSlice:
		why = append(why, "declares Set, which marks a slice type")
	default:
		if m := setMembersRefusal(t); m != "" {
			why = append(why, m)
		}
	}
	return why
}

// setMembersRefusal is why slice type t cannot be a set, or "": the binder
// sorts a set's members by their wire text, which only a string, integer or
// bool that does not encode or decode itself states as its value (httpwire
// docs/binder.md). A uint8 slice is base64 text, no list.
func setMembersRefusal(t *types.Named) string {
	const why = "declares Set over members with no wire text of their own; a set's members are strings, integers or bools"
	st, ok := t.Underlying().(*types.Slice)
	if !ok {
		return ""
	}
	elem := st.Elem()
	if c := jsonCodecs(elem); c.Write != jsonshape.CodecKind || c.Read != jsonshape.CodecKind {
		return why
	}
	b, ok := elem.Underlying().(*types.Basic)
	if !ok || b.Kind() == types.Uint8 || b.Kind() == types.Uintptr || b.Info()&(types.IsString|types.IsInteger|types.IsBoolean) == 0 {
		return why
	}
	return ""
}

// checkedBounds is the bounds the schema and the decoder check: an integer's
// declared Range narrowed to its IntRange, or that range when it declares
// none. Every other field's Bounds is returned as is.
func (fi *fieldInfo) checkedBounds() *bounds {
	r := fi.IntRange
	if r == nil || (fi.Kind != kindInt && fi.Kind != kindUint) {
		return fi.Bounds
	}
	c := bounds{}
	if fi.Bounds != nil {
		c = *fi.Bounds
	}
	lo, hi := r[0], r[1]
	if c.hasRange {
		lo, hi = max(lo, c.min), min(hi, c.max)
	}
	c.hasRange, c.min, c.max = true, lo, hi
	return &c
}

// wideRefusal is why an integer whose checked range passes ±(2^53 - 1) cannot
// cross: a JavaScript number is exact only within it
// (https://tc39.es/ecma262/#sec-number.max_safe_integer).
const wideRefusal = "can pass ±(2^53 - 1), past which a JavaScript number is not exact; give its type a Range within that, or send the field as decimal text with ,string"

// refuseWide refuses fi when it is an integer whose checked range passes
// ±(2^53 - 1).
func (fi *fieldInfo) refuseWide() {
	if fi.Kind != kindInt && fi.Kind != kindUint {
		return
	}
	if c := fi.checkedBounds(); c.min < -jsonx.MaxSafeInteger || c.max > jsonx.MaxSafeInteger {
		fi.refuse(wideRefusal)
	}
}

// libraryTypes are httpwire's own wire types with integer members, whose
// ranges httpwire.Bounds answers by reflect type; every List instance has
// List's.
var libraryTypes = map[string]reflect.Type{
	"Envelope":      reflect.TypeFor[httpwire.Envelope](),
	"EnvelopeRange": reflect.TypeFor[httpwire.EnvelopeRange](),
	"List":          reflect.TypeFor[httpwire.List[struct{}]](),
	"Upstream":      reflect.TypeFor[httpwire.Upstream](),
}

// libraryBounds is the range httpwire.Bounds states for field f, of wire
// name wire, of one of httpwire's own types; nil for any other field.
func libraryBounds(f *types.Var, wire string) *bounds {
	pkg := f.Pkg()
	if pkg == nil || pkg.Path() != libraryTypes["Envelope"].PkgPath() {
		return nil
	}
	f = f.Origin()
	for name, rt := range libraryTypes {
		obj := pkg.Scope().Lookup(name)
		if obj == nil {
			continue
		}
		st, ok := obj.Type().Underlying().(*types.Struct)
		if !ok || !declares(st, f) {
			continue
		}
		if r, ok := httpwire.Bounds(rt); ok {
			if ib, ok := r[wire]; ok {
				return &bounds{hasRange: true, min: ib.Min, max: ib.Max}
			}
		}
	}
	return nil
}

func declares(st *types.Struct, f *types.Var) bool {
	for field := range st.Fields() {
		if field == f {
			return true
		}
	}
	return false
}

// validatorCheck returns the TS expression that checks the value expr
// against b at path, or expr unchanged when b is nil.
func (b *bounds) validatorCheck(expr, path string, used *usedIdents) string {
	if b == nil {
		return expr
	}
	if b.hasRange {
		used.helper("checkRange")
		expr = "checkRange(" + expr + ", " + strconv.FormatInt(b.min, 10) + ", " + strconv.FormatInt(b.max, 10) + ", " + path + ")"
	}
	if b.maxBytes > 0 {
		used.helper("checkBytes")
		expr = "checkBytes(" + expr + ", " + strconv.Itoa(b.minBytes) + ", " + strconv.Itoa(b.maxBytes) + ", " + path + ")"
	}
	if b.pattern != "" {
		used.helper("checkPattern")
		expr = "checkPattern(" + expr + ", " + jsString(b.pattern) + ", " + path + ")"
	}
	if b.decimal != nil {
		used.helper("checkDecimal")
		expr = "checkDecimal(" + expr + ", \"" + b.decimal[0] + "\", \"" + b.decimal[1] + "\", " + path + ")"
	}
	if b.hasCount {
		used.helper("checkCount")
		expr = "checkCount(" + expr + ", " + strconv.Itoa(b.minItems) + ", " + strconv.Itoa(b.maxItems) + ", " + path + ")"
	}
	if b.unique {
		used.helper("checkUnique")
		expr = "checkUnique(" + expr + ", " + path + ")"
	}
	return expr
}

// refusesNull reports whether a collection bounded by b may not be null:
// encoding/json decodes null to an empty collection, below a lower bound.
func (b *bounds) refusesNull() bool { return b != nil && b.hasCount && b.minItems >= 1 }

// keyCheck wraps expr, fi's decoded map, in the check of its integer keys,
// at path; expr as is for a map whose keys are strings.
func (fi *fieldInfo) keyCheck(expr, path string, used *usedIdents) string {
	r := fi.KeyRange
	if r == nil {
		return expr
	}
	used.helper("checkKeys")
	return "checkKeys(" + expr + ", " + jsString(fi.KeyPattern) + ", \"" + r[0] + "\", \"" + r[1] + "\", " + path + ")"
}
