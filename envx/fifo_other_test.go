//go:build !(linux || darwin || freebsd || openbsd || netbsd || dragonfly)

package envx

// mkfifoForTest reports that this platform has no FIFO to make.
func mkfifoForTest(string) (made bool, err error) { return false, nil }
