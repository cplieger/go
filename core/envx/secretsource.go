package envx

import (
	"errors"
	"log/slog"
	"strings"
	"unicode"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/core/pathinside"
)

// ErrBlankSecret is returned by the secret calls when KEY, or the file
// KEY_FILE names, is blank: empty, or made only of characters Unicode marks
// White_Space or Default_Ignorable_Code_Point, such as a space, a byte-order
// mark, a zero-width space, a variation selector or a Hangul filler. Any
// other character, a NUL included, makes the value non-blank. A KEY set to
// the empty string beside an unset KEY_FILE is blank too. It is not a
// *MissingError, so a caller's default never hides a variable the operator did
// set.
var ErrBlankSecret = errors.New("envx: secret is blank")

// isBlank reports whether s is empty or made only of characters blank
// reports.
func isBlank(s string) bool {
	for _, c := range s {
		if !blank(c) {
			return false
		}
	}
	return true
}

// blank reports whether c is White_Space or Default_Ignorable_Code_Point. Go
// has no table for the second, so blank derives it as Unicode's
// DerivedCoreProperties.txt does: Other_Default_Ignorable_Code_Point, the
// format characters (Cf) and the variation selectors, less White_Space, which
// the union takes back, and less Prepended_Concatenation_Mark, the
// interlinear annotation characters U+FFF9 to U+FFFB and the Egyptian
// hieroglyph format characters U+13430 to U+1343F.
func blank(c rune) bool {
	switch {
	case unicode.In(c, unicode.White_Space, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector):
		return true
	case !unicode.Is(unicode.Cf, c), unicode.Is(unicode.Prepended_Concatenation_Mark, c):
		return false
	}
	return (c < 0xFFF9 || c > 0xFFFB) && (c < 0x13430 || c > 0x1343F)
}

// SecretSource reports which channel a secret call read: the one its value
// came from, or on a failure the one that failed.
type SecretSource string

