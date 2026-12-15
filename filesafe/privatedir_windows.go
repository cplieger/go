package filesafe

import (
	"os"
)

// ensurePrivateDir refuses: ownership by the effective uid and a 0700 mode
// have no Windows equivalent (access is an ACL), so no verdict could keep
// EnsurePrivateDir's guarantee. The two checks refuse for the same reason.
func ensurePrivateDir(clean string, _ *cfg) (PrivateDirResult, error) {
	return PrivateDirResult{}, &NameError{name: new(clean), Class: ErrModeUnsupported, Detail: "EnsurePrivateDir"}
}

func checkPrivateDir(clean string) error {
	return &NameError{name: new(clean), Class: ErrModeUnsupported, Detail: "CheckPrivateDir"}
}

func checkPrivateDirInRoot(_ *os.Root, clean string) error {
	return &NameError{name: new(clean), Class: ErrModeUnsupported, Detail: "CheckPrivateDirInRoot"}
}

// enforcePrivateCreate is unreachable on Windows, where every mode option is
// refused before a file is created; it sets the mode as asked.
func enforcePrivateCreate(
	f *os.File, _ string, want os.FileMode, _ bool, enforce func(*os.File, os.FileMode) (os.FileMode, error),
) (stored os.FileMode, dropped bool, err error) {
	stored, err = enforce(f, want)
	return stored, false, err
}

// The data forms refuse for the reason ensurePrivateDir does: no owner to
// prove and no mode to report.
func checkDataDir(clean string) (*Reach, error) {
	return nil, &NameError{name: new(clean), Class: ErrModeUnsupported, Detail: "CheckDataDir"}
}

func ensureDataDir(clean string) (*Reach, error) {
	return nil, &NameError{name: new(clean), Class: ErrModeUnsupported, Detail: "EnsureDataDir"}
}
