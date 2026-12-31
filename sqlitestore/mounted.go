package sqlitestore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/cplieger/go/sqlitestore/internal/testhook"
)

// mounted refuses a folder for a new store that is gone with the container it is in: one
// that nobody has mounted, whether the image brings it along or it is not there at all. The
// app would work until the container is replaced, which is at its next update. Whoever wants
// just that, as for a trial, mounts a tmpfs. A store that is there is not shut away.
func mounted(dir string) error {
	err := stays(dir)
	if !errors.Is(err, ErrNotMounted) {
		return err
	}
	if held, e := storeIn(dir); e == nil && len(held) > 0 {
		return nil
	}
	return err
}

// orNotMounted is err, or [ErrNotMounted] where a folder is a part of the container that has no
// store, or cannot be entered: an image can bring one along that belongs to another user, and
// on the machine there is none whose rights a person could change.
func orNotMounted(dir string, err error) error {
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, ErrMissing) {
		if e := mounted(dir); errors.Is(e, ErrNotMounted) {
			return e
		}
	}
	return err
}

// stays says whether what is written into a folder outlives the container.
func stays(dir string) error {
	there := filepath.Clean(dir)
	for {
		p, err := filepath.EvalSymlinks(there)
		if err == nil {
			there = p
			break
		}
		if errors.Is(err, fs.ErrPermission) { // what is above it says enough
			there = filepath.Clean(dir)
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return plain(err)
		}
		there = filepath.Dir(there)
	}
	text, container := mounts()
	if testhook.Mounts.Load() == nil && (strings.HasPrefix(there+"/", "/tmp/") || strings.HasPrefix(there+"/", "/var/tmp/")) {
		return nil // nobody expects that this stays
	}
	m := mountOf(text, there)
	switch {
	case !container && !m.layers:
		return nil
	case m.at == "/":
		return fmt.Errorf("%w: %s is a part of the container", ErrNotMounted, dir)
	case nameless.MatchString(m.from):
		return fmt.Errorf("%w: %s is in a volume without a name", ErrNotMounted, dir)
	}
	return nil
}

// nameless is where Docker and Podman keep a volume that an image has declared and nobody
// has given a name.
var nameless = regexp.MustCompile(`/[0-9a-f]{64}/_data(/|$)`)

// mounts is what the kernel says is mounted for this program, or nothing when it does not
// say it, and whether Docker or Podman has left its sign that this is a container.
func mounts() (text string, container bool) {
	if m := testhook.Mounts.Load(); m != nil {
		return *m, false
	}
	b, _ := os.ReadFile("/proc/self/mountinfo")
	return string(b), slices.ContainsFunc([]string{"/.dockerenv", "/run/.containerenv"}, func(p string) bool { _, err := os.Stat(p); return err == nil })
}

// mount is the one a folder lies in: where that is, and what of its file system is there.
type mount struct {
	at, from string
	layers   bool // the root is made of layers, as every runtime of containers has it by default
}

// mountOf reads proc_pid_mountinfo(5). The later one of two at the same place covers the
// other.
func mountOf(mounts, dir string) (m mount) {
	for line := range strings.Lines(mounts) {
		left, right, _ := strings.Cut(line, " - ")
		f, system := strings.Fields(left), strings.Fields(right)
		if len(f) < 5 || len(system) == 0 {
			continue
		}
		p := unquote.Replace(f[4])
		if p == "/" && strings.Contains(system[0], "overlay") {
			m.layers = true
		}
		if (p == "/" || p == dir || strings.HasPrefix(dir, p+"/")) && len(p) >= len(m.at) {
			m.at, m.from = p, unquote.Replace(f[3])
		}
	}
	return m
}

// unquote is for the signs that the kernel writes as a number.
var unquote = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
