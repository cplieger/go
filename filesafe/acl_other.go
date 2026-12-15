//go:build !linux

package filesafe

import "os"

// fileACLReach reads no list off Linux: package syscall has no extended
// attribute calls here, so the mode bits are the whole answer.
func fileACLReach(*os.File, os.FileInfo, int) (PrincipalClass, error) { return 0, nil }

// dropInheritedACL has no list to drop off Linux.
func dropInheritedACL(*os.File, bool) (bool, error) { return false, nil }

// modesEnforced has no portable filesystem query off Linux, so the mode
// bits are taken as stored.
func modesEnforced(*os.File) bool { return true }
