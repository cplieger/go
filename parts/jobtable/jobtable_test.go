package jobtable

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/go/process/job"
)

var (
	quiet  = slog.New(slog.DiscardHandler)
	schema = bolttable.Must(bolttable.NewSchema("app"))
	ns     = bolttable.Must(schema.Namespace("app", bolttable.NamespaceOptions{ID: "app"}))
	kept   = bolttable.Must(Define(ns, "app.jobs"))
)

func open(t *testing.T, path string) *bolttable.DB {
	t.Helper()
	db, err := bolttable.Open(t.Context(), path, schema, bolttable.Options{Name: "app"})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func closeDB(t *testing.T, db *bolttable.DB) {
	t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	if err := db.Close(ctx); err != nil {
		t.Error(err)
	}
}

// run runs an app with these kinds until do returns.
func run(t *testing.T, db *bolttable.DB, kinds []job.Kind, do func(*job.Runner)) {
	t.Helper()
	r, err := job.New(t.Context(), job.Config{Store: kept.In(db), Kinds: kinds, Log: quiet, Grace: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	over := make(chan struct{})
	go func() { r.Run(ctx); close(over) }()
	do(r)
	stop()
	<-over
}

// The history survives a restart, a job the stop cut off is interrupted, and
// what a kind no longer keeps is gone from the file too.
func TestRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")
	db := open(t, path)
	var last string
	kinds := []job.Kind{
		{Name: "copy", Keep: 2, Cadence: job.Every(time.Hour), Work: func(_ context.Context, w *job.Run) error {
			w.Progress(3, 4)
			return job.Miss("one_missing", errors.New("why"))
		}},
		{Name: "scan", Work: func(ctx context.Context, _ *job.Run) error { <-ctx.Done(); return ctx.Err() }},
	}
	run(t, db, kinds, func(r *job.Runner) {
		for range 3 {
			j, _, err := r.Start(t.Context(), "copy", "", "ann", nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.Wait(t.Context(), j.ID); err != nil {
				t.Fatal(err)
			}
			last = j.ID
		}
		if _, _, err := r.Start(t.Context(), "scan", "all", "bob", nil); err != nil {
			t.Fatal(err)
		}
	})
	closeDB(t, db)
	db = open(t, path)
	defer closeDB(t, db)
	r, err := job.New(t.Context(), job.Config{Store: kept.In(db), Kinds: kinds, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	all := r.List()
	if len(all) != 3 {
		t.Fatalf("kept %d jobs, want two copies and the scan: %+v", len(all), all)
	}
	j, ok := r.Get(last)
	if !ok || j.State != job.Partly || j.Code != "one_missing" || j.Done != 3 || j.Total != 4 || j.Starter != "ann" || j.Ended.IsZero() || j.Asked.Location() != time.UTC {
		t.Errorf("the last copy came back as %+v, %v", j, ok)
	}
	for _, j := range all {
		if j.Kind == "scan" && (j.State != job.Interrupted || j.Target != "all" || j.By[0] != "bob") {
			t.Errorf("the scan came back as %+v", j)
		}
	}
	if next, ok := r.Next("copy", ""); !ok || time.Until(next) < 50*time.Minute {
		t.Errorf("the next copy is due at %v, %v; want an hour after the last", next, ok)
	}
}

// Work that stores its result and its end in one save: either both are there
// or none.
func TestPut(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "app.db"))
	defer closeDB(t, db)
	fail := true
	kinds := []job.Kind{{Name: "import", Work: func(ctx context.Context, w *job.Run) error {
		ctx, err := w.Saving(ctx)
		if err != nil {
			return err
		}
		return db.Update(ctx, func(tx *bolttable.Tx) error {
			if err := kept.Put(tx, w.End(job.Done, "")); err != nil {
				return err
			}
			if fail {
				return errors.New("the result does not fit")
			}
			return nil
		})
	}}}
	run(t, db, kinds, func(r *job.Runner) {
		for _, want := range []job.JobState{job.Failed, job.Done} {
			j, _, err := r.Start(t.Context(), "import", "", "ann", nil)
			if err != nil {
				t.Fatal(err)
			}
			if j, err = r.Wait(t.Context(), j.ID); err != nil || j.State != want {
				t.Errorf("ended %+v, %v; want %s", j, err, want)
			}
			stored, err := kept.In(db).Load(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range stored {
				if s.ID == j.ID && s.State != want {
					t.Errorf("the file says %s, want %s", s.State, want)
				}
			}
			fail = false
		}
	})
}
