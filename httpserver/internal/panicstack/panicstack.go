// Package panicstack renders a recovered goroutine's stack for a log without
// the argument words runtime.Stack and debug.Stack print.
package panicstack

import (
	"runtime"
	"strconv"
	"strings"
)

// maxFrames caps how many frames Render walks.
const maxFrames = 64

// skip drops runtime.Callers, Render and the deferred function calling it, so
// the rendered stack starts at the panic itself.
const skip = 3

// Render returns the calling goroutine's stack as a "function" line and a
// tab-indented "file:line" line per frame, called DIRECTLY from the deferred
// function that recovered; called from anywhere else the first frames are
// this helper's own.
//
// debug.Stack also prints every frame's argument words, which can carry a
// pointer, a length or the leading bytes of a value a callback was handed, so
// a recovery log gets positions only.
func Render() string {
	pcs := make([]uintptr, maxFrames)
	n := runtime.Callers(skip, pcs)
	if n == 0 {
		return ""
	}
	var b strings.Builder
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if f.Function != "" {
			b.WriteString(f.Function)
			b.WriteString("\n\t")
			b.WriteString(f.File)
			b.WriteByte(':')
			b.WriteString(strconv.Itoa(f.Line))
			b.WriteByte('\n')
		}
		if !more {
			break
		}
	}
	return b.String()
}
