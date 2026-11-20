//go:build integration

package wiregen_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const tsconfig = `{
  "compilerOptions": {
    "target": "es2022",
    "lib": ["es2022", "dom"],
    "module": "nodenext",
    "moduleResolution": "nodenext",
    "strict": true,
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
	files["package.json"] = `{"type": "module"}`
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// tool runs name from PATH in dir, failing the test when it is not on PATH;
// tsc runs from testdata/ts's install instead.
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

// packagesDir is where installed puts testdata/ts's packages, removed by
// TestMain once every test has run.
var packagesDir string

// installed runs npm ci of testdata/ts's lockfile once per test binary and
// answers the node_modules it wrote: tsc and @cplieger/httpwire at the
// versions the lockfile pins.
var installed = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "wiregen-packages-")
	if err != nil {
		return "", err
	}
	packagesDir = dir
	for _, name := range []string{"package.json", "package-lock.json"} {
		b, err := os.ReadFile(filepath.Join("testdata", "ts", name))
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
	cmd := exec.Command(npm, "ci", "--ignore-scripts", "--no-audit", "--no-fund")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("npm ci: %w\n%s", err, out)
	}
	return filepath.Join(dir, "node_modules"), nil
})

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
		t.Fatalf("installing testdata/ts's packages: %v", err)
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

// tsResolveHooks lets node run TS sources whose imports name the .js file
// tsc emits, as @cplieger/httpwire's and the generated client's do: a
// missing .js specifier resolves to its .ts file. Node refuses to strip the
// types of a file under node_modules
// (https://nodejs.org/api/typescript.html#type-stripping-in-dependencies),
// where the installed package's sources sit, so the load hook strips them.
const tsResolveHooks = `import { registerHooks, stripTypeScriptTypes } from "node:module";
import { readFileSync } from "node:fs";
registerHooks({
  resolve(specifier, context, nextResolve) {
    try {
      return nextResolve(specifier, context);
    } catch (err) {
      if (err?.code !== "ERR_MODULE_NOT_FOUND" || !specifier.endsWith(".js")) {
        throw err;
      }
      return nextResolve(specifier.slice(0, -3) + ".ts", context);
    }
  },
  load(url, context, nextLoad) {
    if (url.startsWith("file:") && url.includes("/node_modules/") && url.endsWith(".ts")) {
      const source = stripTypeScriptTypes(readFileSync(new URL(url), "utf8"));
      return { format: "module", source, shortCircuit: true };
    }
    return nextLoad(url, context);
  },
});
`

// httpwireProject is tsProject with the installed @cplieger scope linked
// into its own node_modules, which a test may add stubs to.
func httpwireProject(t *testing.T, r *testRegistry, files map[string]string) string {
	t.Helper()
	files["hooks.mjs"] = tsResolveHooks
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

// runHTTPWireTS type-checks r's files beside files (main.ts among them)
// against the installed packages and runs main.ts under node, returning its
// output.
func runHTTPWireTS(t *testing.T, r *testRegistry, files map[string]string) string {
	t.Helper()
	dir := httpwireProject(t, r, files)
	if out, err := tsc(t, dir, "-p", "tsconfig.json", "--noEmit"); err != nil {
		t.Fatalf("tsc: %v\n%s", err, out)
	}
	out, err := tool(t, dir, "node", "--experimental-strip-types", "--no-warnings", "--import", "./hooks.mjs", "main.ts")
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
