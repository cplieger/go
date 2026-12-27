package launch

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestOverlay_ReachesTheLauncher(t *testing.T) {
	want := Config{NodeHash: testHash, CompileCache: `/state/a "b"/é`, HeapMiB: 2048}
	environ := []string{"PATH=/bin", "KIRO_KAS_NODE_PATH=", "KIROCLI_LAUNCH=old"}
	add, err := want.Overlay(environ, "/app/launcher")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(add, "KIRO_KAS_NODE_PATH=/app/launcher") {
		t.Errorf("Overlay = %q, want the launcher in KIRO_KAS_NODE_PATH", add)
	}
	environ = append(environ, add...)
	if got, ok := readConfig(environ); !ok || got != want {
		t.Errorf("the launcher reads %+v, %v; want %+v", got, ok, want)
	}
	if !Requested(environ) {
		t.Error("Requested = false for an environment with the overlay")
	}
}

func TestRequested_NotWithoutAValue(t *testing.T) {
	for _, environ := range [][]string{nil, {"KIROCLI_LAUNCH="}, {"XKIROCLI_LAUNCH=x"}, {"KIRO_KAS_NODE_PATH=/app/launcher"}} {
		if Requested(environ) {
			t.Errorf("Requested(%q) = true, want false", environ)
		}
	}
}

func TestOverlay_LeavesAPersonsChoiceAlone(t *testing.T) {
	for _, name := range []string{"KIRO_KAS_NODE_PATH", "KIRO_KAS_SERVER_PATH"} {
		add, err := Config{NodeHash: testHash}.Overlay([]string{"PATH=/bin", name + "=/opt/s3cr3t"}, "/app/launcher")
		if !errors.Is(err, ErrOverridden) || add != nil {
			t.Fatalf("%s set: Overlay = %q, %v; want ErrOverridden", name, add, err)
		}
		if !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("error = %q, want the variable's name without its value", err)
		}
	}
}

func TestOverlay_AClearedVariableIsNobodysChoice(t *testing.T) {
	environ := []string{"KIRO_KAS_NODE_PATH=/opt/node", "KIRO_KAS_SERVER_PATH=/opt/server.js", "KIRO_KAS_NODE_PATH=", "KIRO_KAS_SERVER_PATH="}
	if _, err := (Config{NodeHash: testHash}).Overlay(environ, "/app/launcher"); err != nil {
		t.Errorf("Overlay = %v, want nil: the last value counts, and it is empty", err)
	}
}

func TestOverlay_RefusesWhatTheLauncherCouldNotUse(t *testing.T) {
	for name, tc := range map[string]struct {
		launcher string
		c        Config
	}{
		"no hash":             {"/app/launcher", Config{}},
		"an uppercase hash":   {"/app/launcher", Config{NodeHash: strings.ToUpper(testHash)}},
		"a long hash":         {"/app/launcher", Config{NodeHash: testHash + "a"}},
		"a negative limit":    {"/app/launcher", Config{NodeHash: testHash, HeapMiB: -1}},
		"a relative cache":    {"/app/launcher", Config{NodeHash: testHash, CompileCache: "cache"}},
		"a relative launcher": {"launcher", Config{NodeHash: testHash}},
	} {
		t.Run(name, func(t *testing.T) {
			if add, err := tc.c.Overlay(nil, tc.launcher); err == nil {
				t.Errorf("Overlay = %q, nil; want an error", add)
			}
		})
	}
}
