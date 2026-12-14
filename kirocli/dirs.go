package kirocli

import (
	"os"
	"path/filepath"
)

// Env holds the environment kiro-cli resolves its data and runtime directories from.
type Env struct {
	Home       string // HOME
	DataHome   string // XDG_DATA_HOME
	RuntimeDir string // KIRO_RUNTIME_DIR
}

// EnvFromOS reads [Env] from the process environment.
func EnvFromOS() Env {
	return Env{
		Home:       os.Getenv("HOME"),
		DataHome:   os.Getenv("XDG_DATA_HOME"),
		RuntimeDir: os.Getenv("KIRO_RUNTIME_DIR"),
	}
}

// DataDir returns kiro-cli's data directory: DataHome/kiro-cli when DataHome is absolute, else
// Home/.local/share/kiro-cli. kiro-cli ignores a relative XDG_DATA_HOME. ok is false when Home is needed and is not
// absolute.
func (e Env) DataDir() (dir string, ok bool) {
	if filepath.IsAbs(e.DataHome) {
		return filepath.Join(e.DataHome, "kiro-cli"), true
	}
	if filepath.IsAbs(e.Home) {
		return filepath.Join(e.Home, ".local", "share", "kiro-cli"), true
	}
	return "", false
}

// RuntimeRoots returns every directory kiro-cli may unpack a version's runtime into, in the order it tries them:
// RuntimeDir when absolute (kiro-cli ignores a relative one), then the data directory's runtime/, which kiro-cli
// falls back to when it cannot write the first. A reader looks in each, since either may hold the runtime.
func (e Env) RuntimeRoots() []string {
	var roots []string
	if filepath.IsAbs(e.RuntimeDir) {
		roots = append(roots, filepath.Clean(e.RuntimeDir))
	}
	if data, ok := e.DataDir(); ok {
		roots = append(roots, filepath.Join(data, "runtime"))
	}
	return roots
}
