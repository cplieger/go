package launch

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCompileCacheDir(t *testing.T) {
	state := t.TempDir()
	want := filepath.Join(state, "kas-compile-cache")
	for _, start := range []string{"first", "second"} {
		if dir, err := CompileCacheDir(state); err != nil || dir != want {
			t.Fatalf("%s start: CompileCacheDir = %q, %v; want %q", start, dir, err, want)
		}
	}
	if fi, err := os.Lstat(want); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Errorf("Lstat = %v, %v; want a 0700 directory", fi, err)
	}
}

func TestCompileCacheDir_StaysOffWhereOthersCouldWrite(t *testing.T) {
	for name, prepare := range map[string]func(dir string) error{
		"writable by the group": func(dir string) error { return mkdirMode(dir, 0o770) },
		"writable by all":       func(dir string) error { return mkdirMode(dir, 0o707) },
		"a link":                func(dir string) error { return os.Symlink(filepath.Dir(dir), dir) },
		"a file":                func(dir string) error { return os.WriteFile(dir, nil, 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			state := filepath.Join(t.TempDir(), "s3cr3t")
			if err := os.Mkdir(state, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := prepare(filepath.Join(state, cacheDirName)); err != nil {
				t.Fatal(err)
			}
			if dir, err := CompileCacheDir(state); err == nil || strings.Contains(err.Error(), "s3cr3t") {
				t.Errorf("CompileCacheDir = %q, %v; want an error without the path", dir, err)
			}
		})
	}
	for _, state := range []string{"", "state", filepath.Join(t.TempDir(), "gone")} {
		if dir, err := CompileCacheDir(state); err == nil {
			t.Errorf("CompileCacheDir(%q) = %q, nil; want an error", state, dir)
		}
	}
}

func TestIsPrivateDir_NotAnothersFolder(t *testing.T) {
	dir := t.TempDir()
	if !isPrivateDir(dir, os.Geteuid()) || isPrivateDir(dir, os.Geteuid()+1) {
		t.Error("isPrivateDir does not tell this account's folder from another's")
	}
}

func mkdirMode(dir string, mode os.FileMode) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, mode)
}

// cutPreload returns argv without the preload, and the preload.
func cutPreload(t *testing.T, argv []string) (rest []string, preload string) {
	t.Helper()
	at := slices.Index(argv, "--import")
	if at < 0 || at+1 == len(argv) {
		t.Fatalf("argv = %q, want an --import", argv)
	}
	return slices.Delete(slices.Clone(argv), at, at+2), argv[at+1]
}

// record is what the engine reads from the global the preload sets.
type record struct {
	Kind      string `json:"kind"`
	Directory string `json:"directory"`
	Reason    string `json:"reason"`
}

// runPreload runs preload on a real node and returns its record, and the cache folder that node and a child of it use.
func runPreload(t *testing.T, preload string) (rec record, own, child string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node on PATH")
	}
	const script = `const dir = "String(require('node:module').getCompileCacheDir?.())";
const child = require("node:child_process").execFileSync(process.execPath, ["-p", dir]).toString().trim();
console.log(JSON.stringify({rec: globalThis[Symbol.for("kiro.agent.standaloneLauncher.compileCache")], own: eval(dir), child}));`
	cmd := exec.CommandContext(t.Context(), node, "--import", preload, "-e", script)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, stderr.String())
	}
	var got struct {
		Rec   *record `json:"rec"`
		Own   string  `json:"own"`
		Child string  `json:"child"`
	}
	if err := json.Unmarshal(out, &got); err != nil || got.Rec == nil {
		t.Fatalf("node answered %q, %v; want a record", out, err)
	}
	return *got.Rec, got.Own, got.Child
}

func TestCachePreload_OnlyTheEngineUsesTheCache(t *testing.T) {
	state := filepath.Join(t.TempDir(), `a "b" é`)
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := CompileCacheDir(state)
	if err != nil {
		t.Fatal(err)
	}
	rec, own, child := runPreload(t, cachePreload(dir))
	if rec.Kind == "unavailable" {
		t.Skip("this node has no compile cache")
	}
	if rec.Kind != "enabled" || !strings.HasPrefix(rec.Directory, dir) {
		t.Errorf("record = %+v, want enabled in %s", rec, dir)
	}
	if !strings.HasPrefix(own, dir) || child != "undefined" {
		t.Errorf("the cache is in %q, and in %q for a child; want %s and undefined", own, child, dir)
	}
}

func TestCachePreload_RecordsWhyTheCacheIsOff(t *testing.T) {
	t.Run("no folder", func(t *testing.T) {
		if rec, own, _ := runPreload(t, cachePreload("")); rec.Kind != "unavailable" || own != "undefined" {
			t.Errorf("record = %+v, cache in %q; want unavailable and none", rec, own)
		}
	})
	t.Run("a folder others can write", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "c")
		if err := mkdirMode(dir, 0o777); err != nil {
			t.Fatal(err)
		}
		if rec, own, _ := runPreload(t, cachePreload(dir)); rec.Kind != "failed" || rec.Reason == "" || own != "undefined" {
			t.Errorf("record = %+v, cache in %q; want failed with a reason and none", rec, own)
		}
	})
}

func TestCachePreload_IsADataURL(t *testing.T) {
	b64, ok := strings.CutPrefix(cachePreload(""), "data:text/javascript;base64,")
	if _, err := base64.StdEncoding.DecodeString(b64); !ok || err != nil {
		t.Errorf("preload = %q, %v; want base64 JavaScript", cachePreload(""), err)
	}
}
