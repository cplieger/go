package filesafe

import (
	"fmt"
	"path/filepath"
	"strings"
)

// ValidatePath runs the check the absolute-path entry points run (WriteFile,
// WriteReader, NewPendingFile, ReadBounded), so the two cannot drift: nil,
// ErrEmptyPath or ErrUnsafePath. Unlike filepath.IsAbs it also refuses an
// embedded NUL byte. It consults nothing on the filesystem, so nil is no
// promise a write succeeds (ProbeWritable answers that), and absolute is not
// confinement: Clean resolves ".." lexically, so confine writes to a tree
// with WriteFileInRoot or WriteReaderInRoot.
func ValidatePath(path string) error {
	_, err := validateAbsClean(path)
	return err
}

// validateAbsClean requires path to be non-empty and null-byte-free and to
// clean to an absolute path, returning the cleaned form. This is not a
// containment boundary (filepath.Clean normalizes ".." in an absolute path);
// callers needing writes confined to a directory tree use the
// *os.Root-backed APIs (WriteFileInRoot / WriteReaderInRoot).
func validateAbsClean(path string) (string, error) {
	if path == "" {
		return "", ErrEmptyPath
	}
	if strings.ContainsRune(path, 0) {
		return "", fmt.Errorf("%w: contains null byte", ErrUnsafePath)
	}
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return "", &NameError{name: new(path), Class: ErrUnsafePath, Detail: "not absolute"}
	}
	return clean, nil
}
