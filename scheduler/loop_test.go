package scheduler

import (
	"context"
	"math"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"
)

// loopRuns runs RunLoop on the test goroutine until the job has run runs
// times, each run taking took, and answers when each run started and each
// instant Scheduled reported. Call it inside a synctest bubble.
func loopRuns(t *testing.T, opts LoopOptions, runs int, took time.Duration) (ran, armed []time.Time) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opts.Scheduled = func(next time.Time) { armed = append(armed, next) }
	RunLoop(ctx, func(context.Context) {
		ran = append(ran, time.Now())
		time.Sleep(took)
		if len(ran) == runs {
			cancel()
		}
	}, opts)
	return ran, armed
}

func wantRuns(t *testing.T, ran []time.Time, want ...time.Time) {
	t.Helper()
	if len(ran) != len(want) {
		t.Fatalf("runs at %v, want %v", ran, want)
	}
	for i := range want {
		if !ran[i].Equal(want[i]) {
			t.Errorf("run %d at %s, want %s", i, ran[i].UTC(), want[i].UTC())
		}
	}
}

func utc2000(mo time.Month, d, h, m int) time.Time {
	return time.Date(2000, mo, d, h, m, 0, 0, time.UTC)
}

// The expected instants below come from LoopOptions' rules and the EU
// daylight-saving rule: Europe/Paris moves from CET (+1) to CEST (+2) on
// 2000-03-26 at 01:00 UTC and back on 2000-10-29 at 01:00 UTC. A synctest
// bubble's clock starts at 2000-01-01T00:00:00Z.
func TestRunLoopFromLast(t *testing.T) {
	t.Parallel()
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Fatal(err)
	}
	hourly := Scheduled(time.Hour)

	t.Run("a zero Last runs at once", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			ran, _ := loopRuns(t, LoopOptions{Cadence: hourly}, 2, 0)
			wantRuns(t, ran, start, start.Add(time.Hour))
		})
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			ran, _ := loopRuns(t, LoopOptions{Cadence: Daily(2, 30, paris)}, 2, 0)
			wantRuns(t, ran, start, utc2000(1, 1, 1, 30))
		})
	})

	t.Run("a Last a whole cadence ago or more runs at once", func(t *testing.T) {
		t.Parallel()
		for _, ago := range []time.Duration{time.Hour, 3 * time.Hour} {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				ran, _ := loopRuns(t, LoopOptions{Cadence: hourly, Last: start.Add(-ago)}, 1, 0)
				wantRuns(t, ran, start)
			})
		}
	})

	t.Run("a Last inside the cadence waits for the rest", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			ran, _ := loopRuns(t, LoopOptions{Cadence: hourly, Last: start.Add(-20 * time.Minute)}, 1, 0)
			wantRuns(t, ran, start.Add(40*time.Minute))
		})
	})

	t.Run("Last now waits a whole cadence", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			ran, _ := loopRuns(t, LoopOptions{Cadence: hourly, Last: start}, 1, 0)
			wantRuns(t, ran, start.Add(time.Hour))
		})
	})

	t.Run("a future Last waits a cadence after it", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			ran, _ := loopRuns(t, LoopOptions{Cadence: hourly, Last: start.Add(30 * time.Minute)}, 1, 0)
			wantRuns(t, ran, start.Add(90*time.Minute))
		})
	})

	t.Run("each later wait counts from the run's end", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			ran, _ := loopRuns(t, LoopOptions{Cadence: hourly}, 2, 10*time.Minute)
			wantRuns(t, ran, start, start.Add(70*time.Minute))
		})
	})

	t.Run("a Daily cadence runs at its wall-clock time and never jitters", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			opts := LoopOptions{Cadence: Daily(2, 30, paris), Jitter: 0.5, Last: time.Now()}
			ran, _ := loopRuns(t, opts, 3, 0)
			// 02:30 CET is 01:30 UTC.
			wantRuns(t, ran, utc2000(1, 1, 1, 30), utc2000(1, 2, 1, 30), utc2000(1, 3, 1, 30))
		})
	})

	t.Run("a Daily Last before the most recent due instant runs once at once", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			// Three due instants (29, 30 and 31 December) passed since Last.
			last := time.Date(1999, 12, 28, 12, 0, 0, 0, time.UTC)
			ran, _ := loopRuns(t, LoopOptions{Cadence: Daily(2, 30, paris), Last: last}, 2, 0)
			wantRuns(t, ran, start, utc2000(1, 1, 1, 30))
		})
	})

	t.Run("a Daily run that ran long does not move the next", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			opts := LoopOptions{Cadence: Daily(2, 30, paris), Last: time.Now()}
			ran, _ := loopRuns(t, opts, 2, 2*time.Hour)
			wantRuns(t, ran, utc2000(1, 1, 1, 30), utc2000(1, 2, 1, 30))
		})
	})

	t.Run("a Daily cadence runs at the first instant after the spring gap", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			time.Sleep(time.Until(utc2000(3, 25, 12, 0)))
			opts := LoopOptions{Cadence: Daily(2, 30, paris), Last: utc2000(3, 25, 1, 30)}
			ran, _ := loopRuns(t, opts, 2, 0)
			// 26 March has no 02:30: the clock jumps from 02:00 CET to 03:00
			// CEST at 01:00 UTC. 02:30 CEST on the 27th is 00:30 UTC.
			wantRuns(t, ran, utc2000(3, 26, 1, 0), utc2000(3, 27, 0, 30))
		})
	})

	t.Run("a Daily cadence runs once in the autumn repeat, at the first", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			time.Sleep(time.Until(utc2000(10, 28, 12, 0)))
			opts := LoopOptions{Cadence: Daily(2, 30, paris), Last: utc2000(10, 28, 0, 30)}
			ran, _ := loopRuns(t, opts, 2, 0)
			// 29 October reads 02:30 at 00:30 UTC (CEST) and again at 01:30
			// UTC (CET); 02:30 CET on the 30th is 01:30 UTC.
			wantRuns(t, ran, utc2000(10, 29, 0, 30), utc2000(10, 30, 1, 30))
		})
	})

	t.Run("an interval cadence jitters each wait, the first included", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const every, jitter = 10 * time.Second, 0.10
			start := time.Now()
			ran, _ := loopRuns(t, LoopOptions{Cadence: Scheduled(every), Jitter: jitter, Last: start}, 20, 0)
			lo, hi := every-time.Second, every+time.Second
			prev, spread := start, false
			for i, at := range ran {
				gap := at.Sub(prev)
				if gap < lo || gap >= hi {
					t.Errorf("run %d came %s after the previous end, want within [%s, %s)", i, gap, lo, hi)
				}
				spread = spread || gap != every
				prev = at
			}
			if !spread {
				t.Errorf("every wait was exactly %s over %d runs, want a jittered spread", every, len(ran))
			}
			firstSpread := false
			for range 20 {
				from := time.Now()
				first, _ := loopRuns(t, LoopOptions{Cadence: Scheduled(every), Jitter: jitter, Last: from}, 1, 0)
				if wait := first[0].Sub(from); wait < lo || wait >= hi {
					t.Errorf("first run came %s after Last, want within [%s, %s)", wait, lo, hi)
				}
				firstSpread = firstSpread || first[0].Sub(from) != every
			}
			if !firstSpread {
				t.Errorf("the first wait was exactly %s in 20 loops, want it jittered too", every)
			}
		})
	})

	t.Run("TriggerOnly returns at once", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			for _, c := range []Cadence{TriggerOnly(), {}} {
				ran, armed := loopRuns(t, LoopOptions{Cadence: c}, 1, 0)
				if len(ran) != 0 || len(armed) != 0 {
					t.Errorf("RunLoop(%+v) ran %v and armed %v, want neither", c, ran, armed)
				}
			}
		})
	})

	t.Run("Scheduled reports each armed instant", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			const runs = 3
			ran, armed := loopRuns(t, LoopOptions{Cadence: hourly, Last: start.Add(-20 * time.Minute)}, runs, 0)
			// The job cancels on its last run, so RunLoop arms one more timer,
			// reports it and returns before it fires.
			want := []time.Time{start.Add(40 * time.Minute), start.Add(100 * time.Minute), start.Add(160 * time.Minute), start.Add(220 * time.Minute)}
			if len(armed) != runs+1 {
				t.Fatalf("armed %v, want %v", armed, want)
			}
			for i := range want {
				if !armed[i].Equal(want[i]) {
					t.Errorf("armed %d = %s, want %s", i, armed[i].UTC(), want[i].UTC())
				}
			}
			wantRuns(t, ran, want[:runs]...)
		})
	})

	t.Run("a cancelled context runs nothing", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			// A zero Last arms a timer that fires at once, so select can pick
			// either ready case; 20 loops make a missed re-check near certain
			// to run the job.
			var runs int
			for range 20 {
				RunLoop(ctx, func(context.Context) { runs++ }, LoopOptions{Cadence: hourly})
			}
			if runs != 0 {
				t.Errorf("runs = %d, want 0 on a cancelled context", runs)
			}
		})
	})
}

