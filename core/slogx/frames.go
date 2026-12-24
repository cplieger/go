package slogx

import (
	"math"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// maxFrames caps how many frames Frames walks.
const maxFrames = 64

// Frames returns the calling goroutine's frames from skip outward, one
// "function file:line" line each, joined by newlines with none after the last.
// The function is package-qualified and the file is its base name. skip counts
// the way runtime.Callers counts, from Frames' caller: 0 is Frames itself, 1
// the function that calls Frames, and a negative skip counts as 0. Frames
// whose function starts with "runtime." are dropped, no line carries the
// argument words debug.Stack prints, and at most the innermost 64 are walked.
func Frames(skip int) string {
	pcs := make([]uintptr, maxFrames)
	n := runtime.Callers(min(max(skip, 0), math.MaxInt-1)+1, pcs)
	var b strings.Builder
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if f.Function != "" && !strings.HasPrefix(f.Function, "runtime.") {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(f.Function)
			b.WriteByte(' ')
			b.WriteString(filepath.Base(f.File))
			b.WriteByte(':')
			b.WriteString(strconv.Itoa(f.Line))
		}
		if !more {
			return b.String()
		}
	}
}
