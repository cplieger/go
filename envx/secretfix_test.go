package envx

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/fstest"
)

// fixCase is one secret failure and the fix its error must end with.
type fixCase struct {
	env  map[string]string
	read func(name string, p []byte) (int, error)
	fix  string
}

// fixCases are the failures of a read that accepts both channels of
// ENVX_FIX, each with its fix by variable name.
func fixCases() map[string]fixCase {
	const pointAt = "point ENVX_FIX_FILE at "
	// grow serves a file that never stops growing, up to twice the cap, so a
	// read without the cap fails the test instead of exhausting memory.
	served := 0
	grow := func(_ string, p []byte) (int, error) {
		if served >= 2*(MaxSecretFileBytes+1) {
			return 0, io.EOF
		}
		for i := range p {
			p[i] = 's'
		}
		served += len(p)
		return len(p), nil
	}
	return map[string]fixCase{
		"neither set":        {env: map[string]string{}, fix: "set ENVX_FIX or ENVX_FIX_FILE"},
		"a blank KEY_FILE":   {env: map[string]string{"ENVX_FIX": "canary-env", "ENVX_FIX_FILE": " "}, fix: "set ENVX_FIX_FILE to the secret file's path, or unset it to use ENVX_FIX"},
		"a rejected path":    {env: map[string]string{"ENVX_FIX_FILE": "../canary-path"}, fix: "set ENVX_FIX_FILE to a clean path"},
		"an absent file":     {env: map[string]string{"ENVX_FIX_FILE": "canary-absent"}, fix: pointAt + "a readable regular file"},
		"a directory":        {env: map[string]string{"ENVX_FIX_FILE": "canary-dir"}, fix: pointAt + "a readable regular file"},
		"a file over 1 MiB":  {env: map[string]string{"ENVX_FIX_FILE": "canary-big"}, fix: pointAt + "the secret's own file"},
		"a file that grows":  {env: map[string]string{"ENVX_FIX_FILE": "canary-token"}, read: grow, fix: pointAt + "a file nothing is writing to"},
		"a blank file":       {env: map[string]string{"ENVX_FIX_FILE": "canary-blank"}, fix: pointAt + "a file holding the secret"},
		"KEY beside a blank": {env: map[string]string{"ENVX_FIX": "canary-env", "ENVX_FIX_FILE": "canary-blank"}, fix: pointAt + "a file holding the secret"},
	}
}

// fixFiles are the in-memory files fixCases name.
func fixFiles() fstest.MapFS {
	return fstest.MapFS{
		"canary-token": {Data: []byte("s3cret\n")},
		"canary-blank": {Data: []byte(" \n")},
		"canary-big":   {Data: make([]byte, MaxSecretFileBytes+1)},
		"canary-dir/x": {Data: []byte("x")},
	}
}

// TestSecret_errors_end_with_their_fix pins that each secret error names the
// fix by variable name: the error ends with "; " and the fix, and carries no
// value and no path. The ENVX_FIX log line a set KEY causes is captured.
func TestSecret_errors_end_with_their_fix(t *testing.T) {
	captureWarns(t)
	for name, tc := range fixCases() {
		t.Run(name, func(t *testing.T) {
			o := &fakeOpener{files: fixFiles(), read: tc.read}
			_, err := Source{Lookup: mapLookup(tc.env), Open: o.Open}.Secret(K("ENVX_FIX"))
			if err == nil {
				t.Fatal("err = nil, want an error")
			}
			if !strings.HasSuffix(err.Error(), "; "+tc.fix) {
				t.Errorf("err = %q, want it to end %q", err, "; "+tc.fix)
			}
			assertErrorOmits(t, err, "canary-")
		})
	}
}

// TestSecretFilePath_errors_name_KEY_FILE_alone pins that a read accepting
// KEY_FILE alone names no other variable: its error and its fix name
// KEY_FILE, never KEY.
func TestSecretFilePath_errors_name_KEY_FILE_alone(t *testing.T) {
	for name, tc := range map[string]struct {
		keyFile string
		want    string
	}{
		"a blank KEY_FILE": {keyFile: " ", want: "secret from ENVX_FIX_FILE: secret file path is blank; set ENVX_FIX_FILE to the secret file's path"},
		"a rejected path":  {keyFile: "../canary-path", want: `secret from ENVX_FIX_FILE: secret file path rejected (must be clean and contain no ".." path component); set ENVX_FIX_FILE to a clean path`},
	} {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{"ENVX_FIX": "canary-env", "ENVX_FIX_FILE": tc.keyFile}
			_, _, err := Source{Lookup: mapLookup(env)}.SecretFilePath(K("ENVX_FIX"))
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			assertNamesKEYFILEAlone(t, err.Error(), K("ENVX_FIX"))
		})
	}
}

// assertNamesKEYFILEAlone fails when text names key other than inside key's
// KEY_FILE.
func assertNamesKEYFILEAlone(t *testing.T, text string, key Key) {
	t.Helper()
	if strings.Contains(strings.ReplaceAll(text, key.file().String(), ""), key.String()) {
		t.Errorf("err = %q names %s, which this read does not accept", text, key)
	}
}

// TestMaxSecretFileBytes_is_the_documented_ceiling pins the exported ceiling
// at the 1 MiB the docs give, so a caller restating it can use the constant.
func TestMaxSecretFileBytes_is_the_documented_ceiling(t *testing.T) {
	if MaxSecretFileBytes != 1<<20 {
		t.Errorf("MaxSecretFileBytes = %d, want %d (1 MiB)", MaxSecretFileBytes, 1<<20)
	}
}

// TestSecret_file_read_stops_at_the_cap pins that a secret file is read for
// at most MaxSecretFileBytes+1 bytes, however much it holds, and not at all
// when its stat already shows it over the cap.
func TestSecret_file_read_stops_at_the_cap(t *testing.T) {
	for name, file := range map[string]struct {
		path string
		want error
		most int
	}{
		"a file that grows":           {path: "canary-token", want: ErrSecretFileGrew, most: MaxSecretFileBytes + 1},
		"a file over the cap at stat": {path: "canary-big", want: ErrSecretFileTooLarge, most: 0},
	} {
		t.Run(name, func(t *testing.T) {
			read := 0
			o := &fakeOpener{files: fixFiles(), read: func(_ string, p []byte) (int, error) {
				if read >= 4*(MaxSecretFileBytes+1) {
					return 0, io.EOF
				}
				for i := range p {
					p[i] = 's'
				}
				read += len(p)
				return len(p), nil
			}}
			_, err := Source{Lookup: mapLookup(map[string]string{"ENVX_CAP_FILE": file.path}), Open: o.Open}.Secret(K("ENVX_CAP"))
			if !errors.Is(err, file.want) {
				t.Fatalf("err = %v, want %v", err, file.want)
			}
			if read > file.most {
				t.Errorf("read %d bytes, want at most %d", read, file.most)
			}
		})
	}
}
