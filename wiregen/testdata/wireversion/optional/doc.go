// Package optional is package base with info optional.
package optional

// Text is a note line.
type Text string

// Doc is a document whose field names are OpenAPI keywords.
type Doc struct {
	// Description describes the document.
	Description string `json:"description"`
	// Summary sums it up.
	Summary string `json:"summary"`
	// Info is a line about it.
	Info Text `json:"info,omitempty"`
}
