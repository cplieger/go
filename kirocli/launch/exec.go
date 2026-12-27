package launch

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/cplieger/go/kirocli/internal/pathless"
)

// EngineRel is the engine's path inside a folder kiro-cli unpacked for one version, beside that folder's node.
const EngineRel = "kas/node_modules/@kiro/agent/dist/server/acp-server.js"

// Engine finds the engine's script and the Node.js beside it in args, a launcher's own arguments with its path first.
//
// It knows the folder kiro-cli unpacks for each version. Where kiro-cli cannot write one, it unpacks its engine
// elsewhere and leaves its Node.js out while KIRO_KAS_NODE_PATH is set, so there is none to run: ok is false.
func Engine(args []string) (node, server string, ok bool) {
	for _, arg := range args[min(1, len(args)):] {
		if entry, found := strings.CutSuffix(arg, "/"+EngineRel); found && filepath.IsAbs(entry) {
			// Appended, not joined: Join drops a link's "..", and the kernel would then find the engine elsewhere.
			return entry + "/node", arg, true
		}
	}
	return "", "", false
}

// Exec replaces the process with the Node.js beside the engine that args, the process's own arguments, name. environ
// is the process's environment; the variables of [Config.Overlay] do not reach the engine or anything it starts.
//
// fallback, which may be nil, hears why Node.js runs without the flags and the compile cache. Exec returns only when
// it started nothing, and fallback has then heard [NotStarted] last: kiro-cli needs a start without the launcher.
func Exec(environ, args []string, fallback func(Fallback)) error {
	if fallback == nil {
		fallback = func(Fallback) {}
	}
	c, why := plan(environ, args, checkNode)
	if why.Reason != "" {
		fallback(why)
	}
	if why.Reason == NotStarted {
		return errNotNamed
	}
	err := syscall.Exec(c.node, c.argv, c.env) //nolint:gosec // G204: kiro-cli's own node and arguments
	err = pathless.Error("cannot start kiro-cli's node", err)
	fallback(because(NotStarted, err))
	return err
}

var errNotNamed = pathless.Error("kiro-cli's command names no engine with a node beside it", nil)

type call struct {
	node string
	argv []string
	env  []string
}

// plan builds Exec's call. check returns the flags for node, or why it gets none.
func plan(environ, args []string, check func(node, hash string) ([]string, Fallback)) (call, Fallback) {
	node, _, ok := Engine(args)
	if !ok {
		return call{}, because(NotStarted, errNotNamed)
	}
	c := call{node: node, argv: []string{node}, env: slices.DeleteFunc(slices.Clone(environ), isOurs)}
	cfg, ok := readConfig(environ)
	if !ok {
		c.argv = append(c.argv, args[1:]...)
		return c, Fallback{LaunchConfig, "the launcher cannot read " + configVar}
	}
	flags, why := check(node, cfg.NodeHash)
	c.argv = append(c.argv, flags...)
	if cfg.HeapMiB > 0 {
		c.argv = append(c.argv, "--max-old-space-size="+strconv.Itoa(cfg.HeapMiB))
	}
	if why.Reason == "" {
		c.argv = append(c.argv, "--import", cachePreload(cfg.CompileCache))
	}
	c.argv = append(c.argv, args[1:]...)
	return c, why
}

// isOurs names what must not reach the engine: a kiro-cli that the engine starts would run on this engine's node.
func isOurs(kv string) bool {
	name, _, _ := strings.Cut(kv, "=")
	return name == configVar || name == nodePathVar || name == serverPathVar
}
