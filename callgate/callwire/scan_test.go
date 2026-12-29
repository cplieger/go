package callwire_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// scanHeader declares what every fixture below shares: two constants and
// callgate's forwarding constructor, which builds a refusal from its
// parameter.
const scanHeader = `package callgate

import "github.com/cplieger/go/core/errcode"

const (
	CodeHeld   errcode.Code = "upstream_held"
	CodeCooled errcode.Code = "upstream_cooling"
)

type RefusedError struct {
	Code errcode.Code
}

type Gate struct{}

func (g *Gate) refuse(code errcode.Code, until time.Time) error {
	return &RefusedError{Code: code}
}

func cooled() error { return &RefusedError{Code: CodeCooled} }
`

func TestScanFixtures(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		stray     int
		unwritten []string
	}{
		{"constant", `func held(g *Gate) error { return g.refuse(CodeHeld, time.Time{}) }`, 0, nil},
		{"helper_literal", `func help(c errcode.Code) error { return &RefusedError{Code: c} }
func held() error { _ = CodeHeld; return help("upstream_new") }`, 1, []string{"CodeHeld"}},
		{"helper_refuse", `func help(g *Gate, c errcode.Code) error { return g.refuse(c, time.Time{}) }
func held(g *Gate) error { return help(g, CodeHeld) }`, 1, []string{"CodeHeld"}},
		{"reader_only", `func held(re *RefusedError) bool { return re.Code == CodeHeld }`, 0, []string{"CodeHeld"}},
		{"new", `func held() error { re := new(RefusedError); _ = CodeHeld; return re }`, 1, []string{"CodeHeld"}},
		{"assigned", `func held() error { re := &RefusedError{Code: CodeHeld}; re.Code = "upstream_new"; return re }`, 1, nil},
		{"positional", `func held() error { return &RefusedError{CodeHeld} }`, 1, []string{"CodeHeld"}},
		{"no_code", `func held() error { _ = CodeHeld; return &RefusedError{} }`, 1, []string{"CodeHeld"}},
		{"other_refuse", `type Other struct{}
func (o Other) refuse(c errcode.Code) error { return &RefusedError{Code: c} }
func held(o Other) error { return o.refuse(CodeHeld) }`, 1, nil},
		{"var", `func held() error { var re RefusedError; _ = CodeHeld; return &re }`, 1, []string{"CodeHeld"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "fixture.go", scanHeader+tt.body, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			declared, used, stray := scanFiles(t, fset, []*ast.File{f})
			if len(stray) != tt.stray {
				t.Errorf("stray = %v, want %d", stray, tt.stray)
			}
			var unwritten []string
			for _, name := range []string{"CodeCooled", "CodeHeld"} {
				if declared[name] == "" {
					t.Fatalf("scan missed the constant %s", name)
				}
				if !used[name] {
					unwritten = append(unwritten, name)
				}
			}
			if len(unwritten) != len(tt.unwritten) || (len(unwritten) == 1 && unwritten[0] != tt.unwritten[0]) {
				t.Errorf("unwritten = %v, want %v", unwritten, tt.unwritten)
			}
		})
	}
}