func TestJitteredDelayNoJitterReturnsInterval(t *testing.T) {
	t.Parallel()
	cases := []float64{0, -0.1, -1, math.NaN()}
	for _, fraction := range cases {
		if got := JitteredDelay(time.Hour, fraction); got != time.Hour {
			t.Errorf("JitteredDelay(1h, %v) = %s, want 1h", fraction, got)
		}
	}
	if got := JitteredDelay(0, 0.1); got != 0 {
		t.Errorf("JitteredDelay(0, 0.1) = %s, want 0", got)
	}
	// A negative interval is returned untouched as well, so a caller that
	// passed one gets its own value back rather than a jittered variant of it.
	if got := JitteredDelay(-time.Hour, 0.5); got != -time.Hour {
		t.Errorf("JitteredDelay(-1h, 0.5) = %s, want -1h", got)
	}
}

func TestJitteredDelaySpansBothSidesOfTheInterval(t *testing.T) {
	t.Parallel()
	const (
		interval = time.Hour
		draws    = 200
	)
	var below, above int
	for range draws {
		d := JitteredDelay(interval, 0.10)
		if d < interval {
			below++
		}
		if d > interval {
			above++
		}
	}
	if below == 0 || above == 0 {
		t.Errorf("JitteredDelay(%s, 0.10) over %d draws landed %d below and %d above %s, want both sides drawn",
			interval, draws, below, above, interval)
	}
}

