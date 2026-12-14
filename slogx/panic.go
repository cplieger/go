package slogx

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// panicFrames caps how many frames PanicAttrs walks.
const panicFrames = 64

// panicSkip drops runtime.Callers, panicStack and PanicAttrs, so the first
// frame rendered is whoever called PanicAttrs.
const panicSkip = 3

// PanicAttrs returns what a recovery logs about a recovered value: its Go type
// under "panic_type", and under "stack" the frames from the caller outwards,
// each a package-qualified function name and its file's base name and line.
// Call it directly from the deferred function that recovered.
//
// It never renders the value, an operand the code was handed that can hold a
// credential, and the stack carries none of the argument words debug.Stack
// prints. Whether the value may reach anywhere else is the caller's to decide.
func PanicAttrs(v any) []slog.Attr {
	return []slog.Attr{
		slog.String("panic_type", fmt.Sprintf("%T", v)),
		slog.String("stack", panicStack()),
	}
}

// panicStack renders the calling goroutine's frames without argument words.
func panicStack() string {
	pcs := make([]uintptr, panicFrames)
	n := runtime.Callers(panicSkip, pcs)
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
			b.WriteString(filepath.Base(f.File))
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
