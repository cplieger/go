package httpwire_test

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

// A Keyed row is JSON only and keeps no answer past its bound, so nothing
// of a Raw capture, a spooled body or an answer kept without its body is
// left to call.
func TestKeyedRawAndOversizeAreGone(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{"KeepWritten", "WithSpoolDir", "OutcomeOversize"} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
	for _, field := range []string{"Oversize", "BodySum"} {
		if _, ok := reflect.TypeFor[httpwire.KeptAnswer]().FieldByName(field); ok {
			t.Errorf("KeptAnswer still has %s", field)
		}
	}
	if slices.Contains(httpwire.CatalogCodes(newCatalog(t)), "idempotency_answer_too_large") {
		t.Error("the catalog still holds idempotency_answer_too_large")
	}
}

// packageDecls answers each top-level name the package's non-test files
// declare, with the file declaring it.
func packageDecls(t *testing.T) map[string]string {
	t.Helper()
	return dirDecls(t, ".")
}

// dirDecls is packageDecls for the package in dir.
func dirDecls(t *testing.T, dir string) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			for _, name := range declaredNames(d) {
				out[name] = path
			}
		}
	}
	return out
}

func declaredNames(d ast.Decl) []string {
	var names []string
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil {
			names = append(names, d.Name.Name)
		} else {
			names = append(names, recvName(d.Recv.List[0].Type)+"."+d.Name.Name)
		}
	case *ast.GenDecl:
		for _, s := range d.Specs {
			switch s := s.(type) {
			case *ast.ValueSpec:
				for _, n := range s.Names {
					names = append(names, n.Name)
				}
			case *ast.TypeSpec:
				names = append(names, s.Name.Name)
			}
		}
	}
	return names
}

// recvName is a method receiver's type name, without its pointer or type
// parameters.
func recvName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.StarExpr:
		return recvName(e.X)
	case *ast.IndexExpr:
		return recvName(e.X)
	case *ast.IndexListExpr:
		return recvName(e.X)
	case *ast.Ident:
		return e.Name
	}
	return ""
}

// A Raw or Redirect row binds only through BindProducer, whose error
// return reports a failure after the answer started.
func TestBindRawIsGone(t *testing.T) {
	if path, ok := packageDecls(t)["BindRaw"]; ok {
		t.Errorf("%s: BindRaw is still declared", path)
	}
}

// Mount and Cacheable are not part of this API; a later tag replaces
// mounts with wrapping bindings and adds Cacheable back on Public rows.
func TestMountAndCacheableAreGone(t *testing.T) {
	if _, ok := reflect.TypeFor[httpwire.Table]().FieldByName("Mounts"); ok {
		t.Error("Table still has Mounts")
	}
	if _, ok := reflect.TypeFor[httpwire.Endpoint]().FieldByName("Cacheable"); ok {
		t.Error("Endpoint still has Cacheable")
	}
	if path, ok := packageDecls(t)["Mount"]; ok {
		t.Errorf("%s: Mount is still declared", path)
	}
}

// An open check's answer is its app's own type: the server holds no
// Checked answer to rules, and no corpus pins one.
func TestOpenCheckIsGone(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{
		"Checked", "SourceCheck", "CheckAnswer", "CheckSame", "CheckUpdated", "CheckGone", "CheckError",
		"NotStored", "NotStoredSuperseded", "NotStoredUnwritable",
	} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
	for _, path := range []string{"web/testdata/checked.json", "testdata/openapi/checked.json"} {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is still present (stat: %v)", path, err)
		}
	}
}

// A person action is named by the row that lists it, so httpwire holds no
// set of names.
func TestPersonActionConstantsAreGone(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{
		"PersonSignInMethods", "PersonTrustedProxies", "PersonKeyRotate",
		"PersonAdminAccount", "PersonSecretRetarget", "PersonAccountsArchive",
		"wholeRowActions", "inRowActions", "isInRowAction",
	} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
}

// Any write may answer outcome_unknown, so httpwiretest no longer fails an
// unkeyed one that can.
func TestUnkeyedOutcomesCheckIsGone(t *testing.T) {
	declared := dirDecls(t, "httpwiretest")
	for _, name := range []string{"checker.unkeyedOutcomes", "codeOutcomeUnknown"} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
}

