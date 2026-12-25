// Package envx reads the few settings an app takes from its environment, and
// says all that is wrong with them at once:
//
//	env := envx.New(os.LookupEnv)
//	listen := env.String("LISTEN_ADDR", ":8080")
//	every := env.Duration("SCAN_EVERY", 6*time.Hour)
//	token := env.Secret("GITHUB_TOKEN") // or the file GITHUB_TOKEN_FILE names
//	if err := env.Err(); err != nil {
//		return err // every wrong setting, with its name and what it wants
//	}
//
// Spaces around a value do not count, and an empty value is as good as none.
// A secret is taken as it is, and an empty one is a mistake.
package envx

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/core/masked"
)

// maxSecret is the largest file a secret is read from.
const maxSecret = 1 << 20

// Env reads settings and remembers what was wrong. It is for one goroutine.
type Env struct {
	lookup func(string) (string, bool)
	errs   []error
}

// New reads with lookup, which is os.LookupEnv or a test's own.
func New(lookup func(string) (string, bool)) *Env { return &Env{lookup: lookup} }

// Err is everything that was wrong so far, nil if nothing was.
func (e *Env) Err() error { return errors.Join(e.errs...) }

func (e *Env) wrong(name, format string, args ...any) {
	e.errs = append(e.errs, fmt.Errorf("setting %s: "+format, append([]any{name}, args...)...))
}

func (e *Env) get(name string) string {
	v, _ := e.lookup(name)
	return strings.TrimSpace(v)
}

// String returns the setting, or def if there is none.
func (e *Env) String(name, def string) string {
	if v := e.get(name); v != "" {
		return v
	}
	return def
}

// Must returns the setting; it is wrong if there is none.
func (e *Env) Must(name string) string {
	v := e.get(name)
	if v == "" {
		e.wrong(name, "it is missing")
	}
	return v
}

// Bool returns true for true, 1, yes and on, and false for their opposites.
func (e *Env) Bool(name string, def bool) bool {
	switch v := e.get(name); strings.ToLower(v) {
	case "":
		return def
	case "true", "1", "yes", "on":
		return true
	case "false", "0", "no", "off":
		return false
	default:
		e.wrong(name, "%s is neither true nor false", show(v))
		return def
	}
}

// Int returns a whole number from least to most.
func (e *Env) Int(name string, def, least, most int) int {
	v := e.get(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < least || n > most {
		e.wrong(name, "%s is no whole number from %d to %d", show(v), least, most)
		return def
	}
	return n
}

// Duration returns a time such as 30s, 1h30m or 6h, not below 0. "off" is 0,
// for what happens every so often or not at all.
func (e *Env) Duration(name string, def time.Duration) time.Duration {
	v := e.get(name)
	switch strings.ToLower(v) {
	case "":
		return def
	case "off":
		return 0
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		e.wrong(name, "%s is no time such as 30s, 1h30m or 6h", show(v))
		return def
	}
	return d
}

// Secret returns the secret in name, or in the file that name_FILE holds the
// path of, as Docker secrets give it. It is zero if both are missing. Both at
// once, an empty file and one that cannot be read are wrong: an app must not
// start without the protection somebody meant to give it. No message shows the
// path: somebody may have put the secret itself there. The log says when every
// user of the computer can read the file.
func (e *Env) Secret(name string) masked.Secret {
	value, set := e.lookup(name)
	path := e.get(name + "_FILE")
	switch {
	case path == "":
		if _, empty := e.lookup(name + "_FILE"); empty {
			e.wrong(name+"_FILE", "it is empty; give the path of the file, or leave it out")
		}
		if set && blank(value) {
			e.wrong(name, "it is empty; set it, or leave it out")
			return masked.Secret{}
		}
		return masked.NewSecret(strings.TrimRight(value, "\r\n"))
	case value != "":
		e.wrong(name, "%s_FILE is set too; keep one of them", name)
		return masked.Secret{}
	}
	if !filepath.IsAbs(path) {
		e.wrong(name+"_FILE", "it is no path that begins with /; the secret itself belongs into %s", name)
		return masked.Secret{}
	}
	text, exposed, err := read(path)
	if p, ok := errors.AsType[*fs.PathError](err); ok {
		err = p.Err
	}
	secret := strings.TrimRight(string(text), "\r\n")
	switch {
	case err != nil:
		e.wrong(name+"_FILE", "its file cannot be read: %w", err)
	case blank(secret):
		e.wrong(name+"_FILE", "its file is empty")
	default:
		if exposed {
			slog.Warn("every user of this computer can read a secret; take away their right to its file", "setting", name+"_FILE")
		}
		return masked.NewSecret(secret)
	}
	return masked.Secret{}
}

func read(path string) (text []byte, exposed bool, err error) {
	f, err := filesafe.OpenFile(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	text, err = filesafe.ReadFrom(f, maxSecret)
	return text, filesafe.OpenToAll(info), err
}

// MustSecret is Secret; it is wrong if there is none.
func (e *Env) MustSecret(name string) masked.Secret {
	before := len(e.errs)
	s := e.Secret(name)
	if s.IsZero() && len(e.errs) == before {
		e.wrong(name, "it is missing; set it, or %s_FILE to the path of a file that holds it", name)
	}
	return s
}

// blank reports whether s has nothing a person can see, such as a line end or
// the mark some editors put at the start of a file.
func blank(s string) bool {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) }) == ""
}

// show is a mistyped value for a message. Somebody may have put a password in
// the wrong place, so it shows only what looks like a short number or word.
func show(v string) string {
	word := len(v) <= 5 && strings.Trim(strings.ToLower(v), "abcdefghijklmnopqrstuvwxyz") == ""
	number := len(v) <= 12 && strings.ContainsAny(v[:1], "+-.0123456789")
	if word || number {
		return strconv.Quote(v)
	}
	return "its value"
}
