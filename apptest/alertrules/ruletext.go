package alertrules

import "text/template/parse"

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

// resultLabelsIn are the labels that n and the nodes below it read.
func resultLabelsIn(n parse.Node) []string {
	var out []string
	switch x := n.(type) {
	case *parse.VariableNode:
		if len(x.Ident) > 1 && x.Ident[0] == "$labels" {
			out = append(out, x.Ident[1])
		}
	case *parse.CommandNode:
		if len(x.Args) == 3 && x.Args[0].String() == "index" && x.Args[1].String() == "$labels" {
			if s, ok := x.Args[2].(*parse.StringNode); ok {
				out = append(out, s.Text)
			}
		}
	}
	for _, c := range children(n) {
		out = append(out, resultLabelsIn(c)...)
	}
	return out
}