// A catalog is built whole in one NewCatalog call, so nothing changes it
// after.
func TestCatalogSettersAreGone(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{
		"Catalog.SetPreLookup", "Catalog.Add", "Catalog.AddOwned", "Catalog.SetRemediation",
		"SetDetail", "Catalog.freeze", "errFrozen",
	} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
	if _, ok := reflect.TypeFor[httpwire.Catalog]().FieldByName("frozen"); ok {
		t.Error("Catalog still has frozen")
	}
}

// A store outage reaches the wire through the row's owner or its Guard, so
// no gate answers one for every row.
func TestOutageGateIsGone(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{"WithOutage", "API.outage"} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
	if _, ok := reflect.TypeFor[httpwire.Endpoint]().FieldByName("DuringOutage"); ok {
		t.Error("Endpoint still has DuringOutage")
	}
}

// Every bound states both ends: Bytes for a string, Count for every list.
func TestOneEndedBoundsAreGone(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{"maxBytes", "listed", "Cursor.MaxBytes"} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
}

// A recovery logs slogx.PanicAttrs, the one panic renderer.
func TestPanicRendererIsGone(t *testing.T) {
	if path, ok := packageDecls(t)["panicStack"]; ok {
		t.Errorf("%s: panicStack is still declared", path)
	}
}

func TestHTTPSFlagIsGone(t *testing.T) {
	if _, ok := reflect.TypeFor[httpwire.Access]().FieldByName("HTTPS"); ok {
		t.Error("Access still has HTTPS")
	}
}

// Restore is an offline step with the app stopped, so nothing quiets a
// running API and no writer answers maintenance.
func TestQuiesceIsGone(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{
		"API.Quiesce", "Quiet", "QuietWrites", "QuietAll", "Quiescer", "errQuiesced",
		"quietState", "API.quieted", "maintenance", "codeMaintenance",
	} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
	if _, ok := reflect.TypeFor[httpwire.API]().FieldByName("quiet"); ok {
		t.Error("API still has quiet")
	}
	cat, err := httpwire.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cat.Lookup("maintenance"); ok {
		t.Error("the catalog still holds maintenance")
	}
}

// The Go type is the only request check and New only serves and hashes
// the document, so nothing parses or walks one.
func TestSchemaInterpreterIsGone(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{
		"ParseSchema", "Schema", "Schema.CheckBody", "Schema.CheckParam", "Schema.checkParamItem", "node", "parser",
		"newChecker.errorCodes", "newChecker.codeFlags", "newChecker.shapes",
		"newChecker.schemes", "newChecker.security", "newChecker.decodedParts", "shapeWalk", "paramValue",
	} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
	if _, ok := reflect.TypeFor[httpwire.API]().FieldByName("schema"); ok {
		t.Error("API still has schema")
	}
	for _, file := range []string{"schema.go", "schemanode.go", "docshape.go"} {
		if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s still exists", file)
		}
	}
}

// Wire-Version hashes the committed bytes, so nothing normalizes a document
// first.
func TestWireVersionNormalFormIsGone(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{
		"normalizer", "dropDocs", "member", "eachMember", "eachItem", "normDocument", "normComponents",
		"normServer", "normPathItem", "normOperation", "normCallback", "normParameter", "normRequestBody",
		"normResponse", "normHeader", "normMedia", "normEncoding", "normSchema",
		"subschemaKeywords", "subschemaListKeywords", "subschemaMapKeywords",
	} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
	for _, file := range []string{"wireversion_fuzz_test.go", "testdata/openapi/wireversion.json"} {
		if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s still exists", file)
		}
	}
}

// A tag is the store's opaque bytes, so httpwire holds no tag type and no
// epoch token, and Call.IfMatch is the text If-Match quoted.
func TestTagTypeIsGone(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{"Tag", "OpenToken", "Tag.String", "Tag.MarshalText", "Tag.UnmarshalText", "errTag"} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
	if f, ok := reflect.TypeFor[httpwire.Call[struct{}, struct{}, struct{}, struct{}]]().FieldByName("IfMatch"); !ok || f.Type.Kind() != reflect.String {
		t.Errorf("Call.IfMatch is %v, want a string", f.Type)
	}
	for _, file := range []string{"tag_test.go", "tag_fuzz_test.go"} {
		if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s still exists", file)
		}
	}
}

