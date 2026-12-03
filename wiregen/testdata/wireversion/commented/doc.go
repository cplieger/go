// Package commented is package base with other doc comments.
package commented

// Text is any line at all.
type Text string

// Doc is the same document, described otherwise.
type Doc struct {
	// Description is the long text.
	Description string `json:"description"`
	// Summary is the short text.
	Summary string `json:"summary"`
	// Info is a remark.
	Info Text `json:"info"`
}
