package admit_test

import (
	"context"
	"fmt"

	"github.com/cplieger/go/scheduler/v3/admit"
)

// A caller reserves a job, commits what the job reads, then publishes it; a
// failed commit releases the reservation instead. It then takes the job, runs
// its body under the job's context and ends it with the body's error.
func ExampleQueue_Reserve() {
	q, err := admit.New(admit.Config[string]{MaxQueued: 8, Finished: 10})
	if err != nil {
		panic(err)
	}
	commit := func(string) error { return nil } // write the manifest entry the job installs from
	install := func(ctx context.Context, _ string) error { return ctx.Err() }

	id, _, _, err := q.Reserve("ripgrep")
	if err != nil {
		panic(err)
	}
	if err := commit("ripgrep"); err != nil {
		q.Release(id)
		return
	}
	q.Publish(id)

	ctx, done, err := q.Take(id)
	if err != nil {
		panic(err)
	}
	done(install(ctx, "ripgrep"))
	v, err := q.Wait(context.Background(), id)
	if err != nil {
		panic(err)
	}
	fmt.Println(v.Job, v.State == admit.Done)
	// Output:
	// ripgrep true
}
