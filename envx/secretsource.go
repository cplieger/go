package envx

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/cplieger/go/masked"
)

// ErrBlankSecretFile is returned by Secret and SecretWithSource when KEY_FILE
// names a readable file that is empty or whitespace only: a broken mount, not a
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
// whether KEY is set, on the error paths too. KEY_FILE wins when it is set, so
// a caller can warn that a KEY it also set was ignored:
//
//	v, src, keySet, err := envx.SecretWithSource("PFX_PASSWORD")
//	if src == envx.SecretSourceFile && keySet { /* warn */ }
//
// keySet means KEY is present in the environment, as os.LookupEnv reports it,
// even when its value is empty.
func SecretWithSource(key Key) (value masked.Secret, source SecretSource, keySet bool, err error) {
	return Source{}.SecretWithSource(key)
}

// SecretFilePath returns the path KEY_FILE names, for a caller that reads the
// file itself, such as on every use to follow a rotated secret. Unset is
// ("", false, nil). A present KEY_FILE passes the checks Secret applies before
// it opens a file, and fails with ErrBlankSecretFilePath or
// ErrSecretFilePathRejected; the error names KEY_FILE, never the path. The file
// itself is not opened.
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
	key.validate()
	if path := os.Getenv(string(secretFileKey(key))); path != "" {
		data, readErr := readSecretFile(path)
		if readErr != nil {
			return masked.Secret{}, SecretSourceFile, false, fmt.Errorf("read secret file for %s: %w", key, readErr)
		}
		content := string(data)
		// Blankness is judged on the trimmed content; the value keeps every byte
		// but one trailing line ending.
		if strings.TrimSpace(content) == "" {
			return masked.Secret{}, SecretSourceFile, false, fmt.Errorf("%w for %s: %s", ErrBlankSecretFile, key, path)
		}
		return masked.NewSecret(trimTrailingLineEnding(content)), SecretSourceFile, false, nil
	}
	v, reqErr := Require(key)
	if reqErr != nil {
		return masked.Secret{}, SecretSourceNone, false, reqErr
	}
	return masked.NewSecret(v), SecretSourceEnv, false, nil
}

// SecretFilePath is the package-level [SecretFilePath] over s.
func (s Source) SecretFilePath(key Key) (path string, ok bool, err error) {
	key.validate()
	return "", false, nil
}

// trimTrailingLineEnding removes at most one trailing "\n" or "\r\n", the one
// an editor or `kubectl create secret --from-file` appends. Every other byte is
// the credential, so the file channel answers what KEY would for the same
// value; a value ending in a real newline cannot be stored this way.
func trimTrailingLineEnding(s string) string {
	if !strings.HasSuffix(s, "\n") {
		return s
	}
	return strings.TrimSuffix(strings.TrimSuffix(s, "\n"), "\r")
}
