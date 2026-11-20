//go:build integration

package wiregen_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

// tool runs name from PATH in dir, failing the test when it is not on PATH.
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
	if out, err := tool(t, dir, "tsc", "-p", "tsconfig.json"); err != nil {
		t.Fatalf("tsc: %v\n%s", err, out)
	}
	out, err := tool(t, dir, "node", filepath.Join("out", "main.js"))
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	return out
}

// httpwireModules installs testdata/ts's pinned packages and returns their
// node_modules. The lockfile links @cplieger/httpwire by a path relative to
// testdata/ts, so the install runs in a temporary tree holding this module's
// path beside a link to the httpwire module.
func httpwireModules(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	httpwireDir, err := filepath.Abs(filepath.Join("..", "httpwire"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(httpwireDir, filepath.Join(root, "httpwire")); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "wiregen", "testdata", "ts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"package.json", "package-lock.json"} {
		b, err := os.ReadFile(filepath.Join("testdata", "ts", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := tool(t, dir, "npm", "ci", "--ignore-scripts", "--no-audit", "--no-fund"); err != nil {
		t.Fatalf("npm ci: %v\n%s", err, out)
	}
	return filepath.Join(dir, "node_modules")
}

// tsResolveHooks lets node run TS sources whose imports name the .js file
// tsc emits, as @cplieger/httpwire's and the generated client's do: a
// missing .js specifier resolves to its .ts file.
const tsResolveHooks = `import { registerHooks } from "node:module";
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
});
`

// httpwireProject is tsProject with testdata/ts's packages installed.
func httpwireProject(t *testing.T, r *testRegistry, files map[string]string) string {
	t.Helper()
	files["hooks.mjs"] = tsResolveHooks
	dir := tsProject(t, r, files)
	if err := os.Symlink(httpwireModules(t), filepath.Join(dir, "node_modules")); err != nil {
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
	if out, err := tool(t, dir, "tsc", "-p", "tsconfig.json", "--noEmit"); err != nil {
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
	out, err := tool(t, dir, "tsc", "-p", "tsconfig.json", "--noEmit")
	if err == nil {
		t.Fatalf("tsc accepted the fixture, want a refusal naming %q", want)
	}
	if !strings.Contains(out, want) {
		t.Errorf("tsc refused the fixture without naming %q:\n%s", want, out)
	}
}
