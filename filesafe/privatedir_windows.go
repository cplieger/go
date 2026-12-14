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
