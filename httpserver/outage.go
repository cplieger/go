package httpserver

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/cplieger/go/textsafe"
)

// OutageConfig configures OutagePage.
type OutageConfig struct {
	Assets    fs.FS          // the bundle; its style entry styles the page when built
	Errors    ErrorResponder // answers under APIPrefix and for a refused method; nil is WriteError
	Style     string         // the style entry's logical name ("app.css"); "" is unstyled
	Title     string         // required: constant public text, "seadex-scout cannot start"
	App       string         // required: the product's public name, written into the class sentences
	APIPrefix string         // required: the API's path prefix ("/api"); the page answers nothing at or under it
	Notice    string         // constant public text drawn under the files; "" draws none
	Files     []OutageFile   // each file that cannot open
	Restart   bool           // the closing line offers a container restart beside the recovery steps
}

// OutageFile is one file that cannot open. The page writes Setting and the
// class's sentence; the file's path and the steps that recover it belong in
// the server log.
type OutageFile struct {
	Setting string      // required: the setting that names the file ("ACCOUNTS_PATH"): an upper-case letter, then upper-case letters, digits or _, 1 to 128 bytes
	Class   OutageClass // why it cannot open
}

// OutageClass is why a file cannot open, from a closed set: OutagePage
// refuses any value but the seven constants.
type OutageClass string

// The outage classes, each with the one sentence the page writes for it.
const (
	OutageDamaged        OutageClass = "damaged"         // "The file is damaged."
	OutageFormat         OutageClass = "format"          // "The file was written by another version of <app>, or is not <app>'s file."
	OutageNewer          OutageClass = "newer"           // "The file was written by a newer version of <app>."
	OutageUnreadable     OutageClass = "unreadable"      // "The file cannot be read."
	OutageKey            OutageClass = "key"             // "The key file is missing or does not match this accounts file."
	OutageUnwritable     OutageClass = "unwritable"      // "The file cannot be written. Free space on its disk."
	OutageUpgradeBlocked OutageClass = "upgrade_blocked" // "The file needs an upgrade step or a fix that this version of <app> cannot apply."
)

// outageSentence is each class's sentence, OutageConfig.App written in place
// of <app>.
var outageSentence = map[OutageClass]string{
	OutageDamaged:        "The file is damaged.",
	OutageFormat:         "The file was written by another version of <app>, or is not <app>'s file.",
	OutageNewer:          "The file was written by a newer version of <app>.",
	OutageUnreadable:     "The file cannot be read.",
	OutageKey:            "The key file is missing or does not match this accounts file.",
	OutageUnwritable:     "The file cannot be written. Free space on its disk.",
	OutageUpgradeBlocked: "The file needs an upgrade step or a fix that this version of <app> cannot apply.",
}

const (
	outageReload  = "The steps that recover the files are in the server log. Reload this page once they are done."
	outageRestart = "The steps that recover the files are in the server log. Follow them or restart the container, then reload this page."
	// maxOutageLine bounds the Notice line the page draws, in bytes.
	maxOutageLine = 512
	// maxOutageSetting bounds a file's Setting, in bytes.
	maxOutageSetting = 128
)

var outageTemplate = template.Must(template.New("outage").Parse(`<!doctype html>
<html class="cp" lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title>
{{- with .Style}}
<link rel="stylesheet" href="{{.}}">
{{- end}}
</head>
<body>
<main class="cp-gate">
<section class="cp-panel cp-stack">
<h1>{{.Title}}</h1>
{{- range .Files}}
<p><code class="cp-mono">{{.Setting}}</code><br>{{.Sentence}}</p>
{{- end}}
{{- with .Notice}}
<p>{{.}}</p>
{{- end}}
<p>{{.Closing}}</p>
</section>
</main>
</body>
</html>
`))

type outageFileView struct{ Setting, Sentence string }

type outageView struct {
	Title, Style, Notice, Closing string
	Files                         []outageFileView
}

