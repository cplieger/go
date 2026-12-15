//go:build !linux

package filesafe

import "os"

// fileACLReach reads no list off Linux: package syscall has no extended
// attribute calls here, so the mode bits are the whole answer.
func fileACLReach(*os.File, os.FileInfo, int) (PrincipalClass, error) { return 0, nil }
