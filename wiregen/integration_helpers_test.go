//go:build integration

package wiregen_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// tsconfig holds the strict flags an app compiles the generated files under.
const tsconfig = `{
  "compilerOptions": {
    "target": "es2024",
    "lib": ["es2024", "dom"],
    "module": "nodenext",
    "moduleResolution": "nodenext",
    "strict": true,
    "exactOptionalPropertyTypes": true,
    "noUncheckedIndexedAccess": true,
    "noPropertyAccessFromIndexSignature": true,
    "noUnusedLocals": true,
    "noUnusedParameters": true,
    "noEmitOnError": true,
    "skipLibCheck": true,
    "outDir": "out"
  },
  "include": ["*.ts"]
}
`

// tsProject generates r into a fresh directory and writes files beside the
// generated ones, with a tsconfig and an ES-module package.json.
func tsProject(t *testing.T, r *testRegistry, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if err := r.generate(t.Context(), dir); err != nil {
		t.Fatalf("generate: %v", err)
	}
	files["tsconfig.json"] = tsconfig
	files["package.json"] = projectPackage(t, files)
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// tool runs name from PATH in dir, failing the test when it is not on PATH;
// tsc runs from _ts's install instead.
func tool(t *testing.T, dir, name string, args ...string) (string, error) {
	t.Helper()
	bin, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("%s is not on PATH: %v", name, err)
	}
	cmd := exec.CommandContext(t.Context(), bin, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// runTS generates r beside files (main.ts among them), compiles them with tsc
// and runs main.js under node, returning node's combined output. It fails the
// test when either tool is missing or exits non-zero.
func runTS(t *testing.T, r *testRegistry, files map[string]string) string {
	t.Helper()
	dir := tsProject(t, r, files)
	if out, err := tsc(t, dir, "-p", "tsconfig.json"); err != nil {
		t.Fatalf("tsc: %v\n%s", err, out)
	}
	out, err := tool(t, dir, "node", filepath.Join("out", "main.js"))
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	return out
}

// packagesDir is where installed puts _ts's packages, removed by
// TestMain once every test has run.
var packagesDir string

// installed runs npm ci of _ts's lockfile once per test binary and
// answers the node_modules it wrote: the integration tests' packages at
// the versions the lockfile pins.
var installed = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "wiregen-packages-")
	if err != nil {
		return "", err
	}
	packagesDir = dir
	for _, name := range []string{"package.json", "package-lock.json"} {
		b, err := os.ReadFile(filepath.Join("_ts", name))
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			return "", err
		}
	}
	npm, err := exec.LookPath("npm")
	if err != nil {
		return "", fmt.Errorf("npm is not on PATH: %w", err)
	}
	cmd := exec.Command(npm, "ci", "--include=dev", "--ignore-scripts", "--no-audit", "--no-fund")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("npm ci: %w\n%s", err, out)
	}
	modules := filepath.Join(dir, "node_modules")
	if err := compileHTTPWire(modules); err != nil {
		return "", err
	}
	return modules, nil
})

// compileHTTPWire emits JavaScript beside each source of the installed
// @cplieger/httpwire, which ships TS to be compiled by its consumer: node's
// type stripping refuses syntax it cannot erase, such as a parameter
// property (https://nodejs.org/api/typescript.html#typescript-features), so
// node loads the emitted module a ".js" import names.
func compileHTTPWire(modules string) error {
	pkg := filepath.Join(modules, "@cplieger", "httpwire")
	config := `{"compilerOptions": {"target": "es2024", "lib": ["es2024", "dom"], "module": "nodenext", "moduleResolution": "nodenext", "noCheck": true, "skipLibCheck": true}, "include": ["src/**/*.ts"]}`
	if err := os.WriteFile(filepath.Join(pkg, "tsconfig.emit.json"), []byte(config), 0o644); err != nil {
		return err
	}
	cmd := exec.Command(filepath.Join(modules, ".bin", "tsc"), "-p", "tsconfig.emit.json")
	cmd.Dir = pkg
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("compiling @cplieger/httpwire: %w\n%s", err, out)
	}
	return nil
}

func TestMain(m *testing.M) {
	code := m.Run()
	if packagesDir != "" {
		_ = os.RemoveAll(packagesDir)
	}
	os.Exit(code)
}

// packages answers the installed node_modules, failing the test when the
// install failed.
func packages(t *testing.T) string {
	t.Helper()
	dir, err := installed()
	if err != nil {
		t.Fatalf("installing _ts's packages: %v", err)
	}
	return dir
}

// tsc runs the installed tsc in dir.
func tsc(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), filepath.Join(packages(t), ".bin", "tsc"), args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// httpwireProject is tsProject with the installed @cplieger scope linked
// into its own node_modules, which a test may add stubs to.
func httpwireProject(t *testing.T, r *testRegistry, files map[string]string) string {
	t.Helper()
	files[hooksFile] = tsResolveHooks
	dir := tsProject(t, r, files)
	modules := filepath.Join(dir, "node_modules")
	if err := os.MkdirAll(modules, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(packages(t), "@cplieger"), filepath.Join(modules, "@cplieger")); err != nil {
		t.Fatal(err)
	}
	return dir
}

// linkFastCheck links the installed fast-check into dir's node_modules, so
// the generated arbitraries are type-checked and run against the package
// itself.
func linkFastCheck(t *testing.T, dir string) {
	t.Helper()
	modules := filepath.Join(dir, "node_modules")
	if err := os.MkdirAll(modules, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(packages(t), "fast-check"), filepath.Join(modules, "fast-check")); err != nil {
		t.Fatal(err)
	}
}

// runHTTPWireTS type-checks r's files beside files (main.ts among them)
// against the installed packages and runs main.ts under node, returning its
// output.
func runHTTPWireTS(t *testing.T, r *testRegistry, files map[string]string) string {
	t.Helper()
	dir := httpwireProject(t, r, files)
	if out, err := tsc(t, dir, "-p", "tsconfig.json", "--noEmit"); err != nil {
		t.Fatalf("tsc: %v\n%s", err, out)
	}
	out, err := tool(t, dir, "node", append(slices.Clone(nodeArgs), "main.ts")...)
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	return out
}

// tscFails generates r beside files and requires tsc to refuse them, with
// output naming want.
func tscFails(t *testing.T, r *testRegistry, files map[string]string, want string) {
	t.Helper()
	tscRefuses(t, tsProject(t, r, files), want)
}

// tscRefuses requires tsc to refuse the project in dir, with output naming
// want.
func tscRefuses(t *testing.T, dir, want string) {
	t.Helper()
	out, err := tsc(t, dir, "-p", "tsconfig.json", "--noEmit")
	if err == nil {
		t.Fatalf("tsc accepted the fixture, want a refusal naming %q", want)
	}
	if !strings.Contains(out, want) {
		t.Errorf("tsc refused the fixture without naming %q:\n%s", want, out)
	}
}
