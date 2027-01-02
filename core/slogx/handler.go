package slogx

import (
	"io"
	"log/slog"
	"os"
)

// Format selects the slog handler's output encoding.
type Format int

const (
	// JSON emits one JSON object per line. It is the default, since most of what
	// reads a log is a program, such as a log store.
	JSON Format = iota
	// Text emits canonical logfmt (time=… level=… msg=… k=v).
	Text
)

// Options configures a handler built by NewHandler or Setup. The zero value is
// valid and yields a JSON handler at Info level on stderr.
type Options struct {
	// Output is the destination writer; nil means os.Stderr.
	Output io.Writer
	// Format is JSON (default) or Text. Any other value is a programmer error
	// and makes NewHandler and Setup panic; parse untrusted format strings with
	// ParseFormat, which only produces the two constants. It is the form at first, and
	// the *FormatVar that NewHandler and Setup return changes it later.
	Format Format
	// Level is the initial level; the zero value is slog.LevelInfo. It is held in
	// the *slog.LevelVar that NewHandler and Setup return, so it can be changed
	// after the handler is installed.
	Level slog.Level
	// Cause gives the short word for the cause of an error, such as "refused", or "" for
	// none. A line whose attribute "error" is an error value then gets the attribute
	// "cause" with that word, unless it has one of its own. nil adds nothing. An app that
	// calls other servers passes httpclient.CauseWord.
	Cause func(error) string
	// Errors is told the name of each line at ERROR, such as "store.export.failed", or
	// "other" for a line without one, before the line is written. An app counts them with
	// measure's NewErrorsLogged. It is called from many goroutines at once. nil tells nobody.
	Errors func(event string)
	// AddSource records the source file:line of each call site. Off by default —
	// useful when debugging, noisy for production.
	AddSource bool
}

// NewHandler builds a leveled slog.Handler with UTCTime applied and returns it
// alongside the *slog.LevelVar backing its level and the *FormatVar backing its form,
// which both can change while the program runs. The handler also writes the
// count of the server's bytes in net/http's unsolicited-response line in place
// of the bytes themselves. In JSON it writes, as slog does in text, a character
// that does not print as its escape, a duration as 1m0s and a value by its String
// method. Hold the LevelVar to change
// the level after install: install a handler before config is read (so early
// warnings emit at the default level), then Set the parsed level; or flip it at
// runtime for a debug toggle. Setup wraps this and installs the result as the
// default logger. It panics if opts.Format is neither Text nor JSON.
func NewHandler(opts Options) (slog.Handler, *slog.LevelVar, *FormatVar) {
	out := opts.Output
	if out == nil {
		out = os.Stderr
	}
	levelVar := new(slog.LevelVar)
	levelVar.Set(opts.Level)
	form := new(FormatVar)
	form.Set(opts.Format)
	handlerOpts := func(replace func([]string, slog.Attr) slog.Attr) *slog.HandlerOptions {
		return &slog.HandlerOptions{AddSource: opts.AddSource, Level: levelVar, ReplaceAttr: replace}
	}
	whole := &oneAtATime{w: out}
	var h slog.Handler = eitherForm{
		form: form,
		json: slog.NewJSONHandler(printableJSON{whole}, handlerOpts(replaceJSON)),
		text: slog.NewTextHandler(whole, handlerOpts(replaceAttr)),
	}
	if opts.Cause != nil {
		h = causeHandler{Handler: h, word: opts.Cause}
	}
	if opts.Errors != nil {
		h = errorHandler{Handler: h, tell: opts.Errors}
	}
	return h, levelVar, form
}

// Setup builds a handler per opts and installs it as slog's default logger,
// returning the *slog.LevelVar backing its level and the *FormatVar backing its form for
// later changes (install early, then Set both once config is read; or change them at
// runtime, from the app's settings). It is the one-call standard logger setup most apps
// make once at startup.
func Setup(opts Options) (*slog.LevelVar, *FormatVar) {
	handler, level, form := NewHandler(opts)
	slog.SetDefault(slog.New(handler))
	return level, form
}
