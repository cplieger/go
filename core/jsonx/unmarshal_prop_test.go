package jsonx_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/core/jsonx"
	"pgregory.net/rapid"
)

// jsonDoc is a generated document whose element count and nesting depth are
// known BY CONSTRUCTION, from RFC 8259's grammar, so the property's oracle
// never reads the package under test.
type jsonDoc struct {
	text     string
	elements int
	depth    int
}

// TestPropUnmarshalAcceptsExactlyWithinTheBounds is the every-PR property
// behind the element and depth bounds: a document is accepted if and only if
// the count and depth the generator built into it are within the caller's
// limits. It also takes the pivot on each document, which random limits only
// sometimes land on.
func TestPropUnmarshalAcceptsExactlyWithinTheBounds(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		seq := 0
		doc := drawDoc(rt, &seq, 4)
		lim := jsonx.Limits{
			MaxBytes:    1 << 20,
			MaxElements: rapid.IntRange(1, 48).Draw(rt, "maxElements"),
			MaxDepth:    rapid.IntRange(1, 8).Draw(rt, "maxDepth"),
		}

		err := jsonx.Unmarshal([]byte(doc.text), new(any), lim)
		want := doc.elements <= lim.MaxElements && doc.depth <= lim.MaxDepth
		if (err == nil) != want {
			rt.Fatalf("Unmarshal(%s) = %v under %+v, want accepted = %v for %d elements at depth %d",
				doc.text, err, lim, want, doc.elements, doc.depth)
		}

		if doc.elements >= 1 {
			pivotElements(rt, doc)
		}
		if doc.depth >= 1 {
			pivotDepth(rt, doc)
		}
	})
}

// pivotElements asserts the element bound fires at exactly one below the
// generated count and not at the count itself.
func pivotElements(rt *rapid.T, doc jsonDoc) {
	lim := jsonx.Limits{MaxBytes: 1 << 20, MaxElements: doc.elements, MaxDepth: 64}
	if err := jsonx.Unmarshal([]byte(doc.text), new(any), lim); err != nil {
		rt.Fatalf("Unmarshal(%s) at MaxElements %d = %v, want nil", doc.text, doc.elements, err)
	}
	if doc.elements == 1 {
		return
	}
	lim.MaxElements = doc.elements - 1
	if err := jsonx.Unmarshal([]byte(doc.text), new(any), lim); err == nil {
		rt.Fatalf("Unmarshal(%s) at MaxElements %d = nil, want the element bound", doc.text, doc.elements-1)
	}
}

// pivotDepth asserts the depth bound fires at exactly one below the generated
// depth and not at the depth itself.
func pivotDepth(rt *rapid.T, doc jsonDoc) {
	lim := jsonx.Limits{MaxBytes: 1 << 20, MaxElements: 1 << 16, MaxDepth: doc.depth}
	if err := jsonx.Unmarshal([]byte(doc.text), new(any), lim); err != nil {
		rt.Fatalf("Unmarshal(%s) at MaxDepth %d = %v, want nil", doc.text, doc.depth, err)
	}
	if doc.depth == 1 {
		return
	}
	lim.MaxDepth = doc.depth - 1
	if err := jsonx.Unmarshal([]byte(doc.text), new(any), lim); err == nil {
		rt.Fatalf("Unmarshal(%s) at MaxDepth %d = nil, want the depth bound", doc.text, doc.depth-1)
	}
}

// drawDoc draws one JSON value, accumulating its element count and depth from
// the grammar: every array element and every object member is one element, and
// a container is one level deeper than its deepest child. Object keys are
// distinct within their object, so no document triggers the duplicate rule.
func drawDoc(rt *rapid.T, seq *int, budget int) jsonDoc {
	*seq++
	label := strconv.Itoa(*seq)
	kinds := []string{"1", `"s"`, "true", "false", "null"}
	if budget > 0 {
		kinds = append(kinds, "[", "{")
	}
	open := rapid.SampledFrom(kinds).Draw(rt, "kind"+label)
	if open != "[" && open != "{" {
		return jsonDoc{text: open}
	}

	n := rapid.IntRange(0, 3).Draw(rt, "len"+label)
	doc := jsonDoc{depth: 1}
	parts := make([]string, 0, n)
	for i := range n {
		child := drawDoc(rt, seq, budget-1)
		doc.elements += child.elements + 1
		doc.depth = max(doc.depth, child.depth+1)
		if open == "{" {
			parts = append(parts, `"k`+strconv.Itoa(i)+`":`+child.text)
		} else {
			parts = append(parts, child.text)
		}
	}
	if open == "{" {
		doc.text = "{" + strings.Join(parts, ",") + "}"
	} else {
		doc.text = "[" + strings.Join(parts, ",") + "]"
	}
	return doc
}
