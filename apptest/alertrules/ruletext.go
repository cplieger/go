package alertrules

import (
	"slices"
	"text/template/parse"
)

// textHead declares what Prometheus and Loki put before each text of a rule.
const textHead = `{{$labels := .Labels}}{{$externalLabels := .ExternalLabels}}{{$externalURL := .ExternalURL}}{{$value := .Value}}`

// labelsRead are the labels of its result that the texts of a rule read, its
// labels' and its annotations', as $labels.name or index $labels "name", in
// name order.
func labelsRead(r *Rule) ([]string, error) {
	var out []string
	for _, texts := range []map[string]string{r.Labels, r.Annotations} {
		for _, text := range texts {
			t := parse.New("text")
			t.Mode = parse.SkipFuncCheck
			trees := map[string]*parse.Tree{}
			if _, err := t.Parse(textHead+text, "", "", trees); err != nil {
				return nil, err
			}
			for _, tree := range trees {
				out = append(out, resultLabelsIn(tree.Root)...)
			}
		}
	}
	return once(out), nil
}

// resultLabelsIn are the labels that n and the nodes below it read. One that an
// if or a with asks for is left out in both its branches: the text is whole
// without that label, such as one that only some scrapes add.
func resultLabelsIn(n parse.Node) []string {
	switch x := n.(type) {
	case *parse.VariableNode:
		if len(x.Ident) > 1 && x.Ident[0] == "$labels" {
			return x.Ident[1:2]
		}
	case *parse.CommandNode:
		if len(x.Args) == 3 && x.Args[0].String() == "index" && x.Args[1].String() == "$labels" {
			if s, ok := x.Args[2].(*parse.StringNode); ok {
				return []string{s.Text}
			}
		}
	case *parse.IfNode:
		return guarded(&x.BranchNode)
	case *parse.WithNode:
		return guarded(&x.BranchNode)
	}
	var out []string
	for _, c := range children(n) {
		out = append(out, resultLabelsIn(c)...)
	}
	return out
}

func guarded(b *parse.BranchNode) []string {
	asked, out := resultLabelsIn(b.Pipe), resultLabelsIn(b.List)
	if b.ElseList != nil {
		out = append(out, resultLabelsIn(b.ElseList)...)
	}
	return missing(out, func(l string) bool { return slices.Contains(asked, l) })
}
