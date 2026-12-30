package httpservertest

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
)

// recordingTB keeps the failures a check reports instead of failing the test
// that runs it. Fatalf ends the goroutine as testing's does, so a check runs
// through record.
type recordingTB struct {
	testing.TB
	errors []string
	fatal  string
}

func (*recordingTB) Helper() {}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *recordingTB) Fatalf(format string, args ...any) {
	r.fatal = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// failures joins every failure a check reported.
func (r *recordingTB) failures() string {
	return strings.Join(append(slices.Clone(r.errors), r.fatal), "\n")
}

// record runs check on its own goroutine against a recordingTB.
func record(t *testing.T, check func(testing.TB)) *recordingTB {
	t.Helper()
	r := &recordingTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		check(r)
	}()
	<-done
	return r
}

const fixtureDir = "testdata/codespecs/app"

// fixtureCodes are the codes the app fixture writes. registered_code (passed
// to another package's function), map_key_code, bare_list_code (a slice no
// struct holds), unwritten_code and the two lookalike codes are not among
// them.
var fixtureCodes = []errcode.Code{
	"array_code", "concat_code", "const_code", "constructor_code",
	"converted_code", "envelope_code", "field_code", "func_type_code",
	"literal_code", "option_code", "other_struct_code", "other_value_code",
	"paren_code", "positional_code", "responder_code", "row_list_code",
	"second_variadic_code", "shared_code", "variadic_code",
}

func TestWrittenCodesFindsEachWriterShape(t *testing.T) {
	scan, err := scanCodes(t.Context(), fixtureDir)
	if err != nil {
		t.Fatalf("scanCodes: %v", err)
	}
	got := scan.written
	if keys := slices.Sorted(maps.Keys(got)); !slices.Equal(keys, fixtureCodes) {
		t.Errorf("written codes = %q, want %q", keys, fixtureCodes)
	}
	if at := got["literal_code"]; !strings.Contains(at, "app.go:") {
		t.Errorf("position of literal_code = %q, want it in app.go", at)
	}
}

// TestWrittenCodesIgnoresAnotherPackagesCode holds the package-path half of
// the type-identity comparison: the app fixture writes two codes through a
// Code named as errcode's but declared in another package, as a function
// argument and as a struct field, and neither is a code written.
func TestWrittenCodesIgnoresAnotherPackagesCode(t *testing.T) {
	scan, err := scanCodes(t.Context(), fixtureDir)
	if err != nil {
		t.Fatalf("scanCodes: %v", err)
	}
	for _, code := range []errcode.Code{"lookalike_arg_code", "lookalike_field_code"} {
		if at, ok := scan.written[code]; ok {
			t.Errorf("%q is written at %s, want a Code from another package path to match nothing", code, at)
		}
	}
}

const fieldsDir = "testdata/codespecs/fields"

// TestWrittenCodesSkipsFieldCodes holds that an errcode.Field's Code, which
// travels inside an envelope's fields, is never a code written, while every
// other struct's errcode.Code field still is, an elided &T{} included.
func TestWrittenCodesSkipsFieldCodes(t *testing.T) {
	scan, err := scanCodes(t.Context(), fieldsDir)
	if err != nil {
		t.Fatalf("scanCodes: %v", err)
	}
	tests := []struct {
		name    string
		code    errcode.Code
		written bool
	}{
		{name: "a keyed errcode.Field", code: errcode.FieldRequired},
		{name: "a positional errcode.Field", code: errcode.FieldUnknown},
		{name: "an errcode.Field through an alias", code: errcode.FieldRange},
		{name: "an errcode.Field elided in a slice", code: errcode.FieldEnum},
		{name: "an errcode.Field elided in a pointer slice", code: errcode.FieldPattern},
		{name: "an errcode.Field carrying an own-row code", code: "own_row_code"},
		{name: "an envelope beside them", code: "envelope_code", written: true},
		{name: "an own struct holding a code", code: "held_code", written: true},
		{name: "an own struct embedding a code", code: "embedded_code", written: true},
		{name: "an own struct elided in a pointer slice", code: "elided_ptr_code", written: true},
		{name: "an own struct elided in a pointer array", code: "elided_array_ptr_code", written: true},
		{name: "an own struct elided in a pointer map", code: "elided_map_ptr_code", written: true},
		{name: "an own struct elided through a named pointer", code: "named_ptr_code", written: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if at, ok := scan.written[tt.code]; ok != tt.written {
				t.Errorf("%q written = %t (at %q), want %t", tt.code, ok, at, tt.written)
			}
		})
	}
}

