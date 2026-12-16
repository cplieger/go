//go:build !windows

package filesafe

import "os"

// checkPrivateFile is CheckPrivateFile after the nil check.
func checkPrivateFile(f *os.File, name string) error {
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return notRegular(name, fi.Mode())
	}
	if err := ownerErr(fi, name); err != nil {
		return err
	}
	return privateAccessErr(f, fi, name, privateFileTooOpen)
}
