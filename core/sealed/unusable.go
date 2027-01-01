package sealed

import (
	"errors"
	"io/fs"

	"github.com/cplieger/go/core/filesafe"
)

// UnusableReason says in one word why a key file that lies at its path could not be opened,
// from the error of OpenKeyFile or OpenKeyFileReadOnly, for the fact "reason" of go/health's
// condition key_file_unusable. Each word asks a person for another step:
//
//   - "damaged": the file holds no key, as an empty one.
//   - "wrong_owner": the file, the folder it lies in, or the lock file beside it belongs to
//     another user than the app's, as a copy that root has made.
//   - "no_access": the app may not read it, or may not write in its folder.
//   - "other": anything else, such as another program that holds it, or a disk that fails.
//
// It is "" for nil, and for ErrNoKey, which says that no file is there.
func UnusableReason(err error) string {
	var of *Error
	switch {
	case err == nil || errors.Is(err, ErrNoKey):
		return ""
	case errors.Is(err, ErrKeyFileFormat):
		return "damaged"
	case errors.As(err, &of) && of.owner, errors.Is(err, filesafe.ErrNotOwned):
		return "wrong_owner"
	case errors.Is(err, fs.ErrPermission):
		return "no_access"
	}
	return "other"
}
