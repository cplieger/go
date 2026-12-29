// Package systembin runs a binary baked into the image from /usr/bin or /bin, never from PATH.
//
// A PATH that lists a writable directory before the system ones lets whoever writes it choose the binary a bare
// name runs. [Command], [Path] and [Has] answer from the fixed directories alone and read no environment, so neither
// PATH nor any other variable can widen them. A miss is refused with [ErrNotFound] rather than looked up on PATH.
package systembin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ErrNotFound reports a name with a path separator, or one with no regular executable file in the directories. Its
// text never holds the name, which the caller already has and which may be a path.
var ErrNotFound = errors.New("systembin: not an image-baked binary")

// systemDirs is searched in order. Both entries because an image need not be usrmerged; /usr/local/bin is left out
// as writable by an admin group on some hosts. A var only so this package's tests can point it at a stub.
var systemDirs = []string{"/usr/bin", "/bin"}

// Path returns the absolute path of the first regular executable file named name in /usr/bin, then /bin. A symlink
// is followed to judge its target, and the returned path keeps the link's name.
func Path(name string) (string, error) {
	if name == "" || strings.ContainsRune(name, '/') || strings.ContainsRune(name, filepath.Separator) {
		return "", fmt.Errorf("%w: the name is not a bare binary name", ErrNotFound)
	}
	for _, dir := range systemDirs {
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%w: no regular executable of that name in %s", ErrNotFound, strings.Join(systemDirs, ", "))
}

// Has reports whether [Path] finds name, so a presence check and the spawn it guards ask about the same file.
func Has(name string) bool {
	_, err := Path(name)
	return err == nil
}

// Command returns exec.CommandContext(ctx, p, args...) for p = [Path](name). It leaves the child's environment
// unset, so the child inherits the caller's unless the caller sets cmd.Env; [SearchPath] gives a PATH value for it.
func Command(ctx context.Context, name string, args ...string) (*exec.Cmd, error) {
	p, err := Path(name)
	if err != nil {
		return nil, err
	}
	return exec.CommandContext(ctx, p, args...), nil
}

// SearchPath returns the directories [Path] searches as a PATH value, "/usr/bin:/bin" on Unix. A child that runs
// other binaries by bare name, as a shell script does, looks them up there only when the caller sets PATH to it.
func SearchPath() string {
	return strings.Join(systemDirs, string(os.PathListSeparator))
}
