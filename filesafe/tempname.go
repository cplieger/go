package filesafe

// IsPackageTemp reports whether name, one directory-entry name (pass
// filepath.Base of a path), is a temp this package creates:
// ".atomicfile-<digits>.tmp" with a non-empty all-digit middle, a prefix kept
// from the module this package grew from so the sweeps still reclaim its
// temps and alerts on the shape still fire. A file that only shares the
// prefix and suffix (".atomicfile-notes.tmp") is not one, and no sweep
// deletes it. With TempName a caller can plant or recognise such a temp
// without spelling the shape out.
func IsPackageTemp(name string) bool { return isStaleTempName(name) }

// TempName returns a fresh temp base name of the shape IsPackageTemp
// recognises, from crypto/rand: a file a caller creates under it, in a
// directory this package sweeps, is eligible for that sweep. It creates
// nothing. A name can collide with an existing file, which an O_EXCL create
// reports: ask again then, as this package's own writes do.
func TempName() string { return randomTempName() }
