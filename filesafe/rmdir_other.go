//go:build !linux

package filesafe

import "os"

// removeDirAt removes base inside parent. With no directory-only removal
// relative to a handle here, it is os.Root's Remove, which would also unlink
// a file that replaced the directory after removeCreatedDir's compare; only
// a writer of that same parent can put one there, and it can remove it too.
func removeDirAt(parent *os.Root, base string) error { return parent.Remove(base) }