// fixtureStatuses are the constant statuses the app fixture writes its
// status-checked codes with; every other code is given 400.
var fixtureStatuses = map[errcode.Code]int{
	"literal_code": 404, "const_code": 409, "converted_code": 409, "responder_code": 410,
	"shared_code": 409, "concat_code": 409, "paren_code": 409, "other_value_code": 410,
}

func specsFor(codes ...errcode.Code) map[errcode.Code]errcode.Spec {
	m := make(map[errcode.Code]errcode.Spec, len(codes))
	for _, c := range codes {
		status, ok := fixtureStatuses[c]
		if !ok {
			status = 400
		}
		m[c] = errcode.Spec{Status: status}
	}
	return m
}

const statusDir = "testdata/codespecs/status"

func TestCheckCodeSpecsStatuses(t *testing.T) {
	specs := map[errcode.Code]errcode.Spec{
		"matched_code": {Status: 404}, "wrapped_code": {Status: 409}, "split_code": {Status: 400},
		"variable_code": {Status: 400}, "unset_code": {}, "after_code": {Status: 400}, "variadic_code": {Status: 400},
		"wait_code": {Status: 429}, "slots_code": {Status: 429}, "short_code": {Status: 400},
	}
	r := record(t, func(tb testing.TB) { CheckCodeSpecs(tb, statusDir, specs) })
	if r.fatal != "" {
		t.Fatalf("fatal = %q", r.fatal)
	}
	want := []string{
		`status.go:37:54 writes code "split_code" with status 422, but its errcode.Spec Status is 400`,
		`status.go:39:41 writes code "unset_code" with status 418, but its errcode.Spec Status is 0`,
		`status.go:44:46 writes code "short_code" with status 422, but its errcode.Spec Status is 400`,
	}
	if len(r.errors) != len(want) {
		t.Fatalf("failures = %q, want exactly %q", r.errors, want)
	}
	for i, w := range want {
		if !strings.HasSuffix(r.errors[i], w) {
			t.Errorf("failure %d = %q, want it to end %q", i, r.errors[i], w)
		}
	}
}

func TestCheckCodeSpecs(t *testing.T) {
	t.Run("exact set passes", func(t *testing.T) {
		r := record(t, func(tb testing.TB) { CheckCodeSpecs(tb, fixtureDir, specsFor(fixtureCodes...)) })
		if len(r.errors) != 0 || r.fatal != "" {
			t.Errorf("failures = %q %q, want none", r.errors, r.fatal)
		}
	})
	t.Run("missing and extra codes are named", func(t *testing.T) {
		r := record(t, func(tb testing.TB) {
			kept := slices.DeleteFunc(slices.Clone(fixtureCodes), func(c errcode.Code) bool { return c == "const_code" })
			CheckCodeSpecs(tb, fixtureDir, specsFor(append(kept, "never_written")...))
		})
		joined := strings.Join(r.errors, "\n")
		if len(r.errors) != 2 || !strings.Contains(joined, `"const_code"`) || !strings.Contains(joined, `"never_written"`) {
			t.Errorf("failures = %q, want one for const_code and one for never_written", r.errors)
		}
		if !strings.Contains(joined, "another major of errcode or httpserver") {
			t.Errorf("failures = %q, want the unanswered key to name a write through another major as a cause", r.errors)
		}
	})
	t.Run("a package that does not compile is fatal", func(t *testing.T) {
		// The fixture is its own module, outside any go.work the run inherits.
		t.Setenv("GOWORK", "off")
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module broken\n\ngo 1.27\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "broken.go"), []byte("package broken\n\nvar x int = \"text\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := record(t, func(tb testing.TB) { CheckCodeSpecs(tb, dir, nil) })
		if !strings.Contains(r.fatal, "broken.go:3") {
			t.Errorf("fatal = %q, want the compile error at broken.go:3", r.fatal)
		}
	})
	t.Run("a directory with no source is fatal", func(t *testing.T) {
		// The fixture is its own module, so go list judges the directory itself.
		t.Setenv("GOWORK", "off")
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module empty\n\ngo 1.27\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := record(t, func(tb testing.TB) { CheckCodeSpecs(tb, dir, nil) })
		if want := "CheckCodeSpecs: go list in " + dir + ": no Go files in "; !strings.HasPrefix(r.fatal, want) {
			t.Errorf("fatal = %q, want it to start %q", r.fatal, want)
		}
	})
}
