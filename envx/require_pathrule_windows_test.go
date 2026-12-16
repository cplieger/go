package envx

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// TestSecret_trailing_dot_alias_of_a_directory_is_refused pins that a path the rule
// accepts delivers only a regular file's content even where the OS rewrites it:
// Windows strips the trailing periods of dir\... and opens dir itself
// (https://learn.microsoft.com/en-us/dotnet/standard/io/file-path-formats#trim-characters).
func TestSecret_trailing_dot_alias_of_a_directory_is_refused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "...")
	t.Setenv("ENVX_TEST_PATHRULE", "from-env")
	t.Setenv("ENVX_TEST_PATHRULE_FILE", p)

	v, err := Secret(K("ENVX_TEST_PATHRULE"))
	if errors.Is(err, ErrSecretFilePathRejected) {
		t.Fatalf("Secret() = %v for %q; the rule judges the spelling, and \"...\" is a name, not a \"..\" component", err, p)
	}
	if !errors.Is(err, ErrSecretFileUnreadable) {
		t.Errorf("Secret() = %v for %q, want errors.Is ErrSecretFileUnreadable", err, p)
	}
	if err != nil && !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("Secret() = %v for %q, want the not-a-regular-file reason: the alias names a directory", err, p)
	}
	if !v.IsZero() {
		t.Errorf("value = %q for a refused path, want empty: a broken pointer never falls through to KEY", v)
	}
}

// TestSecretFilePath_Windows_spellings pins the path rule on the Windows path
// forms (https://learn.microsoft.com/en-us/dotnet/standard/io/file-path-formats):
// a drive-relative or UNC path written as Clean writes it is returned as
// written, and one with a ".." component or a spelling Clean rewrites, such as
// a forward slash, is refused before anything is opened.
func TestSecretFilePath_Windows_spellings(t *testing.T) {
	for name, tc := range map[string]struct {
		path string
		want error
	}{
		"drive-relative":                {path: `C:token`},
		"drive-relative in a directory": {path: `C:secrets\token`},
		"UNC":                           {path: `\\host\share\token`},
		"an absolute traversal":         {path: `C:\run\..\token`, want: ErrSecretFilePathRejected},
		"a drive-relative traversal":    {path: `C:secrets\..\token`, want: ErrSecretFilePathRejected},
		"a UNC traversal":               {path: `\\host\share\a\..\token`, want: ErrSecretFilePathRejected},
		"a traversal above a UNC share": {path: `\\host\share\..\token`, want: ErrSecretFilePathRejected},
		"forward slashes":               {path: `C:/run/token`, want: ErrSecretFilePathRejected},
		"a doubled separator":           {path: `C:\run\\token`, want: ErrSecretFilePathRejected},
	} {
		path, want := tc.path, tc.want
		t.Run(name, func(t *testing.T) {
			src := Source{Lookup: mapLookup(map[string]string{"ENVX_WIN_FILE": path})}
			got, ok, err := src.SecretFilePath(K("ENVX_WIN"))
			assertSecretErr(t, err, want)
			if want == nil && (got != path || !ok) {
				t.Errorf("SecretFilePath = (%q, %v), want (%q, true)", got, ok, path)
			}
		})
	}
}