// OutagePage serves the static page an app shows while a file it needs cannot
// open: every GET or HEAD outside APIPrefix answers 503, no-store, under
// SPAPolicy's default policy, with the title, each file's Setting and class
// sentence, the Notice, and a closing line that points to the server log. The
// page goes to any browser, so it names no path and no command. A listed asset
// or stable entry answers as SPA serves it; other refusals go through Errors.
// A refusal of a file or of Style names it by position or field, never by value.
func OutagePage(c OutageConfig) (http.Handler, error) { //nolint:gocritic // hugeParam: read once at construction, and a value keeps the caller's config unshared
	if strings.TrimSpace(c.Title) == "" || strings.TrimSpace(c.App) == "" {
		return nil, errors.New("httpserver: an outage page needs a Title and an App")
	}
	if err := checkAPIPrefix(c.APIPrefix); err != nil {
		return nil, err
	}
	v, err := newOutageView(c)
	if err != nil {
		return nil, err
	}
	policy, err := SPAPolicy(nil)
	if err != nil {
		return nil, err
	}
	p := &outagePage{policy: policy, apiPrefix: c.APIPrefix, errs: c.Errors}
	if p.errs == nil {
		p.errs = WriteError
	}
	b, built, err := ReadBundle(c.Assets)
	if err != nil {
		return nil, err
	}
	if built {
		if p.assets, err = bundleAssets(c.Assets, b, policy); err != nil {
			return nil, err
		}
		if v.Style, err = outageStyle(b, c.Style); err != nil {
			return nil, err
		}
	}
	var page bytes.Buffer
	if err = outageTemplate.Execute(&page, v); err != nil {
		return nil, fmt.Errorf("httpserver: render the outage page: %w", err)
	}
	p.page = page.Bytes()
	return p, nil
}

// newOutageView is the page's text for c.
func newOutageView(c OutageConfig) (outageView, error) { //nolint:gocritic // hugeParam: OutagePage's config, read once
	v := outageView{Title: c.Title, Notice: outageLine(c.Notice), Closing: outageReload}
	if c.Restart {
		v.Closing = outageRestart
	}
	for i, f := range c.Files {
		if !settingName(f.Setting) {
			return outageView{}, fmt.Errorf("httpserver: outage file %d needs a Setting such as ACCOUNTS_PATH: an upper-case letter, then upper-case letters, digits or _, 1 to 128 bytes", i+1)
		}
		sentence, ok := outageSentence[f.Class]
		if !ok {
			return outageView{}, fmt.Errorf("httpserver: outage file %d has no outage class; want damaged, format, newer, unreadable, key, unwritable or upgrade_blocked", i+1)
		}
		v.Files = append(v.Files, outageFileView{Setting: f.Setting, Sentence: strings.ReplaceAll(sentence, "<app>", c.App)})
	}
	return v, nil
}

// settingName reports whether s is a setting name: an upper-case ASCII letter,
// then upper-case letters, digits or _, at most maxOutageSetting bytes.
func settingName(s string) bool {
	if s == "" || len(s) > maxOutageSetting || s[0] < 'A' || s[0] > 'Z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if b := s[i]; (b < 'A' || b > 'Z') && (b < '0' || b > '9') && b != '_' {
			return false
		}
	}
	return true
}

// outageLine is s as the page draws it: one line through textsafe, cut at
// maxOutageLine bytes, and "" when nothing but spaces is left.
func outageLine(s string) string {
	clean := textsafe.SanitizeSingleLineBounded(s, maxOutageLine)
	if strings.TrimSpace(clean) == "" {
		return ""
	}
	return clean
}

// outageStyle is the path the page links for the style entry named style
// ("app.css" is the entry "app" of kind style), or "" when style is empty.
func outageStyle(b Bundle, style string) (string, error) {
	if style == "" {
		return "", nil
	}
	if name, ok := strings.CutSuffix(style, ".css"); ok {
		for _, e := range b.Entries {
			if e.Kind == BundleStyle && e.Name == name {
				return "/" + e.Path, nil
			}
		}
	}
	return "", fmt.Errorf("httpserver: OutageConfig.Style names no style entry %s builds", BundlePath)
}

type outagePage struct {
	errs      ErrorResponder
	assets    map[string]*spaFile // by tree path, as SPA serves them
	policy    string
	apiPrefix string
	page      []byte
}

func (p *outagePage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", p.policy)
	if underPrefix(r.URL.Path, p.apiPrefix) || underPrefix(path.Clean(r.URL.Path), p.apiPrefix) {
		refuse(p.errs, w, r, http.StatusNotFound, "not_found", "not found")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		refuse(p.errs, w, r, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if f := p.assets[strings.TrimPrefix(r.URL.Path, "/")]; f != nil {
		f.serve(w, r, http.StatusOK, p.errs)
		return
	}
	h.Set("Content-Type", contentTypes[htmlExt])
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Length", strconv.Itoa(len(p.page)))
	w.WriteHeader(http.StatusServiceUnavailable)
	writeBody(w, r, p.page)
}
