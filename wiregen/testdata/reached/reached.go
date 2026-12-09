// Package reached provides types a row reaches through its fields, which no
// test lists in Types.
package reached

import "github.com/cplieger/go/wiregen/v3/testdata/reached/other"

// Report is a row's response.
type Report struct {
	Summary Summary `json:"summary"`
}

// Summary sits one level below Report.
type Summary struct {
	Totals Totals `json:"totals"`
	Peers  Peers  `json:"peers"`
}

// Totals sits two levels below Report.
type Totals struct {
	Count int32 `json:"count"`
}

// Peers is a named map two levels below Report.
type Peers map[string]Totals

// Thing shares its name with other.Thing.
type Thing struct {
	Name string `json:"name"`
}

// Clashing reaches two types named Thing.
type Clashing struct {
	Mine   Thing       `json:"mine"`
	Theirs other.Thing `json:"theirs"`
}
