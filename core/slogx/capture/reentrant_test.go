package capture_test

import (
	"context"
	"log/slog"
	"os"
	"testing"

	"github.com/cplieger/go/core/slogx/capture"
)

// asking is a value whose text asks the recorder that holds it.
type asking struct{ rec *capture.Recorder }

func (a asking) String() string {
	if a.rec.Len() == 0 {
		return "none"
	}
	return "asked"
}

func TestRecorder_aValueThatAsksTheRecorder(t *testing.T) {
	log, rec := capture.New()
	log.Info("saved", "who", asking{rec})
	for name, got := range map[string]bool{
		"HasAttr":      rec.HasAttr("saved", "who", "asked"),
		"AttrContains": rec.AttrContains("saved", "who", "ask"),
	} {
		if !got {
			t.Errorf("%s = false, want true", name)
		}
	}
	if got := rec.AttrValuesExact("saved", "who"); len(got) != 1 || got[0] != "asked" {
		t.Errorf("AttrValuesExact = %q, want one \"asked\"", got)
	}
}

// Two tests that swap the default logger at once would read each other's lines.
func TestSwapDefault_refusesAParallelTest(t *testing.T) {
	refused := func(f func()) (r any) {
		defer func() { r = recover() }()
		f()
		return nil
	}
	t.Run("swap first", func(t *testing.T) {
		capture.Default(t)
		if refused(t.Parallel) == nil {
			t.Error("t.Parallel after Default did not panic")
		}
		if v, ok := os.LookupEnv("SLOGX_CAPTURE"); ok {
			t.Errorf("the test has a variable SLOGX_CAPTURE=%q more", v)
		}
	})
	t.Run("parallel first", func(t *testing.T) {
		t.Parallel()
		before := slog.Default()
		if refused(func() { capture.Default(t) }) == nil {
			t.Error("Default in a parallel test did not panic")
		}
		if slog.Default() != before {
			t.Error("the refused call changed the default logger")
		}
	})
}

// A program can go on logging while a test looks.
func TestRecorder_readsWhileTheProgramLogs_Concurrent(t *testing.T) {
	log, rec := capture.New()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 500 {
			log.LogAttrs(context.Background(), slog.LevelInfo, "line", slog.Int("n", 1))
		}
	}()
	for range 200 {
		n := rec.Len()
		if got := len(rec.AttrValuesExact("line", "n")); got < n {
			t.Fatalf("%d values after %d records", got, n)
		}
		_ = rec.Records()
	}
	<-done
}
