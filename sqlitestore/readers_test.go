package sqlitestore_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/sqlitestore"
)

// opened counts the connections of this process to a file.
func opened(t *testing.T, path string) (n int) {
	t.Helper()
	all, err := filepath.Glob("/proc/self/fd/*")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range all {
		if to, err := os.Readlink(p); err == nil && to == path {
			n++
		}
	}
	return n
}

// An app that never reads beside itself has one reading connection, and one that does
// has no more than four.
func TestRead_opensWhatItNeeds(t *testing.T) {
	c := config(t, file("app", people...))
	d := db(t, create(t, c), "app")
	path, err := filepath.EvalSymlinks(filepath.Join(c.Dir, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	const saving = 1
	if n := opened(t, path); n != saving {
		t.Errorf("after the start: %d connections, want %d", n, saving)
	}
	nothing := func(context.Context, *sqlitestore.Tx) error { return nil }
	for range 5 {
		if err := d.Read(t.Context(), nothing); err != nil {
			t.Fatal(err)
		}
	}
	if n := opened(t, path); n != saving+1 {
		t.Errorf("after five reads in turn: %d connections, want %d", n, saving+1)
	}

	var reads sync.WaitGroup
	inside, end := make(chan struct{}), make(chan struct{})
	for range 4 {
		reads.Go(func() {
			if err := d.Read(t.Context(), func(context.Context, *sqlitestore.Tx) error {
				inside <- struct{}{}
				<-end
				return nil
			}); err != nil {
				t.Errorf("Read() beside others error = %v", err)
			}
		})
	}
	for range 4 {
		<-inside
	}
	soon, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := d.Read(soon, nothing); err == nil {
		t.Error("a fifth read ran beside four others")
	}
	if n := opened(t, path); n != saving+4 {
		t.Errorf("with four reads at once: %d connections, want %d", n, saving+4)
	}
	close(end)
	reads.Wait()
}

// Whoever gives up while a connection opens must not take its place away for good.
func TestRead_givenUpWhileItOpens(t *testing.T) {
	d := db(t, create(t, config(t, file("app", people...))), "app")
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	nothing := func(context.Context, *sqlitestore.Tx) error { return nil }
	for range 50 {
		if err := d.Read(gone, nothing); !errors.Is(err, context.Canceled) {
			t.Fatalf("Read() with an ended context error = %v, want %v", err, context.Canceled)
		}
	}
	for i := range 20 { // at another moment of the opening each time
		d := db(t, create(t, config(t, file("app", people...))), "app")
		soon, cancel := context.WithTimeout(t.Context(), time.Duration(i)*100*time.Microsecond)
		if err := d.Read(soon, nothing); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Read() that ran out of time error = %v, want %v", err, context.DeadlineExceeded)
		}
		cancel()
		if err := d.Rewrite(t.Context()); err != nil {
			t.Errorf("Rewrite() after that error = %v", err)
		}
	}
	if err := d.Read(t.Context(), nothing); err != nil {
		t.Errorf("Read() after that error = %v", err)
	}
	if err := d.Rewrite(t.Context()); err != nil { // it waits for all of them
		t.Errorf("Rewrite() after that error = %v", err)
	}
}

// An app opens its store once for a test, and has a part of it run on a clock of its own.
func TestRead_firstInABubble(t *testing.T) {
	s := create(t, config(t, file("app", people...)))
	d := db(t, s, "app")
	synctest.Test(t, func(t *testing.T) {
		if err := d.Read(t.Context(), func(context.Context, *sqlitestore.Tx) error { return nil }); err != nil {
			t.Errorf("Read() error = %v", err)
		}
	})
	closed(t, s)
}

func BenchmarkOpen(b *testing.B) {
	c := sqlitestore.Config{Dir: filepath.Join(b.TempDir(), "live"), Files: []sqlitestore.File{file("app", people...)}}
	s, err := sqlitestore.Create(b.Context(), c)
	if err != nil {
		b.Fatal(err)
	}
	if err := s.Close(b.Context()); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		s, err := sqlitestore.Open(b.Context(), c)
		if err == nil {
			err = s.Close(b.Context())
		}
		if err != nil {
			b.Fatal(err)
		}
	}
}
