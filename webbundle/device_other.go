//go:build !unix

package webbundle

import "io/fs"

// sameDevice reports true: the platform's file info carries no device, so
// a mount point under Out goes undetected.
func sameDevice(_, _ fs.FileInfo) bool { return true }
