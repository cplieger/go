package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	dir := t.TempDir()
	write := func(name, version, paths string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(`{"info":{"title":"t","version":"`+version+`"},"paths":{`+paths+`}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	const call = `"/a":{"get":{"operationId":"a.get"}}`
	released, same, low, enough := write("released", "1.0", call), write("same", "1.0", call), write("low", "1.0", ""), write("enough", "2.0", "")
	for name, tc := range map[string]struct {
		args     []string
		want     int
		out, err string
	}{
		"nothing changed":   {[]string{released, same}, 0, "a list comes in another order", ""},
		"a high enough one": {[]string{released, enough}, 0, "Raise the first number yourself", ""},
		"too low":           {[]string{released, low}, 1, "", "GET /a (a.get): the call is gone"},
		"no file":           {[]string{released, filepath.Join(dir, "none")}, 2, "", "none"},
		"an old release":    {[]string{write("old", "1.0.0", call), same}, 0, "Nothing to compare", ""},
		"no JSON":           {[]string{released, write("odd", `1.0"`, "")}, 2, "", "cannot be read"},
		"one argument":      {[]string{released}, 2, "", "usage: apiversion"},
	} {
		var out, errOut bytes.Buffer
		if got := run(tc.args, &out, &errOut); got != tc.want || !strings.Contains(out.String(), tc.out) || !strings.Contains(errOut.String(), tc.err) {
			t.Errorf("%s: run = %d, out %q, err %q, want %d, %q and %q", name, got, out.String(), errOut.String(), tc.want, tc.out, tc.err)
		}
	}
}
