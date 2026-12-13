//go:build integration

package wiregen_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// reactiveCopy is a frozen copy of @cplieger/reactive's /fetch sources, the
// transport the generated client imports, at reactiveCommit. Its
// package.json keeps the published peer range on @cplieger/httpwire, so the
// fixture resolves the one copy testdata/ts installs.
const reactiveCopy = "testdata/ts/reactive"

// reactiveCommit is the cplieger/reactive commit reactiveCopy holds, which
// its COMMIT file records.
const reactiveCommit = "062d77a579c92000b097a4e204565cbc78b60031"

// reactiveMain calls the golden client as an app does and holds each result
// to the narrow type its row declares.
const reactiveMain = `import { clientRequest } from "@cplieger/reactive/fetch";
import { coversGet, coversGetEndpoint, filesGet, filesGetEndpoint, notesRead } from "./client.gen.js";

const read = await notesRead({ id: "n1" });
if (read.ok) {
  const status: 200 = read.status;
  console.log(status, read.data.id);
}
const plain = await coversGet({ id: "a" });
if (plain.ok) {
  const blob: Blob = plain.data;
  console.log(blob.size);
}
const held = await coversGet({ id: "a" }, "\"v1\"");
if (held.ok && "notModified" in held) {
  const status: 304 = held.status;
  console.log(status);
}
const file = await filesGet({ name: "a" });
console.log(file.ok);
const unloading = await notesRead({ id: "n1" }, { keepalive: true });
console.log(unloading.ok);
const direct = await clientRequest(filesGetEndpoint.request({ name: "a" }), filesGetEndpoint.decode);
if (direct.ok) {
  const status: 200 = direct.status;
  console.log(status);
}
const conditional = await clientRequest(coversGetEndpoint.request({ id: "a" }, "\"v1\""), coversGetEndpoint.decode);
console.log(conditional.ok && "notModified" in conditional);
`

// TestGoldenTypeChecksAgainstReactive compiles the committed golden client
// and an app's calls against reactive's own /fetch, not the testdata
// transports, under the strict flags every other client test takes.
func TestGoldenTypeChecksAgainstReactive(t *testing.T) {
	commit, err := os.ReadFile(filepath.Join(reactiveCopy, "COMMIT"))
	if err != nil || strings.TrimSpace(string(commit)) != reactiveCommit {
		t.Fatalf("%s/COMMIT = %q, %v; want %s", reactiveCopy, commit, err, reactiveCommit)
	}
	dir := t.TempDir()
	golden, err := filepath.Glob("testdata/golden/table/*.ts")
	if err != nil || len(golden) == 0 {
		t.Fatalf("no golden client: %v", err)
	}
	for _, p := range golden {
		copyFile(t, p, filepath.Join(dir, filepath.Base(p)))
	}
	copyTree(t, reactiveCopy, filepath.Join(dir, "node_modules", "@cplieger", "reactive"))
	if err := os.Symlink(filepath.Join(packages(t), "@cplieger", "httpwire"), filepath.Join(dir, "node_modules", "@cplieger", "httpwire")); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"main.ts": reactiveMain, "tsconfig.json": tsconfig, "package.json": `{"type": "module"}`} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := tsc(t, dir, "-p", "tsconfig.json", "--noEmit"); err != nil {
		t.Errorf("tsc refused the golden client against reactive %s: %v\n%s", reactiveCommit, err, out)
	}
}

// copyTree copies the regular files under src into dst.
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err == nil {
			copyFile(t, p, filepath.Join(dst, rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// copyFile copies src to dst, creating dst's directory.
func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		t.Fatal(err)
	}
}
