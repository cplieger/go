package launch

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// TestMain makes the test binary a launcher when kiro-cli's place in a test starts it as one.
func TestMain(m *testing.M) {
	if Requested(os.Environ()) {
		err := Exec(os.Environ(), os.Args, func(f Fallback) { fmt.Fprintln(os.Stderr, f) })
		fmt.Fprintln(os.Stderr, "exec:", err)
		os.Exit(3)
	}
	os.Exit(m.Run())
}

const measured = "v22.23.4"

var testHash = strings.Repeat("ab", 32)

func TestEngine(t *testing.T) {
	node, server, ok := Engine([]string{"/app/launcher", "--experimental-wasm-modules", entryServer, "--transport=stdio"})
	if !ok || node != entryNode || server != entryServer {
		t.Errorf("Engine = %q, %q, %v; want %q, %q, true", node, server, ok, entryNode, entryServer)
	}
	linked := "/data/link/../3.14.0-0a1b/"
	if node, _, _ := Engine([]string{"/app/launcher", linked + EngineRel}); node != linked+"node" {
		t.Errorf("Engine = %q, want %q, the folder as kiro-cli names it", node, linked+"node")
	}
	for name, args := range map[string][]string{
		"no arguments":           nil,
		"no engine":              {"/app/launcher", "--transport=stdio"},
		"another script":         {"/app/launcher", "/opt/acp-server.js"},
		"a relative path":        {"/app/launcher", "3.14.0-0a1b/" + EngineRel},
		"its own path names one": {entryServer},
		// kiro-cli's layout without a folder for each version, where it leaves its node out.
		"the data folder": {"/app/launcher", "/data/kas/3.14.0-0a1b/node_modules/@kiro/agent/dist/server/acp-server.js"},
	} {
		t.Run(name, func(t *testing.T) {
			if node, server, ok := Engine(args); ok {
				t.Errorf("Engine = %q, %q, true; want false", node, server)
			}
		})
	}
}

const (
	entryNode   = "/data/3.14.0-0a1b/node"
	entryServer = "/data/3.14.0-0a1b/" + EngineRel
)

func environWith(t *testing.T, c Config) []string {
	t.Helper()
	environ := []string{"PATH=/bin", "NODE_OPTIONS=--trace-warnings", "KIRO_KAS_NODE_PATH=", "KIRO_KAS_SERVER_PATH="}
	add, err := c.Overlay(environ, "/app/launcher")
	if err != nil {
		t.Fatal(err)
	}
	// kiro-cli sets the engine's script itself before it starts the launcher.
	return append(append(environ, add...), "KIRO_KAS_SERVER_PATH="+entryServer)
}

func measuredNode(string, string) ([]string, Fallback) { return Flags(measured), Fallback{} }

func TestPlan_AMeasuredNodeGetsEverything(t *testing.T) {
	var checked []string
	c, why := plan(environWith(t, Config{NodeHash: testHash, HeapMiB: 2048}), []string{"/app/launcher", entryServer, "--transport=stdio"},
		func(node, hash string) ([]string, Fallback) {
			checked = append(checked, node, hash)
			return measuredNode(node, hash)
		})
	if why != (Fallback{}) {
		t.Errorf("fallback = %v, want none", why)
	}
	if want := []string{entryNode, testHash}; !slices.Equal(checked, want) {
		t.Errorf("checked %q, want %q", checked, want)
	}
	argv, _ := cutPreload(t, c.argv)
	want := []string{
		entryNode, "--experimental-async-context-frame", "--max-semi-space-size=64", "--max-old-space-size=2048",
		entryServer, "--transport=stdio",
	}
	if c.node != entryNode || !slices.Equal(argv, want) {
		t.Errorf("node = %q, argv = %q; want %q and %q beside the preload", c.node, argv, entryNode, want)
	}
	if want := []string{"PATH=/bin", "NODE_OPTIONS=--trace-warnings"}; !slices.Equal(c.env, want) {
		t.Errorf("env = %q, want %q: the engine's own children must not see the launcher or its flags", c.env, want)
	}
}

func TestPlan_WithoutAHeapLimitNodeKeepsItsOwn(t *testing.T) {
	c, _ := plan(environWith(t, Config{NodeHash: testHash}), []string{"/app/launcher", entryServer}, measuredNode)
	if strings.Contains(strings.Join(c.argv, " "), "--max-old-space-size") {
		t.Errorf("argv = %q, want no heap limit", c.argv)
	}
}

func TestPlan_AFailedCheckKeepsOnlyTheHeapLimit(t *testing.T) {
	failed := Fallback{NodeVersion, "the detail"}
	c, why := plan(environWith(t, Config{NodeHash: testHash, HeapMiB: 2048, CompileCache: "/state/c"}),
		[]string{"/app/launcher", entryServer, "--transport=stdio"},
		func(string, string) ([]string, Fallback) { return nil, failed })
	if why != failed {
		t.Errorf("fallback = %v, want %v", why, failed)
	}
	if want := []string{entryNode, "--max-old-space-size=2048", entryServer, "--transport=stdio"}; !slices.Equal(c.argv, want) {
		t.Errorf("argv = %q, want %q", c.argv, want)
	}
	if want := []string{"PATH=/bin", "NODE_OPTIONS=--trace-warnings"}; !slices.Equal(c.env, want) {
		t.Errorf("env = %q, want %q", c.env, want)
	}
}

