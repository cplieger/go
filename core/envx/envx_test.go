package envx

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func from(m map[string]string) *Env {
	return New(func(name string) (string, bool) { v, ok := m[name]; return v, ok })
}

func TestValues(t *testing.T) {
	e := from(map[string]string{"S": " x ", "EMPTY": " ", "YES": "On", "NO": "0", "N": "-7", "D": "1h30m", "OFF": "Off", "SECRET": " geheim\n"})
	for name, ok := range map[string]bool{
		"string":         e.String("S", "d") == "x",
		"string, none":   e.String("NONE", "d") == "d",
		"string, empty":  e.String("EMPTY", "d") == "d",
		"must":           e.Must("S") == "x",
		"yes":            e.Bool("YES", false),
		"no":             !e.Bool("NO", true),
		"bool, none":     e.Bool("NONE", true),
		"number":         e.Int("N", 1, -10, 10) == -7,
		"number, none":   e.Int("NONE", 1, 5, 10) == 1,
		"duration":       e.Duration("D", 0) == 90*time.Minute,
		"duration, off":  e.Duration("OFF", time.Second) == 0,
		"duration, none": e.Duration("NONE", time.Second) == time.Second,
		"secret":         e.Secret("SECRET").Reveal() == " geheim",
		"must, secret":   e.MustSecret("SECRET").Reveal() == " geheim",
		"secret, none":   e.Secret("NONE").IsZero(),
	} {
		if !ok {
			t.Errorf("%s is wrong", name)
		}
	}
	if err := e.Err(); err != nil {
		t.Errorf("Err = %v, want nil", err)
	}
}

// All that is wrong comes at once, with the name; a value only when it cannot
// be a password.
func TestMistakes(t *testing.T) {
	e := from(map[string]string{
		"B1": "maybe", "B2": "hunter2-geheim", "N1": "80a", "N2": "99999", "N3": "geheim", "D1": "30", "D2": "-1s", "D3": "30 geheime Sekunden", "S1": " ",
	})
	if e.Bool("B1", true) != true || e.Int("N1", 5, 0, 10) != 5 || e.Duration("D1", time.Hour) != time.Hour {
		t.Error("a wrong setting did not give the default")
	}
	e.Bool("B2", false)
	e.Int("N2", 0, 1, 65535)
	e.Int("N3", 0, 1, 65535)
	e.Duration("D2", 0)
	e.Duration("D3", 0)
	e.Must("NONE")
	e.MustSecret("S1")
	e.MustSecret("S2")
	const want = `setting B1: "maybe" is neither true nor false
setting N1: "80a" is no whole number from 0 to 10
setting D1: "30" is no time such as 30s, 1h30m or 6h
setting B2: its value is neither true nor false
setting N2: "99999" is no whole number from 1 to 65535
setting N3: its value is no whole number from 1 to 65535
setting D2: "-1s" is no time such as 30s, 1h30m or 6h
setting D3: its value is no time such as 30s, 1h30m or 6h
setting NONE: it is missing
setting S1: it is empty; set it, or leave it out
setting S2: it is missing; set it, or S2_FILE to the path of a file that holds it`
	if got := e.Err().Error(); got != want {
		t.Errorf("Err:\n%s\nwant:\n%s", got, want)
	}
}

func TestSecretEverybodyCanReadIsTold(t *testing.T) {
	var said bytes.Buffer
	was := slog.Default()
	defer slog.SetDefault(was)
	slog.SetDefault(slog.New(slog.NewTextHandler(&said, nil)))
	path := filepath.Join(t.TempDir(), "secret")
	for mode, want := range map[os.FileMode]int{0o600: 0, 0o640: 0, 0o644: 1} {
		said.Reset()
		if err := errors.Join(os.WriteFile(path, []byte("geheim"), 0o600), os.Chmod(path, mode)); err != nil {
			t.Fatal(err)
		}
		if got := from(map[string]string{"T_FILE": path}).Secret("T").Reveal(); got != "geheim" || strings.Count(said.String(), "setting=T_FILE") != want || strings.Contains(said.String(), "geheim") {
			t.Errorf("%o: %q, said %q", mode, got, said.String())
		}
	}
}

func TestSecretFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	good := write("good", " geheim \r\n")
	link := filepath.Join(dir, "link")
	if err := os.Symlink("good", link); err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		env          map[string]string
		secret, says string
	}{
		"a file":           {map[string]string{"T_FILE": good}, " geheim ", ""},
		"both":             {map[string]string{"T": "x", "T_FILE": good}, "", "T_FILE is set too"},
		"an empty value":   {map[string]string{"T": ""}, "", "setting T: it is empty"},
		"an empty path":    {map[string]string{"T_FILE": ""}, "", "setting T_FILE: it is empty"},
		"no such file":     {map[string]string{"T_FILE": dir + "/none"}, "", "its file cannot be read: no such file"},
		"an empty file":    {map[string]string{"T_FILE": write("empty", "\ufeff \n")}, "", "is empty"},
		"a link":           {map[string]string{"T_FILE": link}, "", "is a link"},
		"a folder":         {map[string]string{"T_FILE": dir}, "", "is not a regular file"},
		"a log by mistake": {map[string]string{"T_FILE": write("big", strings.Repeat("x", maxSecret+1))}, "", "larger than allowed"},
		"the key itself":   {map[string]string{"T_FILE": "ghp_16C7e42F292c69"}, "", "the secret itself belongs into T"},
		"a key with a /":   {map[string]string{"T_FILE": "/16C7e42F292c69="}, "", "cannot be read: no such file"},
	} {
		e := from(tt.env)
		if got := e.Secret("T").Reveal(); got != tt.secret {
			t.Errorf("%s: secret %q, want %q", name, got, tt.secret)
		}
		if err := e.Err(); (err == nil) != (tt.says == "") || err != nil && !strings.Contains(err.Error(), tt.says) {
			t.Errorf("%s: %v, want %q", name, err, tt.says)
		} else if path := tt.env["T_FILE"]; path != "" && err != nil && strings.Contains(err.Error(), path) {
			t.Errorf("%s: %v shows what stands in the setting", name, err)
		}
	}
}
