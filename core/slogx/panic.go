package slogx

import (
	"fmt"
	"log/slog"
)

// PanicAttrs returns what a recovery logs about a recovered value: its Go type
// under "panic_type", and under "stack" the frames from the caller outwards
// as Frames renders them, one "function file:line" line each with runtime
// frames dropped. Call it directly from the deferred function that recovered.
//
// It never renders the value, an operand the code was handed that can hold a
// credential, and the stack carries none of the argument words debug.Stack
// prints. Whether the value may reach anywhere else is the caller's to decide.
func PanicAttrs(v any) []slog.Attr {
	return []slog.Attr{
		slog.String("panic_type", fmt.Sprintf("%T", v)),
		slog.String("stack", Frames(2)),
	}
}
