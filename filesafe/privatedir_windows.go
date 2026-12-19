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

func ensurePrivateDirInRoot(_ *os.Root, _, clean string, _ *cfg) (PrivateDirResult, error) {
	return PrivateDirResult{}, &NameError{name: new(clean), Class: ErrModeUnsupported, Detail: "EnsurePrivateDirInRoot"}
}

// enforcePrivateTemp is unreachable: a write refuses WithMode on Windows
// before it stages anything.
func enforcePrivateTemp(*os.File, string) (*Reach, error) {
	return nil, ErrModeUnsupported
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
