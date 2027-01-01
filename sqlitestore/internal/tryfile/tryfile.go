// Package tryfile asks a disk whether it takes anything.
package tryfile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/cplieger/go/sqlitestore/internal/testhook"
)

// Write writes a small file to the disk and takes it away again. Its name begins like p and is that
// of no other file, since somebody else can have one there.
func Write(p string) error {
	if h := testhook.SmallFile.Load(); h != nil {
		return (*h)()
	}
	f, err := os.CreateTemp(filepath.Dir(p), filepath.Base(p)+"-*")
	if err != nil {
		return err
	}
	_, err = f.WriteString(strings.Repeat("try ", 4096)) // too much for a file system that keeps small ones with their names
	return errors.Join(err, f.Sync(), f.Close(), os.Remove(f.Name()))
}
