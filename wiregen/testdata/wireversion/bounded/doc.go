// Package bounded is package base with Text bounded.
package bounded

// Text is a note line.
type Text string

// MaxBytes bounds a note line.
func (Text) MaxBytes() int { return 64 }

// Doc is a document whose field names are OpenAPI keywords.
type Doc struct {
	// Description describes the document.
	Description string `json:"description"`
	// Summary sums it up.
	Summary string `json:"summary"`
	// Info is a line about it.
	Info Text `json:"info"`
}