// The secret delivery channels SecretWithSource distinguishes.
const (
	// SecretSourceNone means no channel was read: both variables are unset.
	SecretSourceNone SecretSource = "none"
	// SecretSourceEnv means KEY itself was read, KEY_FILE being unset.
	SecretSourceEnv SecretSource = "env"
	// SecretSourceFile means the file KEY_FILE names was read, or KEY_FILE was
	// refused.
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
// KEY_FILE both unset is (zero, false, nil), where Secret answers a
// *MissingError, and every other outcome is Secret's with ok true on success.
// So a KEY_FILE naming a missing or unreadable file is still an error, and so
// are a blank KEY_FILE and an empty KEY with KEY_FILE unset, with FileOnly
// too, so a compose ${UNSET} never turns the secret off. It takes Secret's
// options.
func OptionalSecret(key Key, opts ...SecretOption) (value masked.Secret, ok bool, err error) {
	return Source{}.OptionalSecret(key, opts...)
}

// SecretOption changes how Secret and OptionalSecret read a secret. The zero
// SecretOption changes nothing.
type SecretOption struct {
	fileOnly  bool
	ownerOnly bool
}

// FileOnly reads the secret from KEY_FILE alone, for a secret that must not
// sit in the environment, where docker inspect and every child process see
// it. The checks run in this order: a non-empty KEY fails the call with an
// error naming KEY and telling the operator to use KEY_FILE, since an
// operator who set it believes it is in effect; then a set KEY_FILE decides,
// so an empty KEY beside it is ignored with a warning; then an empty KEY is
// ErrBlankSecret. Both variables unset is, from Secret, a *MissingError whose
// Key is KEY_FILE, and from OptionalSecret, absence.
func FileOnly() SecretOption {
	return SecretOption{fileOnly: true}
}

// OwnerOnlyFile refuses a secret file that is not private, for an app that
// runs code of other users: one another user owns, one other users can reach
// by mode bits or access-control list, a group among them, and one whose reach
// cannot be proven, such as a Source.Open file that is not an *os.File. The
// refusal is ErrSecretFileNotPrivate, before any byte is read; without the
// option only a file everybody can reach is told of, with one
// envx.secret.file_reachable warning. It judges only a file: pass FileOnly
// too, so the secret cannot come from KEY.
func OwnerOnlyFile() SecretOption {
	return SecretOption{ownerOnly: true}
}

// newSecretRead is key's read under opts.
func newSecretRead(key Key, opts []SecretOption) secretRead {
	r := secretRead{key: key}
	for _, o := range opts {
		r.fileOnly = r.fileOnly || o.fileOnly
		r.ownerOnly = r.ownerOnly || o.ownerOnly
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
// KEY_FILE once each. A present KEY_FILE decides, empty included; otherwise a
// set KEY does, empty included. Only both variables unset is absence: a
// *MissingError under required, found false with a nil error otherwise. A
// fileOnly read refuses a non-empty KEY before anything else.
func (s Source) readSecret(r secretRead, required bool) (value masked.Secret, source SecretSource, found bool, err error) {
	v, keySet := s.lookup(r.key)
	path, pathSet := s.lookup(r.fileKey())
	if r.fileOnly && v != "" {
		return masked.Secret{}, SecretSourceNone, false, errors.New("secret from " + r.fileKey().name + ": " + r.key.name +
			" is set, but this secret is read from " + r.fileKey().name + " only; unset " + r.key.name + " and use " + r.fileKey().name)
	}
	if keySet && pathSet {
		warnKeyIgnored(r.key)
	}
	switch {
	case pathSet:
		value, err = s.fromFile(r, path)
		return value, SecretSourceFile, err == nil, err
	case keySet:
		return r.fromEnv(v)
	case !required:
		return masked.Secret{}, SecretSourceNone, false, nil
	case r.fileOnly:
		return masked.Secret{}, SecretSourceNone, false, &MissingError{Key: r.fileKey(), fix: fixKey}
	}
	return masked.Secret{}, SecretSourceNone, false, &MissingError{Key: r.key, fix: fixEither}
}

// fromEnv answers r from KEY's value v, KEY being set and KEY_FILE absent. A
// blank KEY, the empty string included, is ErrBlankSecret, never absence. The text depends on FileOnly alone, so
// Secret, SecretWithSource and OptionalSecret answer the same error.
func (r secretRead) fromEnv(v string) (masked.Secret, SecretSource, bool, error) {
	switch {
	case r.fileOnly: // v is empty: readSecret refused any other KEY first
		return masked.Secret{}, SecretSourceNone, false, r.fail(ErrBlankSecret,
			r.key.name+" is set but empty, and this secret is read from "+r.fileKey().name+" only",
			"unset "+r.key.name+" and use "+r.fileKey().name)
	case isBlank(v):
		return masked.Secret{}, SecretSourceEnv, false, r.failKey(ErrBlankSecret, "secret is blank (empty or only white space and default-ignorable characters)",
			"set "+r.key.name+" to the secret, or "+r.fileKey().name+" to its file's path")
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
	if isBlank(content) {
		return masked.Secret{}, r.fail(ErrBlankSecret, "secret file is blank (empty or only white space and default-ignorable characters)", r.pointFile("a file holding the secret"))
	}
	return masked.NewSecret(trimTrailingLineEnding(content)), nil
}

// warnKeyIgnored logs that a set KEY is ignored for the set KEY_FILE beside
// it, naming both variables and never a value.
func warnKeyIgnored(key Key) {
	slog.Warn("envx.secret.key_ignored", "key", key.name, "file_key", key.file().name)
}

// SecretFilePath is the package-level [SecretFilePath] over s.
func (s Source) SecretFilePath(key Key) (path string, ok bool, err error) {
	key.validate() // before the lookup, which would judge KEY_FILE's name instead
	path, ok = s.lookup(key.file())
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
		fix := "set " + r.fileKey().name + " to the secret file's path"
		if !r.fileOnly {
			fix += ", or unset it to use " + r.key.name
		}
		return r.fail(ErrBlankSecretFilePath, "secret file path is blank", fix)
	case !pathinside.IsCanonical(path) || pathinside.HasDotDot(path):
		return r.fail(ErrSecretFilePathRejected,
			`secret file path rejected (must be clean and contain no ".." path component)`,
			"set "+r.fileKey().name+" to a clean path")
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
