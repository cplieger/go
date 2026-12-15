package filesafe

import "os"

// checkPrivateFile refuses: Windows has no owner-only mode to prove
// (ensurePrivateDir).
func checkPrivateFile(_ *os.File, name string) error {
	return &NameError{name: new(name), Class: ErrModeUnsupported, Detail: "CheckPrivateFile"}
}
