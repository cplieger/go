package wiregen_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// declared lists every top-level name in the package's non-test files: each
// type, function, constant and variable, each method as Recv.Name and each
// Registry field as Registry.Field.
func declared(t *testing.T) map[string]bool {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				names[receiver(d)+d.Name.Name] = true
			case *ast.GenDecl:
				for _, s := range d.Specs {
					switch s := s.(type) {
					case *ast.TypeSpec:
						names[s.Name.Name] = true
						if st, ok := s.Type.(*ast.StructType); ok && s.Name.Name == "Registry" {
							for _, field := range st.Fields.List {
								for _, n := range field.Names {
									names["Registry."+n.Name] = true
								}
							}
						}
					case *ast.ValueSpec:
						for _, n := range s.Names {
							names[n.Name] = true
						}
					}
				}
			}
		}
	}
	return names
}

// receiver is "T." for a method on T or *T, and "" for a function.
func receiver(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return ""
	}
	typ := d.Recv.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	if id, ok := typ.(*ast.Ident); ok {
		return id.Name + "."
	}
	return ""
}

// TestRemoved holds the package to its clean breaks: each name and file
// listed here was removed whole and must not come back.
func TestRemoved(t *testing.T) {
	names := declared(t)
	for _, name := range []string{
		"Registry.Check", "Drift", "DriftKind", "DriftStale", "DriftMissing", "DriftExtra", "sameEdges", "readRegular", "storedName",
		"WireVersion",
		"Registry.DocumentOnly", "generator.checkDocumentOnly", "generator.clientEndpoints", "generator.clientEvents", "astEngine.clientTypes", "generator.clientRoots", "astEngine.reachTS",
		"Registry.TSNameOverride", "Registry.EnumTSNameOverride", "Registry.PathNameOverride", "generator.validateOverrideKeys", "generator.tsName", "generator.tsEnumName", "sanitizeTypeIdent",
		"Registry.Mappings", "Mapping", "generator.validateMappingsUsed", "kindMapped",
		"generator.mappingKey", "aliasKey", "mappedElemDecode", "arbMappedExpr", "usedIdents.opaqueExpr", "usedIdents.opaqueRefs", "isIdentReferenced", "isIdentChar",
		"checkDocumentRefs", "refCheck", "refWalk", "checkRef", "resolvesIn", "pointerTokens", "unescapeToken", "arrayIndex", "pointerToken", "schemaOne", "schemaList", "schemaMaps",
		"WithServers", "Server", "ServerVariable", "validateServers", "validateServer", "checkServerValues", "maxServerExpansions", "serverExpansions",
		"serverPathStart", "serverValues", "checkServerURL", "serverPlaceholders", "serverLiteral", "serverRuneRule", "badServerValue", "badServerRune", "serversValue",
		"WithValidatorsFile", "WithValidatorsImport", "WithArbitrariesFile", "WithArbitrariesImport", "WithTransportImport", "WithClientFile",
		"WithTypesFile", "WithDecodersFile", "WithEventsFile", "WithConstantsFile", "WithTypesImport", "WithHeaderComment",
		"options.resolve", "defaultHeaderComment", "moduleSpecifier",
		"tsExpect", "tsKeyedResult", "tsActionState", "tsPrepared",
		"isErrorCode",
		"feedRow", "personOnlyText", "ownHeaders", "maxIdempotencyKey",
		"generator.validateEndpoints", "validateEndpoint", "validateKind", "validateSuccesses", "validateSuccess", "validateSuccessBody",
		"isSuccess2xx", "endpointMethods", "claimRoute", "validateEndpointErrors", "validatePath", "placeholderAt", "badPathLiteral", "isHexDigit",
		"paramsFields", "listRefusal", "indexSchemes",
		"WithDeadsetEdges", "WithDeadsetEdgesFile", "options.edgesPath", "options.edgesOutput", "overEdgesCap",
		"roleDeadsetEdges", "deadsetEdgesFile", "edgePrefix", "edgeBecause", "defaultEdgesDescription", "edgesMaxBytes",
		"edge", "edgesDocument", "edgesDocument.encode", "readEdgesDocument", "generator.renderDeadsetEdges",
		"edgeScope", "generator.newEdgeScope", "generator.registeredPackages", "resolvedPath", "below",
		"edgeScope.hasPackage", "edgeScope.module", "packageScope", "goScope", "pathScope", "refUnsafe", "percentEncode", "manifestName",
		"edgeSet", "edgeSet.add", "generator.generatedEdges", "generator.typeEdges", "edgeSet.unionFields", "edgeSet.field", "edgeSet.member",
		"generator.enumEdges", "edgeSegment", "tsComponent", "isTSIdent",
		"embedInfo", "structDeclaration", "ownFields", "ownEmbeds",
		"answers", "embedsPointer",
	} {
		t.Run(name, func(t *testing.T) {
			if names[name] {
				t.Errorf("%s is still declared", name)
			}
		})
	}
	for _, file := range []string{
		"check.go", "check_test.go", "check_internal_test.go", "wireversion.go", "documentonly_internal_test.go", "servers_test.go", "golden_evidence_test.go",
		"deadset.go", "deadset_test.go", "deadset_refform_test.go", "deadset_fifo_test.go", "testdata/deadsetwire",
	} {
		t.Run(file, func(t *testing.T) {
			if _, err := os.Lstat(file); err == nil {
				t.Errorf("%s still exists", file)
			}
		})
	}
}

// TestRemovedFromOutput holds the generated client and the testdata
// transports to the action state's removal: none of these names comes back.
func TestRemovedFromOutput(t *testing.T) {
	for _, file := range []string{"testdata/golden/table/client.gen.ts", "testdata/client/api-client.ts", "testdata/client/fetch-client.ts"} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"KeyedOpts", "attempt", "KeyedResult", "ActionState", "Prepared", "Attempt", "outcomeOf", "nonce", "generation"} {
			t.Run(filepath.Base(file)+"/"+name, func(t *testing.T) {
				if regexp.MustCompile(`\b` + name + `\b`).Match(b) {
					t.Errorf("%s still holds %s", file, name)
				}
			})
		}
	}
}

// Generate decides whether a zero value answers a method from its type
// alone, so no function calls a method by reflection under a recover: a
// recovered nil dereference is fatal on some Windows hosts.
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
