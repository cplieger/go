// Package bounded is package base with Text bounded.
package bounded

// Text is a note line.
type Text string

// Bytes bounds a note line.
func (Text) Bytes() (lo, hi int) { return 0, 64 }

// Doc is a document whose field names are OpenAPI keywords.
type Doc struct {
	// Description describes the document.
	Description string `json:"description"`
	// Summary sums it up.
	Summary string `json:"summary"`
	// Info is a line about it.
	Info Text `json:"info"`
}
