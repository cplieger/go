package messages

import (
	"context"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/go/process/problem"
)

// OfProblems makes a kind of message of each problem the app can have, for
// Config.Kinds: so people hear of it, and it can go to a chat. needs is the
// permission to see problems. Give Problem to problem.Config.Changed.
func OfProblems(needs string, all ...problem.ProblemKind) []Kind {
	out := make([]Kind, len(all))
	for i, p := range all {
		out[i] = Kind{Name: ofProblems + p.Code, About: p.About, Level: Important, Needs: needs}
		if p.Grave {
			out[i].Level = Urgent
		}
	}
	return out
}

// Problem raises the message of a problem that began and takes it back when it
// is over. to is the place in the app where problems stand, such as "/problems".
func (m *Messages) Problem(to string) func(p problem.Problem, open bool) {
	return func(p problem.Problem, open bool) {
		ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		kind := ofProblems + p.Code
		err := m.cfg.DB.Update(ctx, func(tx *bolttable.Tx) error {
			if !open {
				return m.Settle(tx, kind, p.ID)
			}
			values := make(map[string]any, len(p.Values))
			for name, v := range p.Values {
				values[name] = v
			}
			return m.Raise(tx, Message{Kind: kind, Subject: p.ID, Values: values, To: to})
		})
		if err != nil {
			m.cfg.Log.Error("nobody is told of a problem", "problem", p.Code, "open", open, "err", err)
		}
	}
}
