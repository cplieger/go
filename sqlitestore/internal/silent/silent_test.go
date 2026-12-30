package silent

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestLet(t *testing.T) {
	bad := errors.New("bad")
	tests := map[string]struct {
		does  time.Duration // how long the work takes
		stop  time.Duration // when the context ends, 0 for never
		want  error
		after time.Duration
	}{
		"takes as long as it takes":   {does: 5 * time.Hour, want: bad, after: 5 * time.Hour},
		"ends by itself after a stop": {does: 2 * time.Second, stop: time.Second, want: bad, after: 2 * time.Second},
		"is left behind after a stop": {does: 5 * time.Hour, stop: time.Second, want: context.Canceled, after: time.Second + Grace},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tt.stop > 0 {
					time.AfterFunc(tt.stop, cancel)
				}
				start := time.Now()
				_, err := Let(ctx, func() (int, error) { time.Sleep(tt.does); return 1, bad })
				if !errors.Is(err, tt.want) || time.Since(start) != tt.after {
					t.Errorf("Let() = %v after %v, want %v after %v", err, time.Since(start), tt.want, tt.after)
				}
				time.Sleep(tt.does) // whoever was left behind ends too
			})
		})
	}
}

func TestLet_panic(t *testing.T) {
	defer func() {
		if p := recover(); p != "of the app" {
			t.Errorf("the caller has the panic %v", p)
		}
	}()
	_, _ = Let(t.Context(), func() (int, error) { panic("of the app") })
}
