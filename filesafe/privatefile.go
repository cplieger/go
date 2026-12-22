package filesafe

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
)

// CheckPrivateFile judges the file f is open on as CheckDataFile does,
// refusing what it refuses. When the file is reachable by others it logs one
// path-free warning through slog.Default() and returns nil.
//
// Deprecated: use CheckDataFile, which returns the reach. CheckPrivateFile no
// longer refuses a key file for its reach and goes at the next major version.
func CheckPrivateFile(f *os.File) error {
	reach, err := CheckDataFile(f)
	if err != nil {
		return err
	}
	warnPrivate(slog.Default(), "file", reach)
	return nil
}

// ReachOf reports who besides its owner can reach the regular file or
// directory f is open on, as CheckDataFile and CheckDataDir do, whoever owns
// it: the owner left out is the uid on f's descriptor. It refuses no owner or
// mode and authorizes no write; probe the descriptor you read or write
// through (docs/file-modes.md). Refusals (errors.Is): ErrUnsafePath for a nil
// f, ErrNotRegular for another kind of object, and a failed stat, such as
// fs.ErrClosed after a Close. On Windows a non-nil f is ErrModeUnsupported.
func ReachOf(f *os.File) (*Reach, error) {
	if f == nil {
		return nil, fmt.Errorf("%w: nil file", ErrUnsafePath)
	}
	name := filepath.Clean(f.Name())
	reach, err := probeReach(f, name)
	return reach, nameOSErr(name, "probe the reach", err)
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
