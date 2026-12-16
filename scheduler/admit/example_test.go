package admit_test

import (
	"context"
	"fmt"

	"github.com/cplieger/go/scheduler/v3/admit"
)

// A caller reserves a job, commits what the job reads, then publishes it; a
// failed commit releases the reservation instead. It then takes the job and
// ends it with the body's error.
func ExampleQueue_Reserve() {
	q, err := admit.New(admit.Config[string]{MaxQueued: 8, Finished: 10})
	if err != nil {
		panic(err)
	}
	id, _, _, err := q.Reserve("ripgrep")
	if err != nil {
		panic(err)
	}
	// ... write the manifest entry the job installs from ...
	q.Publish(id)

	ctx, done, err := q.Take(id)
	if err != nil {
		panic(err)
	}
	done(ctx.Err()) // the body runs here, under ctx
	v, _ := q.Wait(context.Background(), id)
	fmt.Println(v.Job, v.State == admit.Done)
	// Output:
	// ripgrep true
}
