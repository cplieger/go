package kirocli_test

import (
	"path/filepath"
	"slices"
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

func TestEnv_RuntimeRoots(t *testing.T) {
	home, rt := abs(t, "home"), abs(t, "rt")
	dataRuntime := filepath.Join(home, ".local", "share", "kiro-cli", "runtime")
	tests := map[string]struct {
		env  kirocli.Env
		want []string
	}{
		"both roots in order":       {kirocli.Env{Home: home, RuntimeDir: rt}, []string{rt, dataRuntime}},
		"no KIRO_RUNTIME_DIR":       {kirocli.Env{Home: home}, []string{dataRuntime}},
		"relative KIRO_RUNTIME_DIR": {kirocli.Env{Home: home, RuntimeDir: "relative"}, []string{dataRuntime}},
		"no data dir":               {kirocli.Env{RuntimeDir: rt}, []string{rt}},
		"nothing resolves":          {kirocli.Env{}, nil},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := tt.env.RuntimeRoots(); !slices.Equal(got, tt.want) {
				t.Errorf("RuntimeRoots() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEnvFromOS(t *testing.T) {
	t.Setenv("HOME", "/h")
	t.Setenv("XDG_DATA_HOME", "/x")
	t.Setenv("KIRO_RUNTIME_DIR", "/r")
	if got, want := kirocli.EnvFromOS(), (kirocli.Env{Home: "/h", DataHome: "/x", RuntimeDir: "/r"}); got != want {
		t.Errorf("EnvFromOS() = %+v, want %+v", got, want)
	}
}
