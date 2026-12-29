// Package offers holds a table whose things say what can be done with them.
package offers

import (
	"net/http"
	"reflect"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

// Pull is a pull request.
type Pull struct {
	Title  string                      `json:"title"`
	Offers httpwire.Offers[PullOffers] `json:"offers,omitzero"`
}

// PullOffers is what can be done with a pull request now.
type PullOffers struct {
	// Merge puts the request into its branch.
	Merge httpwire.Offer[MergeOffer]    `offer:"pulls.merge"`
	Close httpwire.Offer[httpwire.None] `offer:"pulls.close"`
	// Fetch ends with the link it was found by.
	Fetch httpwire.Offer[FetchOffer] `offer:"pulls.fetch"`
}

// Method is a way to merge.
type Method string

// The ways to merge.
const (
	Squash Method = "squash"
	Rebase Method = "rebase"
)

// Values lists every Method.
func (Method) Values() []string { return []string{"squash", "rebase"} }

// MergeOffer is what a page needs to offer the merge.
type MergeOffer struct {
	Note    string   `json:"note,omitempty"`
	Methods []Method `json:"methods"`
	// Queue says that the branch merges through a queue.
	Queue bool `json:"queue"`
}

// FetchOffer ends at a known time.
type FetchOffer struct {
	httpwire.OfferEnds
}

// ID names a request.
type ID string

// Bytes bounds an ID.
func (ID) Bytes() (lo, hi int) { return 1, 20 }

// PullID names a request in a path.
type PullID struct {
	ID ID `json:"id"`
}

// Asked is the query of a list of requests.
type Asked struct {
	httpwire.Page
	httpwire.AskOffers
}

// Table declares a request, a list of them and the three calls they offer.
func Table() *httpwire.Table {
	catalog, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{
		"repo_archived": {Status: http.StatusConflict, Remediation: "Open the repository again."},
		"host_down":     {Status: http.StatusBadGateway, Remediation: "Try again later."},
	})
	if err != nil {
		panic(err)
	}
	public := httpwire.Access{Class: httpwire.Public}
	id := reflect.TypeFor[PullID]()
	act := func(name string) httpwire.Endpoint {
		return httpwire.Endpoint{
			Name: "pulls." + name, Method: http.MethodPost, Path: "/pulls/{id}/" + name, Summary: "Act on a request", Description: "Acts on a request.",
			Params: id, Access: public, Codes: []errcode.Code{"repo_archived", "host_down"},
		}
	}
	return &httpwire.Table{
		Prefix: "/api", Catalog: catalog,
		Areas: []httpwire.Area{{Name: "pulls", Description: "Pull requests."}},
		Endpoints: []httpwire.Endpoint{
			{Name: "pulls.get", Method: http.MethodGet, Path: "/pulls/{id}", Summary: "Read a request", Description: "Reads a request.", Params: id, Response: reflect.TypeFor[Pull](), Access: public},
			{Name: "pulls.list", Method: http.MethodGet, Path: "/pulls", Summary: "List requests", Description: "Lists the requests.", List: true, Query: reflect.TypeFor[Asked](), Response: reflect.TypeFor[httpwire.List[Pull]](), Access: public},
			act("merge"), act("close"), act("fetch"),
		},
	}
}

// Flying offers a call that no table has.
type Flying struct {
	Offers httpwire.Offers[FlyOffers] `json:"offers"`
}

type FlyOffers struct {
	Fly httpwire.Offer[httpwire.None] `offer:"pulls.fly"`
}
