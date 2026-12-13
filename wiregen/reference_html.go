package wiregen

import (
	_ "embed"
	"html/template"
	"strings"
)

//go:embed reference_html.tmpl
var referenceTemplate string

var referenceHTML = template.Must(template.New("reference").Parse(referenceTemplate))

// noStyleTagComment lets a repository that lints its HTML pass the fleet's
// html-validate no-style-tag rule, which a page with no second request
// cannot meet. html/template strips comments from template text, so the
// renderer writes it between the two halves of the page.
const noStyleTagComment = "<!-- [html-validate-disable-next no-style-tag] -->\n"

// renderHTML writes the served page. Every app string reaches it as a
// template value, so html/template escapes each by its context.
func renderHTML(p *refPage) (string, error) {
	var b strings.Builder
	if err := referenceHTML.ExecuteTemplate(&b, "head", p); err != nil {
		return "", err
	}
	b.WriteString(noStyleTagComment)
	if err := referenceHTML.ExecuteTemplate(&b, "body", p); err != nil {
		return "", err
	}
	return b.String(), nil
}
