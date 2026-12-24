// Package jobtable keeps an app's background jobs in its bolttable store, so
// that their history and their schedule survive a restart:
//
//	var kept = bolttable.Must(jobtable.Define(ns, "subflux.jobs")) // beside the app's own tables
//	...
//	runner, calls, err := jobs.New(ctx, job.Config{Store: kept.In(db), Kinds: kinds}, changes)
package jobtable

import (
	"context"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/go/process/job"
)

// Table is the table with the jobs.
type Table struct {
	rows *bolttable.Table[string, job.Job]
}

// Define adds the table to an app's namespace. id is its lasting name in the
// file: the namespace's own and ".jobs".
func Define(ns *bolttable.Namespace, id string) (*Table, error) {
	rows, err := bolttable.DefineTable(ns, "jobs", bolttable.StringKey{}, bolttable.JSON[job.Job](bolttable.JSONOptions{}), bolttable.TableOptions{ID: id})
	if err != nil {
		return nil, err
	}
	return &Table{rows}, nil
}

// In is the store of a job.Runner in db.
func (t *Table) In(db *bolttable.DB) job.Store { return store{t, db} }

// Put saves a job inside a save of the app, for work that stores its result
// and its own end in one: nothing can come between the two.
//
//	err = db.Update(ctx, func(tx *bolttable.Tx) error {
//		...
//		return kept.Put(tx, run.End(job.Done, ""))
//	})
func (t *Table) Put(tx *bolttable.Tx, j job.Job) error { return t.rows.Put(tx, j.ID, &j) }

type store struct {
	t  *Table
	db *bolttable.DB
}

func (s store) Load(ctx context.Context) (all []job.Job, err error) {
	err = s.db.View(ctx, func(tx *bolttable.ReadTx) error {
		return s.t.rows.Scan(tx, bolttable.Range{}, func(_ string, j *job.Job) (bool, error) {
			all = append(all, *j)
			return true, nil
		})
	})
	return all, err
}

func (s store) Save(ctx context.Context, j job.Job, drop []string) error {
	return s.db.Update(ctx, func(tx *bolttable.Tx) error {
		for _, id := range drop {
			if _, err := s.t.rows.Delete(tx, id); err != nil {
				return err
			}
		}
		return s.t.Put(tx, j)
	})
}
