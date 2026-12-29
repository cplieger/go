package launch

import (
	"encoding/base64"
	"fmt"
	"path/filepath"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/kirocli/internal/pathless"
)

// cacheDirName is the compile cache's folder in an app's state directory.
const cacheDirName = "kas-compile-cache"

// CompileCacheDir makes the folder for Node.js's compile cache in stateDir, an absolute path, and returns it for
// [Config.CompileCache]. Node.js runs the compiled code it finds there, so nobody but your app's account may be able to
// write stateDir or a folder above it: never use a shared one such as /tmp. A folder that is a link, belongs to another
// account or can be reached by one, through an access-control list too, is an error, and the cache then stays off.
func CompileCacheDir(stateDir string) (string, error) {
	if !filepath.IsAbs(stateDir) {
		return "", pathless.Error("the state directory is not absolute", nil)
	}
	dir := filepath.Join(stateDir, cacheDirName)
	root, reach, err := filesafe.OpenPrivateDir(dir)
	if err != nil {
		return "", pathless.Error("cannot make a compile cache folder of this account's own", err)
	}
	_ = root.Close() // Node.js takes the path
	if reach != nil {
		return "", pathless.Error(notPrivate, nil)
	}
	return dir, nil
}

const notPrivate = "the compile cache folder is not one only this account can reach"

func isPrivateDir(dir string) bool {
	reach, err := filesafe.CheckDataDir(dir)
	return err == nil && reach == nil
}

// cacheRecord is a global the engine reads at its start, to log whether its compile cache is on.
const cacheRecord = "kiro.agent.standaloneLauncher.compileCache"

// cachePreload is a module for `--import` that turns the compile cache on in dir, or records why it is off.
// enableCompileCache holds for the calling process alone, while NODE_COMPILE_CACHE would reach every program the
// engine starts. Where that variable or NODE_DISABLE_COMPILE_CACHE is set, it wins.
func cachePreload(dir string) string {
	src := `const rec = {kind: "unavailable"};`
	switch {
	case dir == "":
	case !isPrivateDir(dir):
		src = `const rec = {kind: "failed", reason: "` + notPrivate + `"};`
	default:
		// base64 has no quote, so no folder name can end the string.
		src = fmt.Sprintf(`import * as m from "node:module";
const dir = Buffer.from("%s", "base64").toString("utf8");
let rec = {kind: "unavailable"};
if (typeof m.enableCompileCache === "function") {
	try {
		const r = m.enableCompileCache(dir);
		const s = m.constants.compileCacheStatus;
		rec = r.status === s.ENABLED || r.status === s.ALREADY_ENABLED
			? {kind: "enabled", directory: r.directory ?? dir}
			: {kind: "failed", directory: dir, reason: r.message ?? "disabled"};
	} catch (e) {
		rec = {kind: "failed", directory: dir, reason: String(e?.message ?? e)};
	}
}`, base64.StdEncoding.EncodeToString([]byte(dir)))
	}
	src += "\n" + `Reflect.set(globalThis, Symbol.for("` + cacheRecord + `"), rec);` + "\n"
	return "data:text/javascript;base64," + base64.StdEncoding.EncodeToString([]byte(src))
}
