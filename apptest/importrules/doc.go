// Package importrules checks a module's import rules from its own tests:
// which packages may import a package ([OnlyFrom], [NotFrom]), what a
// package may import ([OnlyImports]) and what a package may never reach
// through its dependencies ([NeverReach]). [Check] reads `go list -deps`
// for each build and the imports of every source file, so the direct-import
// rules also check a file behind a build tag or for another GOOS.
package importrules
