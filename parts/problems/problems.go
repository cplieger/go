// Package problems brings an app's open problems into its API: the call
// problems.list and the change message that says when to read it again.
package problems

import (
	"context"
	"net/http"

	"github.com/cplieger/go/api"
	"github.com/cplieger/go/process/problem"
)

// Read is the permission to see the problems. Put it into the app's own.
var Read = api.Permission{Name: "problems.read", About: "See what is wrong right now."}

// Kind is the kind of thing api.Changes tells when a problem begins or ends.
const Kind = "problems"

// ProblemList is the answer of problems.list.
type ProblemList struct {
	// What is wrong now: the grave ones first, then the oldest.
	Items []problem.Problem `json:"items"`
	Total int               `json:"total"`
	Next  *string           `json:"next"` // always null: there are never many
	// Every kind the app can have, with what it means and what helps.
	Kinds []problem.ProblemKind `json:"kinds"`
}

// New makes the app's list of open problems and the calls that belong to it.
// With changes, an open page hears of each change; cfg.Changed is called too
// if it is set.
func New(cfg problem.Config, changes *api.Changes) (*problem.List, []api.Call) {
	var shows []string
	if changes != nil {
		shows = []string{Kind}
		tell, also := changes.Kind(Kind, Read.Name), cfg.Changed
		cfg.Changed = func(p problem.Problem, open bool) {
			tell.Changed()
			if also != nil {
				also(p, open)
			}
		}
	}
	l := problem.New(cfg)
	return l, []api.Call{{
		Name: "problems.list", Method: http.MethodGet, Path: "/api/problems", Needs: Read.Name, Shows: shows,
		About: "Lists what is wrong right now, since when, and what helps. An empty list means that the app knows of nothing.",
		Handle: api.Do(func(context.Context, struct{}) (ProblemList, error) {
			open := l.Open()
			return ProblemList{Items: open, Total: len(open), Kinds: l.Kinds()}, nil
		}),
	}}
}
