package keylock

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s Set[string]
		unlock, err := s.Lock(t.Context(), "a", "b", "a")
		if err != nil {
			t.Fatal(err)
		}
		other, err := s.Lock(t.Context(), "c")
		if err != nil {
			t.Fatal("another key waits")
		}
		other()
		ctx, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		if _, err := s.Lock(ctx, "0", "b"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a held key: %v, want the end of the context", err)
		}
		got := make(chan func())
		go func() {
			u, _ := s.Lock(t.Context(), "b")
			got <- u
		}()
		synctest.Wait()
		unlock()
		unlock() // counts once, or it would free the next one's lock
		next := <-got
		if _, err := s.Lock(ctx, "b"); err == nil {
			t.Error("two hold the same key")
		}
		next()
		if len(s.m) != 0 {
			t.Errorf("%d locks are left, want none", len(s.m))
		}
	})
}

func TestCrowd(t *testing.T) {
	var s Set[int]
	var held [5]int // the race detector watches it
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			for range 200 {
				a, b := rand.IntN(5), rand.IntN(5)
				unlock, err := s.Lock(t.Context(), a, b)
				if err != nil {
					t.Error(err)
					return
				}
				held[a]++
				if a != b {
					held[b]++
				}
				unlock()
			}
		})
	}
	wg.Wait()
	if len(s.m) != 0 {
		t.Errorf("%d locks are left, want none", len(s.m))
	}
}
