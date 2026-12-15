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
// be read or decoded is refused too, since key material must be shown
// owner-only. Refusals (errors.Is): ErrUnsafePath for a nil f, ErrNotRegular,
// ErrNotOwned and ErrModeTooOpen. On Windows it returns ErrModeUnsupported.
func CheckPrivateFile(f *os.File) error {
	if f == nil {
		return fmt.Errorf("%w: nil file", ErrUnsafePath)
	}
	name := filepath.Clean(f.Name())
	return nameOSErr(name, "check the private file", checkPrivateFile(f, name))
}
