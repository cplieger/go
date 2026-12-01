package envx

import (
	"errors"
	"strings"

	"github.com/cplieger/go/masked"
	"github.com/cplieger/go/pathinside"
)

// ErrBlankSecretFile is returned by the secret calls when KEY_FILE names a
// readable file that is empty or whitespace only: a broken mount, not a
// secret. It is not a *MissingError, so a caller's default never hides a mount
// the operator did configure.
var ErrBlankSecretFile = errors.New("envx: secret file is blank")

// secretFileKey names key's companion path variable.
func secretFileKey(key Key) Key {
	return key + "_FILE"
}

// SecretSource reports which channel a secret value came from.
type SecretSource string

// The secret delivery channels SecretWithSource distinguishes.
const (
	// SecretSourceNone means no value was found in either channel.
	SecretSourceNone SecretSource = "none"
	// SecretSourceEnv means the value came from KEY itself.
	SecretSourceEnv SecretSource = "env"
	// SecretSourceFile means the value came from the file named by KEY_FILE.
	SecretSourceFile SecretSource = "file"
)

// SecretWithSource is Secret, also reporting the channel that answered and
// whether KEY is present, empty included, on an error too, so a caller can
// warn that a KEY it also set was ignored for KEY_FILE:
//
//	v, src, keySet, err := envx.SecretWithSource("PFX_PASSWORD")
//	if src == envx.SecretSourceFile && keySet { /* warn */ }
//
// Absence is SecretSourceNone with a *MissingError, never a zero value alone.
func SecretWithSource(key Key) (value masked.Secret, source SecretSource, keySet bool, err error) {
	return Source{}.SecretWithSource(key)
}

// SecretFilePath returns the path KEY_FILE names, for a caller that reads the
// file itself, such as on every use to follow a rotated secret. Absent is
// ("", false, nil). A present KEY_FILE passes the checks Secret applies before
// it opens a file, or fails with ErrBlankSecretFilePath or
// ErrSecretFilePathRejected; the error names KEY_FILE, never the path. The
// file itself is not opened, and KEY_FILE is read once.
func SecretFilePath(key Key) (path string, ok bool, err error) {
	return Source{}.SecretFilePath(key)
}

// Secret is the package-level [Secret] over s.
func (s Source) Secret(key Key) (masked.Secret, error) {
	v, _, _, err := s.SecretWithSource(key)
	return v, err
}

// SecretWithSource is the package-level [SecretWithSource] over s.
func (s Source) SecretWithSource(key Key) (value masked.Secret, source SecretSource, keySet bool, err error) {
	v, keySet := s.lookup(key)
	path, ok, err := s.SecretFilePath(key)
	if err != nil {
		return masked.Secret{}, SecretSourceFile, keySet, err
	}
	if !ok {
		if v == "" {
			return masked.Secret{}, SecretSourceNone, keySet, &MissingError{Key: key}
		}
		return masked.NewSecret(v), SecretSourceEnv, keySet, nil
	}
	data, err := s.readSecretFile(key, path)
	if err != nil {
		return masked.Secret{}, SecretSourceFile, keySet, err
	}
	content := string(data)
	// Blankness is judged on the trimmed content; the value keeps every byte
	// but one trailing line ending.
	if strings.TrimSpace(content) == "" {
		return masked.Secret{}, SecretSourceFile, keySet, secretFileError(key, ErrBlankSecretFile, "secret file is blank")
	}
	return masked.NewSecret(trimTrailingLineEnding(content)), SecretSourceFile, keySet, nil
}

// SecretFilePath is the package-level [SecretFilePath] over s.
func (s Source) SecretFilePath(key Key) (path string, ok bool, err error) {
	key.validate() // before the lookup, which would judge KEY_FILE's name instead
	path, ok = s.lookup(secretFileKey(key))
	// The path is judged as written: IsCanonical refuses any spelling Clean
	// would rewrite and HasDotDot a ".." component, while two dots inside a
	// name, as in key..v2, pass, so the checked and the opened bytes agree.
	switch {
	case !ok:
		return "", false, nil
	case strings.TrimSpace(path) == "":
		return "", false, secretFileError(key, ErrBlankSecretFilePath, "secret file path is blank")
	case !pathinside.IsCanonical(path) || pathinside.HasDotDot(path):
		return "", false, secretFileError(key, ErrSecretFilePathRejected,
			`secret file path rejected (must be clean and contain no ".." path component)`)
	}
	return path, true, nil
}

// trimTrailingLineEnding removes at most one trailing "\n" or "\r\n", the line
// ending echo or an editor writes after a value. Every other byte is the
// credential, so the file channel answers what KEY would for the same value;
// a value that itself ends in a newline is written with a second one.
func trimTrailingLineEnding(s string) string {
	if !strings.HasSuffix(s, "\n") {
		return s
	}
	return strings.TrimSuffix(strings.TrimSuffix(s, "\n"), "\r")
}
