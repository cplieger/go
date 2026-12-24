// Command probe is a standalone HTTP liveness probe for containers
// without a shell. It GETs each URL argument and exits 0 when all
// answer 2xx within the shared timeout, 1 when any fails, 2 on usage
// errors. Install it into a distroless/scratch image and wire it as
// the Docker HEALTHCHECK:
//
//	HEALTHCHECK CMD ["/probe", "http://127.0.0.1:2019/config/"]
//
// Multiple URLs probe multiple surfaces in one run (all must pass):
//
//	["/probe", "http://127.0.0.1:80/health", "http://127.0.0.1:2019/config/"]
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"

	"github.com/cplieger/go/process/health/probe"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

// run probes every URL operand in args and writes the verdict, or the fixed
// usage text on a help or argument error, and nothing else, to stderr. Docker
// keeps this output in the container's health log, so no argument reaches it:
// flag's own diagnostics quote the argument they refuse, and a URL in the
// place of -timeout's value is such an argument. Tracing an operator enables
// is outside that: GODEBUG=netdns=2 writes to file descriptor 2 directly.
func run(args []string, stderr io.Writer) int {
	quietDefaultLogger()
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	timeout := fs.Duration("timeout", probe.DefaultTimeout,
		"total wall-clock budget for all probes")
	switch err := fs.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		usage(stderr, fs)
		return 0
	case err != nil:
		usage(stderr, fs)
		return 2
	}
	if fs.NArg() == 0 {
		usage(stderr, fs)
		return 2
	}

	var verdict bytes.Buffer
	code := probe.Check(&verdict, *timeout, fs.Args()...)
	_, _ = stderr.Write(verdict.Bytes())
	return code
}

// usage writes the fixed usage text. It names the command literally, because
// os.Args[0] is the path the image invoked the binary by.
func usage(w io.Writer, fs *flag.FlagSet) {
	fmt.Fprint(w, "usage: probe [-timeout d] url [url ...]\n")
	fs.SetOutput(w)
	fs.PrintDefaults()
}

// quietDefaultLogger points the standard library's default logger at nothing
// for the rest of the process. net/http's transport logs the bytes it read on
// a connection with no request pending (readLoopPeekFailLocked in
// net/http/transport.go) through that logger, so a service answering the
// probed port with a banner would put its bytes in the health log. A dial the
// deadline abandoned can still deliver its connection and start that read
// loop after Check returns, so no restore is safe before the process exits.
func quietDefaultLogger() {
	log.SetOutput(io.Discard)
}
