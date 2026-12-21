package filesafe

// IsPackageTemp reports whether name, one directory-entry name (pass
// filepath.Base of a path), matches ".atomicfile-<digits>.tmp" with a
// non-empty run of ASCII digits. A name that only shares the prefix and
// suffix (".atomicfile-notes.tmp") does not match, and no sweep deletes it.
func IsPackageTemp(name string) bool { return isStaleTempName(name) }

// TempName returns a random base name, from crypto/rand, that IsPackageTemp
// matches, and creates nothing. Create the file exclusively and ask again on a
// collision. In a swept directory a matching regular file is eligible for
// cleanup once it reaches maxAge.
func TempName() string { return randomTempName() }
