package filesafe

import "os"

// checkDataFile refuses: Windows has no owner or mode to prove
// (ensurePrivateDir).
func checkDataFile(_ *os.File, name string) (*Reach, error) {
	return nil, &NameError{name: new(name), Class: ErrModeUnsupported, Detail: "CheckDataFile"}
}

func probeReach(_ *os.File, name string) (*Reach, error) {
	return nil, &NameError{name: new(name), Class: ErrModeUnsupported, Detail: "ReachOf"}
}

// stagedReach is unreachable: a write refuses WithMode and WithDataMode on
// Windows before it stages anything.
func stagedReach(*os.File, bool) (*Reach, error) {
	return nil, ErrModeUnsupported
}
