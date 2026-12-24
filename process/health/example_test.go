package health_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"time"

	"github.com/cplieger/go/process/health"
	"github.com/cplieger/go/process/health/probe"
)

// A service that always listens serves its Status on /healthz, and its health
// subcommand asks that endpoint at the URL LocalURL derives from the listen
// address. The failure line goes to io.Discard because it names the test
// server's random port.
func Example() {
	st := health.NewStatus()
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", health.CheckHandler(
		health.Check{Signal: st, Reason: "the service is starting or shutting down"},
	))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	u, _ := probe.LocalURL(srv.Listener.Addr().String(), "/healthz")
	fmt.Println(probe.Check(io.Discard, time.Second, u))
	st.Set(true)
	fmt.Println(probe.Check(io.Discard, time.Second, u))
	// Output:
	// 1
	// 0
}

// A service that opens no port mirrors its verdict to a marker file, which
// its health subcommand reads with RunProbe.
func Example_withMarker() {
	dir, _ := os.MkdirTemp("", "health-example-*")
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "myservice.healthy")

	st := health.NewStatus(health.WithMarker(path))
	st.Set(true)
	_, err := os.Stat(path)
	fmt.Println(err == nil)

	st.Set(false)
	_, err = os.Stat(path)
	fmt.Println(err == nil)
	// Output:
	// true
	// false
}

// Work that finishes after shutdown begins cannot report the service healthy.
func ExampleStatus_BeginDrain() {
	st := health.NewStatus()
	st.Set(true)
	st.BeginDrain()
	st.Set(true)
	fmt.Println(st.Healthy())
	// Output: false
}

// Fresh beside the Status names a work loop that stopped refreshing a healthy
// verdict, with its own reason.
func ExampleStatus_Fresh() {
	st := health.NewStatus()
	h := health.CheckHandler(
		health.Check{Signal: st, Reason: "the service is starting or shutting down"},
		health.Check{Signal: st.Fresh(time.Millisecond), Reason: "the work loop has stopped"},
	)
	st.Set(true)
	time.Sleep(2 * time.Millisecond)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	fmt.Print(rec.Code, " ", rec.Body.String())
	// Output: 503 {"status":"unhealthy","reasons":["the work loop has stopped"]}
}

// A service with several event-driven loops registers each with Loops, which
// owns the Status: it sets it healthy only while every loop beats within its
// lease, and /healthz names the loop that stopped. Here the import loop never
// beats.
func ExampleLoops() {
	st := health.NewStatus()
	loops, _ := health.NewLoops(st, health.LoopsOptions{Tick: time.Millisecond})
	syncLoop, _ := loops.Add("sync", health.Lease{Interval: time.Millisecond, Floor: time.Second})
	importLoop, _ := loops.Add("import", health.Lease{Interval: time.Millisecond, Floor: 200 * time.Millisecond})
	h := health.CheckHandler(
		health.Check{Signal: st, Reason: "the service is not running all its work loops"},
		health.Check{Signal: st.Fresh(loops.Lease().Duration()), Reason: "the loop owner has stopped"},
		health.Check{Signal: syncLoop, Reason: "the sync loop has stopped"},
		health.Check{Signal: importLoop, Reason: "the import loop has stopped"},
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan string)
	go func() {
		for {
			select {
			case <-events: // handle the event
			case <-syncLoop.C():
			case <-ctx.Done():
				return
			}
			syncLoop.Beat()
		}
	}()
	go func() { _ = loops.Run(ctx) }()
	// Wait for Run to set the Status healthy, then for the import loop's
	// lease to run out.
	wait := func(want bool) bool {
		for deadline := time.Now().Add(5 * time.Second); st.Healthy() != want && time.Now().Before(deadline); {
			time.Sleep(time.Millisecond)
		}
		return st.Healthy() == want
	}
	fmt.Println(wait(true), wait(false))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	fmt.Print(rec.Code, " ", rec.Body.String())
	// Output:
	// true true
	// 503 {"status":"unhealthy","reasons":["the service is not running all its work loops","the import loop has stopped"]}
}

// SignalFunc turns any condition the service already tracks into a Check.
func ExampleSignalFunc() {
	queueFull := false
	h := health.CheckHandler(health.Check{
		Signal: health.SignalFunc(func() bool { return !queueFull }),
		Reason: "the job queue is full",
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	fmt.Print(rec.Code, " ", rec.Body.String())
	// Output: 200 {"status":"ok"}
}

func ExampleMarkerPath() {
	fmt.Println(health.MarkerPath("myservice"))
	// Output: /dev/shm/myservice.healthy
}

// ExampleLease_Duration builds the argument for WithMaxAge and Fresh from a
// service's own cadence: tolerate two missed refreshes plus one worst-case run.
func ExampleLease_Duration() {
	lease := health.Lease{
		Interval: 6 * time.Hour, Cycles: 2,
		Timeout: time.Hour, Attempts: 1,
	}
	fmt.Println(lease.Duration())

	// An operator cadence large enough to overflow the same arithmetic
	// written inline saturates instead of wrapping negative.
	absurd := health.Lease{Interval: 900000 * time.Hour, Cycles: 3}
	fmt.Println(absurd.Duration() > 0, 3*absurd.Interval > 0)

	// A non-positive Interval is the documented disable, as is the zero value.
	fmt.Println(health.Lease{Cycles: 3, Floor: time.Hour}.Duration())
	// Output:
	// 13h0m0s
	// true false
	// 0s
}

// A library's Codes and an app's own list both hold the shared code: Validate
// admits the equal repeat and Names reads it once.
func ExampleDataReachWide() {
	library := health.Codes{health.DataReachWide()}
	codes := append(library, health.DataReachWide())
	c := health.Condition{Code: "data_reach_wide", ID: "data_dir:folder", Level: health.LevelWarning, Since: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)}
	c.Facts.SetText("path_kind", "folder")
	c.Facts.SetText("grant", "other")

	fmt.Println(codes.Validate(), codes.Check(c), codes.Names())
	// Output:
	// <nil> <nil> [data_reach_wide]
}

// An app's derive tests hold every condition to its code with Check, and its
// metrics collector reads the seeded series from Series.
func ExampleCodes_Series() {
	codes := health.Codes{
		{Name: "store_full", Level: health.LevelProblem, Urgent: true, Meaning: "The store refuses writes."},
		{Name: "connection_failing", Subject: "connection", Level: health.LevelWarning, Meaning: "Calls to the connection fail."},
	}
	since := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	active := []health.Condition{{Code: "connection_failing", ID: "github", Level: health.LevelWarning, Since: since}}

	fmt.Println(codes.Validate(), codes.Check(active[0]))
	for _, s := range codes.Series(active, map[string][]string{"connection": {"github", "gitlab"}}) {
		fmt.Printf("%s{id=%q} %t\n", s.Code, s.ID, s.Active)
	}
	// Output:
	// <nil> <nil>
	// connection_failing{id="github"} true
	// connection_failing{id="gitlab"} false
	// store_full{id=""} false
}
