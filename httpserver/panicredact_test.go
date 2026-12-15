package httpserver_test

import (
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
)

// credentialURL is a connection string of the shape a driver error quotes.
const credentialURL = "postgres://app:hunter2@db/app"

// TestRecoverer_panicValueStaysOutOfTheLog pins access security rule 10.2 for
// the recovery path: the log names the panic's type, never the value, so a
// handler that panics with a driver error cannot put a credential in it.
func TestRecoverer_panicValueStaysOutOfTheLog(t *testing.T) {
	cases := []struct {
		name  string
		panic any
		want  string
	}{
		{"error value", fmt.Errorf("dial %s", credentialURL), "*errors.errorString"},
		{"string value", "dial " + credentialURL, "string"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logCap := &captureHandler{}
			panicky := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(tc.panic) })
			h := httpserver.Recoverer(httpserver.WithRecoverLogger(slog.New(logCap)))(panicky)

			rr := serve(h, http.MethodGet, "/x", nil)

			if rr.Code != http.StatusInternalServerError {
				t.Errorf("status = %d, want 500", rr.Code)
			}
			recs := logCap.snapshot()
			if len(recs) != 1 {
				t.Fatalf("got %d log records, want exactly 1", len(recs))
			}
			text := recordText(recs[0])
			if strings.Contains(text, "hunter2") {
				t.Errorf("log holds the password: %s", text)
			}
			if strings.Contains(text, credentialURL) {
				t.Errorf("log holds the connection string: %s", text)
			}
			if got := attrsOf(recs[0])["panic_type"]; got != tc.want {
				t.Errorf("panic_type = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestRecoverer_stackNamesFramesByBaseName pins what the logged stack holds:
// each frame's function and its file's base name and line, never a build
// path, and none of the argument words debug.Stack prints, which can hold a
// pointer, a length or a value's leading bytes. A hex word is their signature.
func TestRecoverer_stackNamesFramesByBaseName(t *testing.T) {
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller found no caller")
	}
	logCap := &captureHandler{}
	panicky := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(fmt.Errorf("dial %s", credentialURL))
	})
	h := httpserver.Recoverer(httpserver.WithRecoverLogger(slog.New(logCap)))(panicky)

	serve(h, http.MethodGet, "/x", nil)

	recs := logCap.snapshot()
	if len(recs) != 1 {
		t.Fatalf("got %d log records, want exactly 1", len(recs))
	}
	stack, ok := attrsOf(recs[0])["stack"].(string)
	if !ok || stack == "" {
		t.Fatalf("stack attr = %v, want a non-empty string", attrsOf(recs[0])["stack"])
	}
	for _, want := range []string{
		"(*recoverConfig).recoverPanic\n\tmiddleware.go:",
		"TestRecoverer_stackNamesFramesByBaseName.func1\n\tpanicredact_test.go:",
	} {
		if !strings.Contains(stack, want) {
			t.Errorf("stack lacks %q:\n%s", want, stack)
		}
	}
	for line := range strings.Lines(stack) {
		file, isFile := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "\t")
		if i := strings.LastIndexByte(file, ':'); isFile && i >= 0 {
			file = file[:i]
		}
		if isFile && file != filepath.Base(file) {
			t.Errorf("stack frame file %q is not a base name:\n%s", file, stack)
		}
	}
	if strings.Contains(stack, filepath.Dir(self)) {
		t.Errorf("stack holds the module's checkout path %s:\n%s", filepath.Dir(self), stack)
	}
	if strings.Contains(stack, "0x") {
		t.Errorf("stack carries argument words:\n%s", stack)
	}
}

// TestRecoverer_hookStillReceivesTheRawValue pins the division the fix rests
// on: the log is redacted and the caller's own hook is not, so an app that
// wants the value can still have it.
func TestRecoverer_hookStillReceivesTheRawValue(t *testing.T) {
	var got any
	panicky := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(credentialURL) })
	h := httpserver.Recoverer(
		httpserver.WithRecoverLogger(slog.New(&captureHandler{})),
		httpserver.WithPanicHook(func(v any, _ []byte) { got = v }),
	)(panicky)

	serve(h, http.MethodGet, "/x", nil)

	if got != credentialURL {
		t.Errorf("hook received %v, want the raw panic value", got)
	}
}
