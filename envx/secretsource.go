package envx

import (
	"errors"
	"log/slog"
	"strings"
	"unicode"

	"github.com/cplieger/go/masked"
	"github.com/cplieger/go/pathinside"
)

// ErrBlankSecret is returned by the secret calls when KEY, or the file
// KEY_FILE names, holds no visible character: only whitespace, format
// characters such as a byte-order mark, and variation selectors. OptionalSecret
// also returns it for a KEY set but empty beside an unset KEY_FILE. Such a
// value is a broken mount, an unset interpolation or a paste nobody can type,
// not a secret. It is not a *MissingError, so a caller's default never hides a
// value the operator did set.
var ErrBlankSecret = errors.New("envx: secret is blank")

// invisible reports whether s holds no visible character. Visible content is
// returned as set, padding included, so a caller can still judge it.
func invisible(s string) bool {
	for _, c := range s {
		if !unicode.IsSpace(c) && !unicode.Is(unicode.Cf, c) && !unicode.Is(unicode.Variation_Selector, c) {
			return false
		}
	}
	return true
}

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

// SecretWithSource is Secret, also reporting the channel that answered, on an
// error too. Absence is SecretSourceNone with a *MissingError, never a zero
// value alone.
func SecretWithSource(key Key) (value masked.Secret, source SecretSource, err error) {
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

// OptionalSecret is Secret for a secret a deployment may leave out: KEY and
// KEY_FILE both unset is (zero, false, nil), and every other outcome is
// Secret's with ok true on success, so a KEY_FILE naming a missing or
// unreadable file is still an error. A variable that is set but empty fails
// closed, with FileOnly too: an empty KEY_FILE is ErrBlankSecretFilePath, and
// an empty KEY beside an unset KEY_FILE ErrBlankSecret, so a compose
// ${UNSET} never turns the secret off. A set KEY_FILE still wins over KEY, an
// empty one included, so with FileOnly too KEY= beside a readable KEY_FILE
// reads the file. It takes Secret's options.
func OptionalSecret(key Key, opts ...SecretOption) (value masked.Secret, ok bool, err error) {
	return Source{}.OptionalSecret(key, opts...)
}

// SecretOption changes how Secret and OptionalSecret read a secret. The zero
// SecretOption changes nothing.
type SecretOption struct {
	fileOnly bool
}

// FileOnly reads the secret from KEY_FILE alone, for a secret that must not
// sit in the environment, where docker inspect and every child process see
// it. A set KEY fails the call with an error naming KEY and telling the
// operator to use KEY_FILE, since an operator who set it believes it is in
// effect. An unset KEY_FILE is, from Secret, a *MissingError whose Key is
// KEY_FILE, and from OptionalSecret, absence.
func FileOnly() SecretOption {
	return SecretOption{fileOnly: true}
}

// newSecretRead is key's read under opts.
func newSecretRead(key Key, opts []SecretOption) secretRead {
	r := secretRead{key: key}
	for _, o := range opts {
		r.fileOnly = r.fileOnly || o.fileOnly
	}
	return r
}

// Secret is the package-level [Secret] over s.
func (s Source) Secret(key Key, opts ...SecretOption) (masked.Secret, error) {
	v, _, _, err := s.readSecret(newSecretRead(key, opts), true)
	return v, err
}

// OptionalSecret is the package-level [OptionalSecret] over s.
func (s Source) OptionalSecret(key Key, opts ...SecretOption) (value masked.Secret, ok bool, err error) {
	v, _, found, err := s.readSecret(newSecretRead(key, opts), false)
	return v, found, err
}

// SecretWithSource is the package-level [SecretWithSource] over s.
func (s Source) SecretWithSource(key Key) (value masked.Secret, source SecretSource, err error) {
	v, src, _, err := s.readSecret(secretRead{key: key}, true)
	return v, src, err
}

// readSecret is every secret call's one resolution, reading KEY and then
// KEY_FILE once each. A present KEY_FILE decides, empty included. Under
// required, absence is a *MissingError; otherwise only both variables unset
// is found false with a nil error. A fileOnly read refuses a non-empty KEY
// before anything else.
func (s Source) readSecret(r secretRead, required bool) (value masked.Secret, source SecretSource, found bool, err error) {
	v, keySet := s.lookup(r.key)
	path, pathSet := s.lookup(r.fileKey())
	if r.fileOnly && v != "" {
		return masked.Secret{}, SecretSourceNone, false, errors.New("secret from " + string(r.fileKey()) + ": " + string(r.key) +
			" is set, but this secret is read from " + string(r.fileKey()) + " only; unset " + string(r.key) + " and use " + string(r.fileKey()))
	}
	if v != "" && path != "" {
		warnKeyIgnored(r.key)
	}
	switch {
	case !required && !pathSet && !keySet:
		return masked.Secret{}, SecretSourceNone, false, nil
	case !pathSet:
		return r.fromEnv(v, required)
	}
	value, err = s.fromFile(r, path)
	return value, SecretSourceFile, err == nil, err
}

// fromEnv answers r from KEY's value v, KEY_FILE being absent. An empty KEY
// is a *MissingError under required, and ErrBlankSecret for an optional read,
// which reaches here only with KEY set, a fileOnly one included.
func (r secretRead) fromEnv(v string, required bool) (masked.Secret, SecretSource, bool, error) {
	switch {
	case r.fileOnly && !required:
		return masked.Secret{}, SecretSourceNone, false, r.fail(ErrBlankSecret,
			string(r.key)+" is set but empty, and this secret is read from "+string(r.fileKey())+" only",
			"unset "+string(r.key)+" to leave the secret out, or set "+string(r.fileKey())+" to the secret file's path")
	case r.fileOnly:
		return masked.Secret{}, SecretSourceNone, false, &MissingError{Key: r.fileKey(), fix: "set " + string(r.fileKey())}
	case v == "" && !required:
		return masked.Secret{}, SecretSourceEnv, false, r.failKey(ErrBlankSecret, "secret is set but empty",
			"set "+string(r.key)+" to the secret, or unset it to leave the secret out")
	case v == "":
		return masked.Secret{}, SecretSourceNone, false, &MissingError{Key: r.key, fix: "set " + string(r.key) + " or " + string(r.fileKey())}
	case invisible(v):
		return masked.Secret{}, SecretSourceEnv, false, r.failKey(ErrBlankSecret, "secret is blank (no visible character)",
			"set "+string(r.key)+" to the secret, or "+string(r.fileKey())+" to its file's path")
	}
	return masked.NewSecret(v), SecretSourceEnv, true, nil
}

// fromFile answers r from the file KEY_FILE names at path.
func (s Source) fromFile(r secretRead, path string) (masked.Secret, error) {
	if err := r.checkPath(path); err != nil {
		return masked.Secret{}, err
	}
	data, err := s.readSecretFile(r, path)
	if err != nil {
		return masked.Secret{}, err
	}
	content := string(data)
	if invisible(content) {
		return masked.Secret{}, r.fail(ErrBlankSecret, "secret file is blank (no visible character)", r.pointFile("a file holding the secret"))
	}
	return masked.NewSecret(trimTrailingLineEnding(content)), nil
}

// warnKeyIgnored logs that a set KEY is ignored for the set KEY_FILE beside
// it, naming both variables and never a value.
func warnKeyIgnored(key Key) {
	slog.Warn("envx.secret.key_ignored", "key", string(key), "file_key", string(secretFileKey(key)))
}

// SecretFilePath is the package-level [SecretFilePath] over s.
func (s Source) SecretFilePath(key Key) (path string, ok bool, err error) {
	key.validate() // before the lookup, which would judge KEY_FILE's name instead
	path, ok = s.lookup(secretFileKey(key))
	if !ok {
		return "", false, nil
	}
	if err := (secretRead{key: key, fileOnly: true}).checkPath(path); err != nil {
		return "", false, err
	}
	return path, true, nil
}

// checkPath applies the checks a present KEY_FILE's path must pass before it
// is opened. The path is judged as written: IsCanonical refuses any spelling
// Clean would rewrite and HasDotDot a ".." component, while two dots inside a
// name, as in key..v2, pass, so the checked and the opened bytes agree.
func (r secretRead) checkPath(path string) error {
	switch {
	case strings.TrimSpace(path) == "":
		fix := "set " + string(r.fileKey()) + " to the secret file's path"
		if !r.fileOnly {
			fix += ", or unset it to use " + string(r.key)
		}
		return r.fail(ErrBlankSecretFilePath, "secret file path is blank", fix)
	case !pathinside.IsCanonical(path) || pathinside.HasDotDot(path):
		return r.fail(ErrSecretFilePathRejected,
			`secret file path rejected (must be clean and contain no ".." path component)`,
			"set "+string(r.fileKey())+" to a clean path")
	}
	return nil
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
