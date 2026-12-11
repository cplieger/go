package jobhttp

import (
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

// Proposal answers owner's held proposal id for an app's row that applies
// one, or the proposal_unknown refusal for an id owner holds no proposal of:
// another owner's, an expired one or one never held. owner is the request's
// httpwire.PrincipalOf credential, the Owner BindStart gave the proposing job.
func Proposal[P any](e *scheduler.Executor[P], owner string, id scheduler.ProposalID) (any, error) {
	if v, ok := e.Proposal(owner, id); ok {
		return v, nil
	}
	return nil, &httpwire.Error{Code: codeUnknownProposal, Message: "no proposal of this id is held for this credential"}
}