func TestJitteredDelayWithinBand(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		interval := time.Duration(rapid.Int64Range(1, int64(24*time.Hour)).Draw(t, "interval"))
		fraction := rapid.Float64Range(0.0001, 0.9999).Draw(t, "fraction")

		got := JitteredDelay(interval, fraction)

		spread := time.Duration(fraction * float64(interval))
		if got < interval-spread || got > interval+spread {
			t.Fatalf("JitteredDelay(%s, %v) = %s, want within [%s, %s]",
				interval, fraction, got, interval-spread, interval+spread)
		}
	})
}

func TestJitteredDelayClampsFractionAboveOne(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		interval := time.Duration(rapid.Int64Range(1, int64(24*time.Hour)).Draw(t, "interval"))
		fraction := rapid.Float64Range(1.0, 100.0).Draw(t, "fraction")

		got := JitteredDelay(interval, fraction)

		if got < 0 || got >= 2*interval {
			t.Fatalf("JitteredDelay(%s, %v) = %s, want within [0, %s) (fraction clamped to 1)",
				interval, fraction, got, 2*interval)
		}
	})
}

// TestJitterBand pins the band's arithmetic in whole nanoseconds, at the top
// of the range included: an interval whose doubled spread overflows keeps a
// band of its own, cut at the largest Duration, not one point.
func TestJitterBand(t *testing.T) {
	t.Parallel()
	const top = time.Duration(math.MaxInt64)
	years200 := 200 * 365 * 24 * time.Hour
	for _, tc := range []struct {
		name             string
		interval         time.Duration
		fraction         float64
		wantLo, wantSpan time.Duration
	}{
		{"ten percent of an hour", time.Hour, 0.1, 54 * time.Minute, 12 * time.Minute},
		{"a spread truncated to one nanosecond", 10, 0.15, 9, 2},
		{"a spread truncated to zero", 10, 0.01, 10, 1},
		{"no jitter", time.Hour, 0, time.Hour, 1},
		{"200 years, fraction 1", years200, 1, 0, top},
		{"the largest interval, fraction 1", top, 1, 0, top},
		{"the largest interval, fraction 0.5", top, 0.5, top - 1<<62, 1 << 62},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lo, span := jitterBand(tc.interval, tc.fraction)
			if lo != tc.wantLo || span != tc.wantSpan {
				t.Errorf("jitterBand(%d, %v) = [%d, +%d), want [%d, +%d)", tc.interval, tc.fraction, lo, span, tc.wantLo, tc.wantSpan)
			}
			if got := JitteredDelay(tc.interval, tc.fraction); got < lo || got-lo >= span {
				t.Errorf("JitteredDelay(%d, %v) = %d, want within [%d, +%d)", tc.interval, tc.fraction, got, lo, span)
			}
		})
	}
}
