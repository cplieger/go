package filesafe

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestProber_aDiskThatHangs(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var p Prober
		var started atomic.Int32
		answer := make(chan struct{})
		hangs := func() (ProbeResult, error) {
			started.Add(1)
			<-answer
			return ProbeResult{Dir: "late"}, nil
		}
		try := func() (ProbeResult, time.Duration, error) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			start := time.Now()
			res, err := p.run(ctx, hangs)
			return res, time.Since(start), err
		}
		if _, waited, err := try(); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrProbeBusy) || waited != 5*time.Second {
			t.Errorf("the first probe = %v after %v, want the deadline after 5s", err, waited)
		}
		for range 3 {
			if _, waited, err := try(); !errors.Is(err, ErrProbeBusy) || !errors.Is(err, context.DeadlineExceeded) || waited != 5*time.Second {
				t.Errorf("a probe beside it = %v after %v, want ErrProbeBusy after 5s", err, waited)
			}
		}
		if n := started.Load(); n != 1 {
			t.Errorf("%d probes were started on a disk that hangs, want one", n)
		}
		close(answer)
		synctest.Wait()
		if res, _, err := try(); err != nil || res.Dir != "late" || started.Load() != 2 {
			t.Errorf("after the disk came back = %+v, %v, with %d probes; want a new answer", res, err, started.Load())
		}
	})
}

func TestProber(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var p Prober
	if res, err := p.Probe(t.Context(), dir); err != nil || !res.OK() {
		t.Errorf("Probe = %+v, %v", res, err)
	}
	if res, err := p.ProbeInRoot(t.Context(), root, "."); err != nil || !res.OK() {
		t.Errorf("ProbeInRoot = %+v, %v", res, err)
	}
	if res, err := p.Probe(t.Context(), dir+"/missing"); err != nil || res.Phase != ProbePhaseCreate {
		t.Errorf("Probe of a missing directory = %+v, %v", res, err)
	}
	if _, err := p.Probe(t.Context(), ""); !errors.Is(err, ErrEmptyPath) {
		t.Errorf("Probe of no directory = %v, want ErrEmptyPath", err)
	}
}

// A Prober that runs nothing is never busy.
func TestProber_theContextHadEnded(t *testing.T) {
	t.Parallel()
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	var p Prober
	for range 50 {
		if _, err := p.Probe(ended, t.TempDir()); !errors.Is(err, context.Canceled) || errors.Is(err, ErrProbeBusy) {
			t.Fatalf("Probe = %v, want context.Canceled and nothing about another probe", err)
		}
	}
}
