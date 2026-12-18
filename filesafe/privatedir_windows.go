package filesafe

import (
	"os"
)

// ensurePrivateDir refuses: ownership by the effective uid and a 0700 mode
// have no Windows equivalent (access is an ACL), so no verdict could keep
// EnsurePrivateDir's guarantee. Its rooted twin refuses for the same reason.
func ensurePrivateDir(clean string, _ *cfg) (PrivateDirResult, error) {
	return PrivateDirResult{}, &NameError{name: new(clean), Class: ErrModeUnsupported, Detail: "EnsurePrivateDir"}
}

func ensurePrivateDirInRoot(_ *os.Root, clean string, _ *cfg) (PrivateDirResult, error) {
	return PrivateDirResult{}, &NameError{name: new(clean), Class: ErrModeUnsupported, Detail: "EnsurePrivateDirInRoot"}
}

// enforcePrivateTemp is unreachable on Windows, where every mode option is
// refused before a file is created; it sets the mode as asked.
func enforcePrivateTemp(f *os.File) (*Reach, error) {
	_, err := enforceMode(f, 0o600)
	return nil, err
}

// The data forms refuse for the reason ensurePrivateDir does: no owner to
// prove and no mode to report.
func checkDataDir(clean string) (*Reach, error) {
	return nil, &NameError{name: new(clean), Class: ErrModeUnsupported, Detail: "CheckDataDir"}
}

func ensureDataDir(clean string) (*Reach, error) {
	return nil, &NameError{name: new(clean), Class: ErrModeUnsupported, Detail: "EnsureDataDir"}
}

func checkDataDirInRoot(_ *os.Root, clean string) (*Reach, error) {
	return nil, &NameError{name: new(clean), Class: ErrModeUnsupported, Detail: "CheckDataDirInRoot"}
}

func ensureDataDirInRoot(_ *os.Root, clean string) (*Reach, error) {
	return nil, &NameError{name: new(clean), Class: ErrModeUnsupported, Detail: "EnsureDataDirInRoot"}
}
