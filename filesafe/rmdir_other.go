//go:build !linux

package filesafe

import "os"

// removeHold is what mkdirLevel removes a level it made through: the parent's
// root itself. With no directory-only removal relative to a handle in package
// syscall here, removeDir is os.Root's Remove, which also unlinks a file that
// replaced the directory after removeCreated's compare; only a writer of that
// same parent can put one there, and it can remove it too.
type removeHold struct{}

func holdForRemove(*os.Root) (removeHold, error) { return removeHold{}, nil }

func (removeHold) close() {}

func (removeHold) removeDir(parent *os.Root, base string) error { return parent.Remove(base) }