// The Guard returns a value the binder writes: it holds no writer and no
// next handler, the principal it admits carries the credential, hint and
// owner, and the Shape and Person parts are optional interfaces.
func TestTheWrappingGuardIsGone(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{
		"guarded", "guardWriter", "handlerMark.enter", "handlerMark.latch", "stageGuard",
		"WithCredential", "CredentialOf", "CursorOwnerOf", "API.resolveHint", "principalKind",
	} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
	guard := reflect.TypeFor[httpwire.Guard]()
	for _, method := range []string{"Wrap", "Shape", "Shapes", "Admits", "AccountHint", "Scheme", "Person"} {
		if _, ok := guard.MethodByName(method); ok {
			t.Errorf("Guard still has %s", method)
		}
	}
	for _, file := range []string{"guard_latch_test.go", "guard_copies_test.go"} {
		if _, err := os.Stat(file); err == nil {
			t.Errorf("%s is still present", file)
		}
	}
}

// Every answer goes through one binder-owned writer: the commit, row and
// held writers are one type.
func TestOneWriterIsLeft(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{"commitWriter", "answerWriter", "heldWriter"} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
}

// One strip removes every table scheme's credential before the handler,
// so the per-scheme filter and its cookie rewriter are left to call.
func TestOneCredentialStripIsLeft(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{"onlyScheme", "dropCookies"} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
}

// errcode's Field is the one field-error fact: httpwire's own
// field type, its range, units, constructor and field-code constants are
// left to call.
func TestHttpwireFieldErrorIsGone(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{
		"FieldError", "FieldRange", "RangeUnit", "RangeUnit.Values", "RangeValue", "RangeCharacters", "RangeBytes", "RangeItems", "OutOfRange",
		"FieldCodeMalformed", "FieldCodeRequired", "FieldCodeUnknown", "FieldCodeEnum", "FieldCodeUnion", "FieldCodeRange", "FieldCodePattern",
	} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
}

// The store answers two calls and judges each record's Expires by its own
// clock (replay-record "The store"), so its hold, sweep and mark calls,
// the holder and credential sums, the binder's clock and the tombstone
// grace are left to call, and a record carries its credential's digest.
func TestTheTwoMethodStore(t *testing.T) {
	st := reflect.TypeFor[httpwire.IdempotencyStore]()
	var methods []string
	for m := range st.Methods() {
		methods = append(methods, m.Name)
		for in := range m.Type.Ins() {
			if in == reflect.TypeFor[time.Time]() {
				t.Errorf("IdempotencyStore.%s still takes a time", m.Name)
			}
		}
	}
	if !slices.Equal(methods, []string{"Confirm", "Load"}) {
		t.Errorf("IdempotencyStore has %v, want [Confirm Load]", methods)
	}
	declared := packageDecls(t)
	for _, name := range []string{"HolderSum", "CredentialSum", "SlotGrace", "latest", "keyedRuns.nowLocked", "keyedRuns.now", "keyedRuns.dropHolds", "sweepEvery"} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
	if f, ok := reflect.TypeFor[httpwire.KeptAnswer]().FieldByName("Credential"); !ok || f.Type != reflect.TypeFor[[32]byte]() {
		t.Error("KeptAnswer has no Credential [32]byte")
	}
	var fields []string
	for f := range reflect.TypeFor[httpwire.IdempotencyKey]().Fields() {
		fields = append(fields, f.Name)
	}
	if !slices.Equal(fields, []string{"Row", "Key"}) {
		t.Errorf("IdempotencyKey has %v, want [Row Key]", fields)
	}
}

// One claim per (row, key) and a count per request leave no hold, join,
// wait on a lookup or reserve of lookup-only claims, and the per-credential
// count is a constant (replay-record "Admission and settlement", "The kept
// answer"), so nothing publishes how a concurrent duplicate is met.
func TestOneClaimPerKey(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{"OutcomeJoined", "API.join", "API.held", "API.heldRecord", "claimState", "claimHeld", "claimJoin", "claimWait", "spareCred", "spareAll", "keyedRuns.publish", "keyedRuns.endLookup"} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
	for typ, field := range map[reflect.Type]string{
		reflect.TypeFor[httpwire.IdempotencyOptions](): "MaxPerCredential",
		reflect.TypeFor[httpwire.IdempotencyPolicy]():  "Concurrent",
	} {
		if _, ok := typ.FieldByName(field); ok {
			t.Errorf("%s still has %s", typ, field)
		}
	}
}

