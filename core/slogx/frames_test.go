package slogx_test

import (
	"math"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/core/slogx"
)

const testPkg = "github.com/cplieger/go/core/slogx_test."

// callFrames returns Frames(skip) called from here and the line of that call.
//
//go:noinline
func callFrames(skip int) (frames string, line int) {
	_, _, line, _ = runtime.Caller(0)
	return slogx.Frames(skip), line + 1
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

func TestFrames_skipCountsLikeRuntimeCallers(t *testing.T) {
	t.Run("one is the caller", func(t *testing.T) {
		frames, line := callFrames(1)
		want := testPkg + "callFrames frames_test.go:" + strconv.Itoa(line)
		if got := firstLine(frames); got != want {
			t.Errorf("first frame %q, want %q", got, want)
		}
	})
	t.Run("two is the caller's caller", func(t *testing.T) {
		frames, _ := callFrames(2)
		want := testPkg + "TestFrames_skipCountsLikeRuntimeCallers.func2 frames_test.go:"
		if got := firstLine(frames); !strings.HasPrefix(got, want) {
			t.Errorf("first frame %q, want it to start %q", got, want)
		}
	})
	t.Run("zero is Frames itself", func(t *testing.T) {
		frames, _ := callFrames(0)
		if got := firstLine(frames); !strings.HasPrefix(got, "github.com/cplieger/go/core/slogx.Frames frames.go:") {
			t.Errorf("first frame %q, want Frames' own", got)
		}
	})
	t.Run("a negative skip counts as zero", func(t *testing.T) {
		frames, _ := callFrames(-3)
		if got := firstLine(frames); !strings.HasPrefix(got, "github.com/cplieger/go/core/slogx.Frames frames.go:") {
			t.Errorf("first frame %q, want Frames' own", got)
		}
	})
	t.Run("a skip past the stack is empty", func(t *testing.T) {
		if frames, _ := callFrames(math.MaxInt); frames != "" {
			t.Errorf("Frames(MaxInt) = %q, want empty", frames)
		}
	})
}

func TestFrames_linesAreFunctionAndBaseFilePosition(t *testing.T) {
	frames, _ := callFrames(1)
	if strings.HasSuffix(frames, "\n") {
		t.Errorf("frames end in a newline:\n%s", frames)
	}
	if strings.Contains(frames, "0x") {
		t.Errorf("frames carry argument words:\n%s", frames)
	}
	for line := range strings.Lines(frames) {
		fn, pos, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		file, num, found := strings.Cut(pos, ":")
		if !ok || fn == "" || !found || strings.ContainsAny(file, `/\`) {
			t.Errorf("frame %q is not a function and a base file name", line)
		}
		if _, err := strconv.Atoi(num); err != nil {
			t.Errorf("frame %q has no line number", line)
		}
		if strings.HasPrefix(fn, "runtime.") {
			t.Errorf("frame %q is the runtime's", line)
		}
	}
	if !strings.Contains(frames, "\ntesting.tRunner ") {
		t.Errorf("frames stop before the test runner:\n%s", frames)
	}
}

// panicFrames returns Frames(1) from the deferred function that recovered a
// panic raised by explode.
func panicFrames() (frames string) {
	defer func() {
		recover()
		frames = slogx.Frames(1)
	}()
	explode()
	return ""
}

//go:noinline
func explode() { panic("boom") }

func TestFrames_dropsTheRuntimeBetweenARecoveryAndThePanic(t *testing.T) {
	lines := strings.Split(panicFrames(), "\n")
	if len(lines) < 3 {
		t.Fatalf("got %d frames, want at least 3:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for i, want := range []string{testPkg + "panicFrames.func1 ", testPkg + "explode ", testPkg + "panicFrames "} {
		if !strings.HasPrefix(lines[i], want) {
			t.Errorf("frame %d %q, want it to start %q", i, lines[i], want)
		}
	}
}
