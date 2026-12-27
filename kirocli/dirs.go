package kirocli

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/cplieger/go/kirocli/internal/pathless"
)

var (
	errBinaryNotAbs = errors.New("kirocli: kiro-cli binary path is not absolute")
	errNoDataDir    = errors.New("kirocli: kiro-cli data directory is unresolved")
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

// RuntimeRoot returns the root kiro-cli unpacks a version's runtime into, the first of: RuntimeDir when absolute
// (kiro-cli ignores a relative one); lib/kiro-cli under the prefix of binary, the absolute path of the kiro-cli that
// runs, when that is a directory; the data directory's runtime/. The prefix is the parent of the directory holding
// binary once its links are resolved, as kiro-cli finds its own executable.
//
// When kiro-cli cannot write the root it picked, it unpacks into the data directory itself instead, with node and
// kas/ at its top; RuntimeRoot does not report that fallback.
func (e Env) RuntimeRoot(binary string) (string, error) {
	if filepath.IsAbs(e.RuntimeDir) {
		return filepath.Clean(e.RuntimeDir), nil
	}
	if !filepath.IsAbs(binary) {
		return "", errBinaryNotAbs
	}
	exe, err := filepath.EvalSymlinks(binary)
	if err != nil {
		return "", pathless.Error("kiro-cli binary unresolvable", err)
	}
	lib := filepath.Join(filepath.Dir(filepath.Dir(exe)), "lib", "kiro-cli")
	// kiro-cli takes any failure to stat lib as "not a directory".
	if fi, err := os.Stat(lib); err == nil && fi.IsDir() {
		return lib, nil
	}
	data, ok := e.DataDir()
	if !ok {
		return "", errNoDataDir
	}
	return filepath.Join(data, "runtime"), nil
}