func TestPlan_AnUnreadableConfigRunsNodeAsKiroCLIWould(t *testing.T) {
	for name, value := range map[string]string{
		"not JSON":         testHash,
		"no hash":          `{"heap_mib":2048}`,
		"a short hash":     `{"node_hash":"abab"}`,
		"a negative limit": `{"node_hash":"` + testHash + `","heap_mib":-1}`,
		"a relative cache": `{"node_hash":"` + testHash + `","compile_cache":"c"}`,
		"an unknown field": `{"node_hash":"` + testHash + `","later":1}`,
		"a second value":   `{"node_hash":"` + testHash + `"}{}`,
		"nothing":          "",
	} {
		t.Run(name, func(t *testing.T) {
			c, why := plan([]string{"PATH=/bin", "KIROCLI_LAUNCH=" + value}, []string{"/app/launcher", entryServer},
				func(string, string) ([]string, Fallback) {
					t.Error("the node was checked against a hash nobody could read")
					return nil, Fallback{}
				})
			if why.Reason != LaunchConfig {
				t.Errorf("fallback = %v, want %s", why, LaunchConfig)
			}
			if want := []string{entryNode, entryServer}; c.node != entryNode || !slices.Equal(c.argv, want) {
				t.Errorf("node = %q, argv = %q; want %q, %q", c.node, c.argv, entryNode, want)
			}
			if want := []string{"PATH=/bin"}; !slices.Equal(c.env, want) {
				t.Errorf("env = %q, want %q", c.env, want)
			}
		})
	}
}

// unpack writes a stand-in for kiro-cli's node: it tells its version, else its arguments and environment.
func unpack(t *testing.T) (server, hash string) {
	t.Helper()
	entry := t.TempDir()
	nodePath := filepath.Join(entry, "node")
	script := "#!/bin/sh\n[ \"$1\" = --version ] && { echo " + measured + "; exit; }\nprintf 'arg %s\\n' \"$@\"\nenv\n"
	// Under ForkLock, or a fork elsewhere keeps the file open for writing and the exec fails with ETXTBSY.
	syscall.ForkLock.RLock()
	err := os.WriteFile(nodePath, []byte(script), 0o700)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	hash, err = fileHash(nodePath)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(entry, EngineRel), hash
}

// startLauncher starts this test binary the way kiro-cli starts KIRO_KAS_NODE_PATH.
func startLauncher(t *testing.T, c Config, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	environ := []string{"PATH=" + os.Getenv("PATH"), "MARK=kept"}
	add, err := c.Overlay(environ, self)
	if err != nil {
		t.Fatal(err)
	}
	launcher, _ := strings.CutPrefix(add[0], "KIRO_KAS_NODE_PATH=")
	cmd := exec.CommandContext(t.Context(), launcher, args...)
	cmd.Env = append(environ, add...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

func TestExec(t *testing.T) {
	server, hash := unpack(t)
	t.Run("the node kiro-cli carries", func(t *testing.T) {
		out, stderr, err := startLauncher(t, Config{NodeHash: hash}, server, "--transport=stdio")
		if err != nil || stderr != "" {
			t.Fatalf("launcher: %v, stderr %q; want neither", err, stderr)
		}
		for _, want := range append(Flags(measured), server, "--transport=stdio") {
			if !strings.Contains(out, "arg "+want+"\n") {
				t.Errorf("node got\n%s\nwant the argument %q", out, want)
			}
		}
		if !strings.Contains(out, "MARK=kept\n") || strings.Contains(out, "KIRO") {
			t.Errorf("node got\n%s\nwant MARK and none of the launcher's variables", out)
		}
	})
	t.Run("another node", func(t *testing.T) {
		out, stderr, err := startLauncher(t, Config{NodeHash: testHash}, server)
		if f, ok := ParseFallback(strings.TrimSpace(stderr)); err != nil || !ok || f.Reason != NodeUnverified {
			t.Errorf("launcher: %v, stderr %q; want one line for %s", err, stderr, NodeUnverified)
		}
		if !strings.HasPrefix(out, "arg "+server+"\n") {
			t.Errorf("node got\n%s\nwant the engine as its first argument", out)
		}
	})
}

// The process goes on after Exec only when nothing started, so the test can call it for every such case.
func TestExec_ReportsThatNothingStarted(t *testing.T) {
	for name, tc := range map[string]struct {
		server string
		heard  []Reason
	}{
		"no engine":                 {"/data/kas/3.14.0-0a1b/server.js", []Reason{NotStarted}},
		"no node beside the engine": {filepath.Join(t.TempDir(), "s3cr3t", EngineRel), []Reason{NodeUnverified, NotStarted}},
	} {
		t.Run(name, func(t *testing.T) {
			var heard []Reason
			err := Exec(environWith(t, Config{NodeHash: testHash}), []string{"/app/launcher", tc.server}, func(f Fallback) {
				heard = append(heard, f.Reason)
				if strings.Contains(f.Detail, "s3cr3t") {
					t.Errorf("detail = %q, want no path", f.Detail)
				}
			})
			if err == nil || strings.Contains(err.Error(), "s3cr3t") {
				t.Errorf("Exec = %v, want an error without the path", err)
			}
			if !slices.Equal(heard, tc.heard) {
				t.Errorf("fallback heard %v, want %v", heard, tc.heard)
			}
		})
	}
	if err := Exec(nil, []string{"/app/launcher"}, nil); err == nil {
		t.Error("Exec without a fallback = nil, want an error")
	}
}
