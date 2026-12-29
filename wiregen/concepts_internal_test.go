package wiregen

import (
	"strings"
	"testing"

	"github.com/cplieger/go/core/textsafe"
)

// wiregen's own concepts are subset Markdown, so no tag carries a concept
// file Generate would refuse.
func TestConceptFiles(t *testing.T) {
	if len(wiregenConcepts) != 1 || wiregenConcepts[0].id != "client-answers" {
		t.Fatalf("wiregen's concepts = %v, want client-answers", wiregenConcepts)
	}
	for _, c := range wiregenConcepts {
		t.Run(c.id, func(t *testing.T) {
			if c.title == "" || len(c.title) > 80 || strings.ContainsFunc(c.title, textsafe.IsUnsafeSingleLine) {
				t.Errorf("title %q is not one line of at most 80 bytes", c.title)
			}
			if _, err := parseMarkdown("concept "+c.id, mdConceptBody, c.body); err != nil {
				t.Error(err)
			}
		})
	}
}
