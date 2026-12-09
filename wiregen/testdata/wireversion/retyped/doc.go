// Package retyped is package base with info an integer.
package retyped

// Doc is a document whose field names are OpenAPI keywords.
type Doc struct {
	// Description describes the document.
	Description string `json:"description"`
	// Summary sums it up.
	Summary string `json:"summary"`
	// Info is a count about it.
	Info int32 `json:"info"`
}
