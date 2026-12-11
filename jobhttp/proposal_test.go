package jobhttp_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/jobhttp"
	"github.com/cplieger/go/scheduler/v3"
)

func TestProposalAnswersHeldOrUnknown(t *testing.T) {
	proposed := make(chan scheduler.ProposalID, 1)
	ex, err := scheduler.NewExecutor(scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{{
		Kind: "plan", Proposes: true,
		Run: func(_ context.Context, run *scheduler.Run[payload]) scheduler.End {
			id, err := run.Propose("the plan")
			if err != nil {
				return scheduler.End{Result: scheduler.ResultFailed}
			}
			proposed <- id
			return scheduler.End{Result: scheduler.ResultOK}
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = ex.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	if _, err := ex.Start(ctx, scheduler.Job[payload]{Kind: "plan", Scope: "x", Trigger: scheduler.TriggerAPI, Owner: "s:alice"}); err != nil {
		t.Fatal(err)
	}
	var id scheduler.ProposalID
	select {
	case id = <-proposed:
	case <-time.After(5 * time.Second):
		t.Fatal("the plan job proposed nothing in 5s")
	}

	if v, err := jobhttp.Proposal(ex, "s:alice", id); err != nil || v != "the plan" {
		t.Errorf("Proposal(the owner's id) = %v, %v, want the held plan", v, err)
	}
	for _, c := range []struct {
		owner string
		id    scheduler.ProposalID
	}{{"s:bob", id}, {"s:alice", "nope"}} {
		_, err := jobhttp.Proposal(ex, c.owner, c.id)
		if he, ok := errors.AsType[*httpwire.Error](err); !ok || he.Code != "proposal_unknown" {
			t.Errorf("Proposal(%s, %s) = %v, want proposal_unknown", c.owner, c.id, err)
		}
	}
}