// Lookup and settlement check a record against nothing but its credential
// and fingerprint (replay-record "Admission and settlement"), so no record
// is stale or expired at replay and no record is marked Unconfirmed.
func TestNoRecordCrossChecks(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{"API.staleRefusal", "keyedRuns.logOnce", "codeRecordStale", "codeRecordExpired"} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
	if _, ok := reflect.TypeFor[httpwire.KeptAnswer]().FieldByName("Unconfirmed"); ok {
		t.Error("KeptAnswer still has Unconfirmed")
	}
	for _, code := range []errcode.Code{"idempotency_record_stale", "idempotency_record_expired"} {
		if slices.Contains(httpwire.CatalogCodes(newCatalog(t)), code) {
			t.Errorf("the catalog still holds %s", code)
		}
	}
}

// Permission is checked at admission only (replay-record "Permission is
// checked at admission only", SIMP-15), so a record names no scope and no
// replay-time check is left to call.
func TestNoPermissionAtReplay(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{"ReplayCheck", "SetReplayScope", "RequestScope"} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
	if _, ok := reflect.TypeFor[httpwire.KeptAnswer]().FieldByName("Scope"); ok {
		t.Error("KeptAnswer still has Scope")
	}
}

// The fingerprint hashes the body bytes as received (replay-record "The
// fingerprint", SIMP-44), so no canonical form of a body is left to write.
func TestNoCanonicalBody(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{"canonicalJSON", "canonicalValue", "canonicalObject", "canonicalString", "canonicalNumber", "addExponent", "addDigits", "subDigits"} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
}

// New keeps no registry of the stores it was given and no observer of
// replays (SIMP-42, 43; simplify-build-delta "Registry and observer"): a
// store is any non-nil IdempotencyStore, and an app counts outcomes from
// its own logs.
func TestNoStoreRegistryOrObserver(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{"boundStores", "bindStore", "IdempotencyOutcome", "IdempotencyEvent", "OutcomeReplayed", "OutcomeReused", "keyedRuns.event"} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
	if _, ok := reflect.TypeFor[httpwire.IdempotencyOptions]().FieldByName("Observer"); ok {
		t.Error("IdempotencyOptions still has Observer")
	}
}

// A Keyed row names no result read, and x-idempotency publishes the row's
// window only, since its scope and what it keeps are the same on every row
// (RULINGS addendum 5 Dec 11:3x; simplify-build-delta "Endpoint.Result",
// "x-idempotency").
func TestNoResultOrConstantPolicy(t *testing.T) {
	for _, c := range []struct {
		typ   reflect.Type
		field string
	}{
		{reflect.TypeFor[httpwire.Endpoint](), "Result"},
		{reflect.TypeFor[httpwire.IdempotencyPolicy](), "Scope"},
		{reflect.TypeFor[httpwire.IdempotencyPolicy](), "Kept"},
		{reflect.TypeFor[httpwire.IdempotencyPolicy](), "Result"},
	} {
		if _, ok := c.typ.FieldByName(c.field); ok {
			t.Errorf("%s still has %s", c.typ, c.field)
		}
	}
}

// New serves Keyed rows now that the engine is the replay record's, so no
// hook letting a test serve them is left (PLAN K10).
func TestNoKeyedServingHook(t *testing.T) {
	for dir, names := range map[string][]string{".": {"keyedServed", "withKeyed"}, "internal/wirelink": {"AllowKeyed"}} {
		declared := dirDecls(t, dir)
		for _, name := range names {
			if path, ok := declared[name]; ok {
				t.Errorf("%s: %s is still declared", path, name)
			}
		}
	}
}

// Derive decides whether a zero value answers a method from its type alone,
// so no function calls a method by reflection under a recover (PLAN K10h,
// go-runtime-owner 9568: a recovered nil dereference is fatal on some
// Windows hosts).
func TestNoRecoveredReflectiveCall(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			var recovers, calls bool
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch f := c.Fun.(type) {
				case *ast.Ident:
					recovers = recovers || f.Name == "recover"
				case *ast.SelectorExpr:
					calls = calls || f.Sel.Name == "Call" || f.Sel.Name == "CallSlice"
				}
				return true
			})
			if recovers && calls {
				t.Errorf("%s: %s calls a method by reflection under a recover", path, fn.Name.Name)
			}
		}
	}
}

// httpserver's gates are the one cross-origin check, so httpwire keeps no
// origin list and mounts no check of its own.
func TestOwnCrossOriginCheckIsGone(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{"WithOrigins", "mountsCrossOrigin", "credentialCookies"} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
}
