package filesafe

import (
	"fmt"
	"os"
	"path/filepath"
)

// CheckPrivateFile proves from the open handle f that it is a regular file the
// effective uid owns, holding no mode bit beyond 0600 (no execute, setuid,
// setgid or sticky bit) and no access-control entry granting another principal
// more than the metadata reads: the verdict for a key file. A list that cannot
// be read or decoded is refused too, an O_PATH handle's included, so f must be
// open for reading or writing. Refusals (errors.Is): ErrUnsafePath for a nil f,
// ErrNotRegular, ErrNotOwned and ErrModeTooOpen. On Windows it returns
// ErrModeUnsupported.
func CheckPrivateFile(f *os.File) error {
	if f == nil {
		return fmt.Errorf("%w: nil file", ErrUnsafePath)
	}
	name := filepath.Clean(f.Name())
	return nameOSErr(name, "check the private file", checkPrivateFile(f, name))
}

// CheckDataFile proves from the open handle f that it is a regular file the
// effective uid owns, and reports who else can reach it as CheckDataDir does:
// nil for the owner alone, a *Reach of Kind ReachFile naming the classes, or
// Kind ReachUnproven. Reach never refuses. Refusals (errors.Is):
// ErrUnsafePath for a nil f, ErrNotRegular and ErrNotOwned. f must be open
// for reading or writing; an O_PATH handle cannot have its access-control
// list read, so CheckDataFile reports ReachUnproven. On Windows it returns
// ErrModeUnsupported.
func CheckDataFile(f *os.File) (*Reach, error) {
	if f == nil {
		return nil, fmt.Errorf("%w: nil file", ErrUnsafePath)
	}
	name := filepath.Clean(f.Name())
	reach, err := checkDataFile(f, name)
	return reach, nameOSErr(name, "check the data file", err)
}
