package filesafe

import "os"

// checkPrivateFile refuses: Windows has no owner-only mode to prove
// (ensurePrivateDir).
func checkPrivateFile(_ *os.File, name string) error {
	return &NameError{name: new(name), Class: ErrModeUnsupported, Detail: "CheckPrivateFile"}
}

// checkDataFile refuses for the reason checkPrivateFile does.
func checkDataFile(_ *os.File, name string) (*Reach, error) {
	return nil, &NameError{name: new(name), Class: ErrModeUnsupported, Detail: "CheckDataFile"}
}

func probeReach(_ *os.File, name string) (*Reach, error) {
	return nil, &NameError{name: new(name), Class: ErrModeUnsupported, Detail: "ReachOf"}
}

// stagedReach is unreachable: a write refuses WithDataMode on Windows before
// it stages anything.
func stagedReach(*os.File, bool) (*Reach, error) {
	return nil, ErrModeUnsupported
}
