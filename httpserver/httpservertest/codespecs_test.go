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

	"github.com/cplieger/go/errcode"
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
// struct holds), west (a field of the fixture's own Code type) and
// unwritten_code are not among them.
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
	}
	r := record(t, func(tb testing.TB) { CheckCodeSpecs(tb, statusDir, specs) })
	if r.fatal != "" {
		t.Fatalf("fatal = %q", r.fatal)
	}
	want := []string{
		`status.go:26:54 writes code "split_code" with status 422, but its errcode.Spec Status is 400`,
		`status.go:28:41 writes code "unset_code" with status 418, but its errcode.Spec Status is 0`,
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
	})
	t.Run("a package that does not compile is fatal", func(t *testing.T) {
		// The fixture is a module of its own, so an ambient go.work, which
		// go list would refuse it against, must not reach the subprocess.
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
	t.Run("a directory with no Go source is fatal", func(t *testing.T) {
		t.Setenv("GOWORK", "off")
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module empty\n\ngo 1.27\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := record(t, func(tb testing.TB) { CheckCodeSpecs(tb, dir, nil) })
		// The wrapper prints dir verbatim and go list's own cleaned path
		// follows, so this prefix pins the match to the wrapped
		// "go list in <dir>: " arm whatever the temp base is spelled like.
		if want := "CheckCodeSpecs: go list in " + dir + ": no Go files in "; !strings.HasPrefix(r.fatal, want) {
			t.Errorf("fatal = %q, want it to start with %q", r.fatal, want)
		}
	})
}
