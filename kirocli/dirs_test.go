package kirocli_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/kirocli"
)

// abs makes an absolute path on every platform, where "/home/u" is not absolute on Windows.
func abs(t *testing.T, name string) string {
	t.Helper()
	p, err := filepath.Abs(name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEnv_DataDir(t *testing.T) {
	home, xdg := abs(t, "home"), abs(t, "xdg")
	tests := map[string]struct {
		env    kirocli.Env
		want   string
		wantOK bool
	}{
		"absolute XDG_DATA_HOME": {kirocli.Env{Home: home, DataHome: xdg}, filepath.Join(xdg, "kiro-cli"), true},
		"no XDG_DATA_HOME":       {kirocli.Env{Home: home}, filepath.Join(home, ".local", "share", "kiro-cli"), true},
		"relative XDG_DATA_HOME": {kirocli.Env{Home: home, DataHome: "rel"}, filepath.Join(home, ".local", "share", "kiro-cli"), true},
		"no HOME":                {kirocli.Env{}, "", false},
		"relative HOME":          {kirocli.Env{Home: "rel"}, "", false},
		"XDG without HOME":       {kirocli.Env{DataHome: xdg}, filepath.Join(xdg, "kiro-cli"), true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got, ok := tt.env.DataDir()
			if got != tt.want || ok != tt.wantOK {
				t.Errorf("DataDir() = %q, %t; want %q, %t", got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

// install lays out prefix/bin/kiro-cli and returns the binary's path.
func install(t *testing.T, prefix string) string {
	t.Helper()
	bin := filepath.Join(mkdir(t, prefix, "bin"), "kiro-cli")
	if err := os.WriteFile(bin, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestEnv_RuntimeRoot(t *testing.T) {
	home, rt := abs(t, "home"), abs(t, "rt")
	dataRuntime := filepath.Join(home, ".local", "share", "kiro-cli", "runtime")
	bare := t.TempDir()
	bareBin := install(t, bare)
	withLib := t.TempDir()
	withLibBin := install(t, withLib)
	lib := mkdir(t, withLib, "lib", "kiro-cli")
	libFile := t.TempDir()
	libFileBin := install(t, libFile)
	mkdir(t, libFile, "lib")
	if err := os.WriteFile(filepath.Join(libFile, "lib", "kiro-cli"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	tests := map[string]struct {
		env    kirocli.Env
		binary string
		want   string
	}{
		"KIRO_RUNTIME_DIR over a prefix lib":       {kirocli.Env{Home: home, RuntimeDir: rt}, withLibBin, rt},
		"KIRO_RUNTIME_DIR without a data dir":      {kirocli.Env{RuntimeDir: rt}, bareBin, rt},
		"KIRO_RUNTIME_DIR without a binary":        {kirocli.Env{RuntimeDir: rt}, "", rt},
		"prefix lib over the data dir":             {kirocli.Env{Home: home}, withLibBin, lib},
		"relative KIRO_RUNTIME_DIR is ignored":     {kirocli.Env{Home: home, RuntimeDir: "relative"}, withLibBin, lib},
		"data dir without a prefix lib":            {kirocli.Env{Home: home}, bareBin, dataRuntime},
		"data dir when prefix lib is not a folder": {kirocli.Env{Home: home}, libFileBin, dataRuntime},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := tt.env.RuntimeRoot(tt.binary)
			if err != nil || got != tt.want {
				t.Errorf("RuntimeRoot() = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(wd, withLibBin)
	if err != nil {
		t.Fatal(err)
	}
	refuse := map[string]struct {
		env    kirocli.Env
		binary string
	}{
		"relative binary":    {kirocli.Env{Home: home}, rel},
		"empty binary":       {kirocli.Env{Home: home}, ""},
		"no data dir":        {kirocli.Env{}, bareBin},
		"binary not present": {kirocli.Env{Home: home}, filepath.Join(bare, "absent-bin", "kiro-cli")},
	}
	for name, tt := range refuse {
		t.Run("refuses "+name, func(t *testing.T) {
			got, err := tt.env.RuntimeRoot(tt.binary)
			if err == nil {
				t.Fatalf("RuntimeRoot() = %q, want an error", got)
			}
			if strings.Contains(err.Error(), "absent-bin") {
				t.Errorf("error %q holds the path", err)
			}
		})
	}
	t.Run("a missing binary matches fs.ErrNotExist", func(t *testing.T) {
		_, err := kirocli.Env{Home: home}.RuntimeRoot(filepath.Join(bare, "absent-bin", "kiro-cli"))
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("RuntimeRoot(missing) = %v, want fs.ErrNotExist", err)
		}
	})
}

func TestEnvFromOS(t *testing.T) {
	t.Setenv("HOME", "/h")
	t.Setenv("XDG_DATA_HOME", "/x")
	t.Setenv("KIRO_RUNTIME_DIR", "/r")
	if got, want := kirocli.EnvFromOS(), (kirocli.Env{Home: "/h", DataHome: "/x", RuntimeDir: "/r"}); got != want {
		t.Errorf("EnvFromOS() = %+v, want %+v", got, want)
	}
}

func TestEnv_RuntimeRoot_resolvesLinkedBinary(t *testing.T) {
	real, linked := t.TempDir(), t.TempDir()
	bin := install(t, real)
	lib := mkdir(t, real, "lib", "kiro-cli")
	mkdir(t, linked, "lib", "kiro-cli")
	link := filepath.Join(mkdir(t, linked, "bin"), "kiro-cli")
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	got, err := kirocli.Env{Home: abs(t, "home")}.RuntimeRoot(link)
	want, _ := filepath.EvalSymlinks(lib)
	if err != nil || got != want {
		t.Errorf("RuntimeRoot(link) = %q, %v; want the target's prefix lib %q", got, err, want)
	}
}
