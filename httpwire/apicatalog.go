package httpwire

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// APICatalogPath is the API catalog row's path (RFC 9727 section 2),
// outside the table's Prefix.
const APICatalogPath = wellKnownRoot + "api-catalog"

const (
	mediaLinkset   = "application/linkset+json"
	catalogProfile = `; profile="https://www.rfc-editor.org/info/rfc9727"`
)

// APICatalogEndpoint is the row serving the API catalog: a Public Raw GET
// named name at APICatalogPath, answering application/linkset+json. Bind it
// with APICatalogBinding.
func APICatalogEndpoint(name string) Endpoint {
	return Endpoint{
		Name: name, Method: http.MethodGet, Path: APICatalogPath,
		Summary:     "Read the API catalog",
		Description: "Answers the RFC 9727 API catalog, which links this API's document and reference.",
		Kind:        Raw, ContentTypes: []string{mediaLinkset}, Access: Access{Class: Public},
	}
}

// APICatalogBinding binds the row named name, an APICatalogEndpoint, to a
// handler New builds: it answers RFC 9727's linkset naming the rows bound
// with DocumentBinding and ReferenceBinding, by path-absolute references
// from the table's Prefix, never from the request's Host. New refuses it on
// a table bound with neither.
func APICatalogBinding(name string) Binding {
	return Binding{name: name, kind: bindRaw, catalog: true}
}

func apiCatalogProblem(ep *Endpoint) string {
	if ep.Kind == Raw && ep.Method == http.MethodGet && ep.Path == APICatalogPath && !ep.Conditional && ep.Status == http.StatusOK &&
		len(ep.Successes) == 0 && len(ep.ContentTypes) == 1 && mediaOf(ep.ContentTypes[0]) == mediaLinkset {
		return ""
	}
	return fmt.Sprintf("row %q is bound with APICatalogBinding, which serves only a Raw GET row at %s answering %s at 200 alone, not Conditional, as APICatalogEndpoint writes it", ep.Name, APICatalogPath, mediaLinkset)
}

type catalogLink struct {
	Href string `json:"href"`
	Type string `json:"type"`
}

// catalogContext is one RFC 9264 section 4.2 link context object.
type catalogContext struct {
	Anchor string        `json:"anchor"`
	Desc   []catalogLink `json:"service-desc,omitempty"`
	Doc    []catalogLink `json:"service-doc,omitempty"`
}

// descriptions answers the Link field line naming the rows bound with
// DocumentBinding and ReferenceBinding (RFC 8288 section 3, RFC 8631), and
// builds each APICatalogBinding's handler over the same rows.
func (c *newChecker) descriptions(bound map[string]*Binding) string {
	var desc, doc []catalogLink
	var catalogs []string
	for i := range c.t.Endpoints {
		ep := &c.t.Endpoints[i]
		switch b := bound[ep.Name]; {
		case b == nil:
		case b.document:
			desc = append(desc, catalogLink{Href: c.t.Path(ep), Type: mediaJSON})
		case b.reference:
			doc = append(doc, catalogLink{Href: c.t.Path(ep), Type: mediaHTML})
		case b.catalog:
			catalogs = append(catalogs, ep.Name)
		}
	}
	links := make([]string, 0, len(desc)+len(doc))
	for _, l := range desc {
		links = append(links, "<"+l.Href+`>; rel="service-desc"; type="`+l.Type+`"`)
	}
	for _, l := range doc {
		links = append(links, "<"+l.Href+`>; rel="service-doc"; type="`+l.Type+`"`)
	}
	for _, name := range catalogs {
		if len(links) == 0 {
			c.fail("row %q is bound with APICatalogBinding, which needs a row bound with DocumentBinding or ReferenceBinding", name)
			continue
		}
		body, _ := json.Marshal(struct {
			Linkset []catalogContext `json:"linkset"`
		}{[]catalogContext{{Anchor: c.t.Prefix + "/", Desc: desc, Doc: doc}}})
		bound[name].produce = serve(catalogHandler(body))
	}
	return strings.Join(links, ", ")
}

// catalogHandler answers body, and on HEAD the api-catalog Link RFC 9727
// section 2 requires.
func catalogHandler(body []byte) http.Handler {
	size := strconv.Itoa(len(body))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		own(h, "Content-Type", "Content-Length", "X-Content-Type-Options")
		h.Set("Content-Type", mediaLinkset+catalogProfile)
		h.Set("Content-Length", size)
		h.Set("X-Content-Type-Options", "nosniff")
		if r.Method == http.MethodHead {
			h.Add("Link", "<"+APICatalogPath+`>; rel="api-catalog"`)
		}
		_, _ = w.Write(body)
	})
}
