package wiregen

import _ "embed"

//go:embed docs/concepts/client-answers.md
var clientAnswers string

// concept is a shared concept wiregen itself describes, which every
// document written from a table carries after httpwire's.
type concept struct {
	id, title, body string
}

var wiregenConcepts = []concept{
	{id: "client-answers", title: "How the TypeScript client reads an answer", body: clientAnswers},
}
