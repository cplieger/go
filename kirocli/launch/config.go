package launch

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/cplieger/go/kirocli/internal/pathless"
)

const (
	// nodePathVar and serverPathVar are undocumented: kiro-cli reads its engine's Node.js and script from them.
	nodePathVar   = "KIRO_KAS_NODE_PATH"
	serverPathVar = "KIRO_KAS_SERVER_PATH"
	// configVar carries a Config as JSON from Overlay to Exec.
	configVar = "KIROCLI_LAUNCH"
)

// ErrOverridden means the environment already names a Node.js or an engine for kiro-cli. The error that wraps it names
// the variable.
var ErrOverridden = errors.New("kirocli: the environment already chooses kiro-cli's engine")

// Config is what your app decides about the engine's Node.js.
type Config struct {
	// NodeHash is [NodeHash] of the very kiro-cli program your app starts. It is required.
	NodeHash string `json:"node_hash"`
	// CompileCache is a folder [CompileCacheDir] made. Empty leaves Node.js's compile cache off.
	CompileCache string `json:"compile_cache,omitempty"`
	// HeapMiB limits the JavaScript heap. Zero leaves Node.js's own limit. It holds without the flags too, but not
	// when the launcher cannot read this Config. A --max-old-space-size-percentage in NODE_OPTIONS outranks it.
	HeapMiB int `json:"heap_mib,omitempty"`
}

// Overlay returns the variables to append to environ, kiro-cli's environment, so that kiro-cli starts launcher, the
// absolute path of a program that calls [Exec]. It returns [ErrOverridden] when environ sets KIRO_KAS_NODE_PATH or
// KIRO_KAS_SERVER_PATH to anything but an empty value, because somebody else then decides which engine runs.
func (c Config) Overlay(environ []string, launcher string) ([]string, error) {
	for _, name := range []string{nodePathVar, serverPathVar} {
		if value(environ, name) != "" {
			return nil, fmt.Errorf("%w: %s is set", ErrOverridden, name)
		}
	}
	if !filepath.IsAbs(launcher) {
		return nil, pathless.Error("the launcher's path is not absolute", nil)
	}
	if err := c.check(); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return nil, pathless.Error("cannot encode the launch configuration", nil)
	}
	return []string{nodePathVar + "=" + launcher, configVar + "=" + string(raw)}, nil
}

func (c Config) check() error {
	switch {
	case !isHash([]byte(c.NodeHash)):
		return pathless.Error("the node hash is not 64 lowercase hex digits", nil)
	case c.HeapMiB < 0:
		return pathless.Error("the heap limit is negative", nil)
	case c.CompileCache != "" && !filepath.IsAbs(c.CompileCache):
		return pathless.Error("the compile cache folder is not absolute", nil)
	}
	return nil
}

// Requested reports whether environ is what kiro-cli hands a launcher. Every program kiro-cli starts inherits it, so
// check the names your program answers to as a helper first.
func Requested(environ []string) bool { return value(environ, configVar) != "" }

// value is the last one environ holds for name, the one os/exec keeps of a repeated variable.
func value(environ []string, name string) string {
	last := ""
	for _, kv := range environ {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			last = v
		}
	}
	return last
}

// readConfig refuses a member it does not know: an app's update can put a newer launcher, or an older one, behind a
// variable set before it.
func readConfig(environ []string) (c Config, ok bool) {
	dec := json.NewDecoder(strings.NewReader(value(environ, configVar)))
	dec.DisallowUnknownFields()
	if dec.Decode(&c) != nil || c.check() != nil {
		return Config{}, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Config{}, false
	}
	return c, true
}
