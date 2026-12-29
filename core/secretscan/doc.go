// Package secretscan tells a caller whether one bounded string looks like a
// credential, and names the gitleaks rule that matched.
//
// [Match] judges text in memory against the content rules of gitleaks'
// config/gitleaks.toml, pinned at one release and generated into Go. The
// rules that need a file path are left out, and so are gitleaks' decoding
// passes and its inline gitleaks:allow marker, so a text cannot switch off
// its own warning. The answer is a rule id: no input bytes, measured length or
// offset.
//
// docs/matching.md holds the full contract and docs/refresh.md how the
// pinned rules move.
package secretscan

//go:generate env UPDATE_GOLDEN=1 go test -count=1 -run ^TestGolden$ .
