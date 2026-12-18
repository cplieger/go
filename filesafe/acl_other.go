//go:build !linux

package filesafe

import "os"

// readsLists is false off Linux: package syscall has no extended-attribute
// calls here.
const readsLists = false

// fileACLReach reads no list off Linux (readsLists).
func fileACLReach(*os.File, os.FileInfo, int) (PrincipalClass, bool, error) { return 0, false, nil }

// dropInheritedACL has no list to drop off Linux.
func dropInheritedACL(*os.File, bool) (bool, error) { return false, nil }

// modesEnforced has no portable filesystem query off Linux, so the mode
// bits are taken as stored.
func modesEnforced(*os.File) bool { return true }
