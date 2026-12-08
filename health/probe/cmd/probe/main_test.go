package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// One marker per source a value can come from, so an output holding any of
// them names the source that leaked it. gitleaks:allow
const (
	markerTarget   = "leak-target-5c0a1b"
	markerPhrase   = "leak-phrase-6d1b2c"
	markerHeader   = "leak-header-7e2c3d"
	markerBody     = "leak-body-8f3d4e"
	markerLocation = "leak-location-904e5f"
	markerCert     = "leak-cert-a15f60"
	markerFlag     = "leak-flag-29e7c8"
	markerBanner   = "leak-banner-3af6d9"
	markerLogger   = "leak-logger-4be5ea"
)

// wantUsage is the whole output of every usage path: the fixed usage line, the
// one flag with its type and default, and no argument the caller passed.
const wantUsage = "usage: probe [-timeout d] url [url ...]\n" +
	"  -timeout duration\n" +
	"    \ttotal wall-clock budget for all probes (default 5s)\n"

// TestMain re-executes the test binary as probe itself when the re-exec
// variable is set, so main()'s argument handling — which ends in os.Exit on
// every branch — can be observed from a child process. Without the variable it
// just runs the package's tests.
func TestMain(m *testing.M) {
	if os.Getenv("PROBE_TEST_REEXEC_MAIN") == "1" {
		main()
		// main ends the process; a distinct code tells a return from a verdict.
		os.Exit(4)
	}
	os.Exit(m.Run())
}

// runMain re-executes this test binary as probe with args, returning the
// child's exit code and its combined output.
func runMain(t *testing.T, args ...string) (int, string) {
	t.Helper()
	code, stdout, stderr := runMainStreams(t, nil, args...)
	return code, stdout + stderr
}

// runMainStreams re-executes this test binary as probe with args and env added
// to its environment, returning the child's exit code, its stdout and its
// stderr apart, so a test can tell which stream a line went to.
func runMainStreams(t *testing.T, env []string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	requireChildProcess(t)
	// Bounded: every case here asserts the child EXITS. A regression that made
	// it wait instead would otherwise hold CombinedOutput open until the
	// package-wide test timeout panics; the kill turns that into this failure.
	// Background rather than t.Context(), because cancel is registered as a
	// Cleanup and t.Context() is already cancelled when Cleanups run.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Env = append(append(os.Environ(), env...), "PROBE_TEST_REEXEC_MAIN=1", childGORACE())
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		code = exitCode(t, exitErr.ProcessState)
	default:
		t.Fatalf("re-exec %v: %v", args, err)
	}
	return code, out.String(), errOut.String()
}

// requireChildProcess skips a case whose subject is the command as a process
// on a platform that starts none: syscall.StartProcess returns ENOSYS under
// js/wasm and wasip1, so there TestRun_codesAndOutputInProcess is the whole
// coverage of the argument handling.
func requireChildProcess(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "js" || runtime.GOOS == "wasip1" {
		t.Skipf("%s starts no child process", runtime.GOOS)
	}
}

// exitCode is the status the child passed to os.Exit.
func exitCode(t *testing.T, state *os.ProcessState) int {
	t.Helper()
	if runtime.GOOS != "plan9" {
		return state.ExitCode()
	}
	code, err := plan9ExitCode(state.Sys())
	if err != nil {
		t.Fatalf("the child's Plan 9 wait status: %v", err)
	}
	return code
}

// plan9ExitCode reads the exit status out of a Plan 9 wait message. Plan 9's
// process status is the string os.Exit wrote and syscall.Waitmsg.ExitStatus
// answers 1 for every nonempty one (syscall/syscall_plan9.go), which would
// make the usage code, a verdict and the fixture's own return one value. The
// field is reached by name because its type exists only on that platform.
func plan9ExitCode(sys any) (int, error) {
	v := reflect.Indirect(reflect.ValueOf(sys))
	if v.Kind() != reflect.Struct {
		return 0, fmt.Errorf("%T is no wait message", sys)
	}
	msg := v.FieldByName("Msg")
	if !msg.IsValid() || msg.Kind() != reflect.String {
		return 0, fmt.Errorf("%T carries no Msg string", sys)
	}
	if msg.String() == "" {
		// Plan 9: a process that exited normally carries no message.
		return 0, nil
	}
	code, err := strconv.Atoi(msg.String())
	if err != nil {
		return 0, fmt.Errorf("the wait message %q is not an exit status", msg.String())
	}
	return code, nil
}

// TestPlan9ExitCode pins the decode the Plan 9 oracle rests on, on any host:
// the wait message is the string os.Exit wrote, so the usage code 2 is 2 and
// not the 1 that syscall.Waitmsg.ExitStatus reports for every nonempty
// message, which would read as a probe failure.
func TestPlan9ExitCode(t *testing.T) {
	type waitmsg struct {
		Pid int
		Msg string
	}
	tests := []struct {
		name    string
		sys     any
		want    int
		wantErr bool
	}{
		{"a normal exit", &waitmsg{}, 0, false},
		{"a verdict", &waitmsg{Msg: "1"}, 1, false},
		{"a usage status", &waitmsg{Msg: "2"}, 2, false},
		{"the fixture's own return", &waitmsg{Msg: "4"}, 4, false},
		{"a note", &waitmsg{Msg: "killed"}, 0, true},
		{"another platform's status", 0, 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := plan9ExitCode(tc.sys)
			if (err != nil) != tc.wantErr {
				t.Fatalf("plan9ExitCode(%v) error = %v, wantErr %v", tc.sys, err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("plan9ExitCode(%v) = %d, want %d", tc.sys, got, tc.want)
			}
		})
	}
}

// TestRun_codesAndOutputInProcess pins run's own return value and its whole
// output without a child process or a network, the one platform-independent
// place the argument handling can be observed: each usage path returns 2 with
// the fixed usage text, -h returns 0 with it, and a verdict returns 1 with
// Check's line. The verdict row's URL is refused before any request, because
// under the browser's Fetch API a request leaves Go's own network, where an
// httptest listener lives. What this cannot see is main's os.Exit and its
// choice of stream, which the re-exec cases below own.
func TestRun_codesAndOutputInProcess(t *testing.T) {
	prev := log.Writer()
	t.Cleanup(func() { log.SetOutput(prev) })
	target := "http://127.0.0.1:8123/private?token=" + markerFlag
	tests := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"no URL", nil, 2, wantUsage},
		{"help", []string{"-h"}, 0, wantUsage},
		{"an unparseable timeout", []string{"-timeout", "not-a-duration", target}, 2, wantUsage},
		{"a URL where the timeout belongs", []string{"-timeout", target}, 2, wantUsage},
		{"an unknown flag", []string{"-leak=" + markerFlag, target}, 2, wantUsage},
		{"a verdict", []string{"-timeout", "4s", "http://:8123/private?token=" + markerFlag}, 1, "unhealthy: URL 1: the URL is not valid\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if code := run(tc.args, &out); code != tc.code {
				t.Errorf("run(%v) = %d, want %d (output %q)", tc.args, code, tc.code, out.String())
			}
			if got := out.String(); got != tc.want {
				t.Errorf("output = %q, want %q", got, tc.want)
			}
			for _, absent := range []string{markerFlag, "127.0.0.1:8123", "8123", "/private"} {
				if strings.Contains(out.String(), absent) {
					t.Errorf("output = %q carries %q", out.String(), absent)
				}
			}
		})
	}
}

// childGORACE is the GORACE entry for a re-executed test binary: the inherited
// options plus atexit_sleep_ms=0, since a race-enabled binary otherwise sleeps
// 1 s before it exits (https://go.dev/doc/articles/race_detector#Options). It
// goes after os.Environ() in cmd.Env, because os/exec keeps a key's last value.
func childGORACE() string {
	return "GORACE=" + strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0")
}

// The command's doc comment publishes three exit codes, and consumer images
// depend on the usage one specifically: a Docker HEALTHCHECK treats any
// non-zero status as unhealthy, so 2 is what tells an operator the arguments
// are wrong rather than the service. It had no test at the library, and every
// consumer that wanted it asserted it locally instead — docker-caddy carried a
// Dockerfile assertion for exactly this until the argument path there became
// unreachable, at which point the deletion was right and the contract was left
// unpinned everywhere.
func TestMain_noURLsIsAUsageError(t *testing.T) {
	code, out := runMain(t)
	if code != 2 {
		t.Errorf("exit code = %d, want 2 (usage); output: %s", code, out)
	}
	if !strings.Contains(out, "usage:") {
		t.Errorf("output does not carry a usage line: %s", out)
	}
	if !strings.Contains(out, "url [url ...]") {
		t.Errorf("usage line does not name the URL operand: %s", out)
	}
	// -timeout is the one flag, and its default is the value a caller relies on
	// when they pass none, so the usage output has to state it.
	if !strings.Contains(out, "-timeout") {
		t.Errorf("usage output does not document -timeout: %s", out)
	}
}

// An unparseable flag is the other way in: flag's own error path, which also
// exits 2. Pinned because the command overrides flag.Usage, and an override
// that wrote to the wrong stream or exited 1 would make a malformed
// HEALTHCHECK indistinguishable from a failing service.
func TestMain_unparseableFlagIsAUsageError(t *testing.T) {
	code, out := runMain(t, "-timeout", "not-a-duration", "http://127.0.0.1:1/")
	if code != 2 {
		t.Errorf("exit code = %d, want 2 (usage); output: %s", code, out)
	}
	if !strings.Contains(out, "usage:") {
		t.Errorf("output does not carry a usage line: %s", out)
	}
}

// The usage path must not be reachable from a well-formed invocation. This
// one cannot connect, so it exits 1 — the distinction between "your arguments
// are wrong" and "the service is down" is the whole point of two codes.
func TestMain_unreachableURLIsAFailureNotAUsageError(t *testing.T) {
	port, reason := refusedPort(t)
	code, out := runMain(t, "-timeout", "1s", "http://127.0.0.1:"+port+"/"+markerTarget)
	if code != 1 {
		t.Errorf("exit code = %d, want 1 (probe failure); output: %s", code, out)
	}
	if want := "unhealthy: URL 1: " + reason + "\n"; out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
	for _, absent := range []string{markerTarget, port, "usage:"} {
		if strings.Contains(out, absent) {
			t.Errorf("output = %q carries %q", out, absent)
		}
	}
}

// TestMain_flagDiagnosticsNeverReachTheOutput pins the high-value disclosure a
// flag parser makes on its own: flag quotes the argument it refuses, so a URL
// written where -timeout's value belongs would print the whole target, and
// Docker keeps that output in the container's health log.
func TestMain_flagDiagnosticsNeverReachTheOutput(t *testing.T) {
	target := "http://127.0.0.1:8123/private?token=" + markerFlag
	tests := []struct {
		name string
		args []string
		code int
	}{
		{"a URL where the timeout belongs", []string{"-timeout", target}, 2},
		{"an unparseable timeout", []string{"-timeout=" + markerFlag, target}, 2},
		{"an unknown flag", []string{"-leak=" + markerFlag, target}, 2},
		{"help", []string{"-h"}, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, out := runMain(t, tc.args...)
			if code != tc.code {
				t.Errorf("exit code = %d, want %d; output: %s", code, tc.code, out)
			}
			if out != wantUsage {
				t.Errorf("output = %q, want %q", out, wantUsage)
			}
			for _, absent := range []string{markerFlag, "127.0.0.1:8123", "8123", "/private", os.Args[0]} {
				if strings.Contains(out, absent) {
					t.Errorf("output = %q carries %q", out, absent)
				}
			}
		})
	}
}

// TestRun_defaultLoggerStaysDiverted pins the sink the writer-scoped guarantee
// cannot reach: net/http's transport writes the bytes it read on a connection
// with no request pending through the standard library's default logger,
// which in a container is the health log, and an abandoned dial can start that
// read loop after the check returns. So the default logger stays diverted
// during the check, during the verdict's own write and after run returns, up
// to os.Exit. The writer logs a marker while the verdict is written, the last
// moment run controls.
func TestRun_defaultLoggerStaysDiverted(t *testing.T) {
	prev := log.Writer()
	t.Cleanup(func() { log.SetOutput(prev) })
	sentinel := &safeBuffer{}
	log.SetOutput(sentinel)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		log.Print(markerLogger + "-check")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)

	out := &loggingWriter{marker: markerLogger + "-write"}
	if code := run([]string{"-timeout", "2s", srv.URL + "/healthz"}, out); code != 1 {
		t.Fatalf("run = %d, want 1 (output %q)", code, out.String())
	}
	if got, want := out.String(), "unhealthy: URL 1: answered 503 Service Unavailable\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
	if got := sentinel.String(); strings.Contains(got, markerLogger) {
		t.Errorf("the default logger's writer received %q during the check or the verdict's write", got)
	}
	if log.Writer() != io.Discard {
		t.Errorf("after run the default logger writes to %T, want it still diverted to io.Discard", log.Writer())
	}
}

// loggingWriter logs marker through the default logger on every write, then
// keeps what it was given.
type loggingWriter struct {
	safeBuffer
	marker string
}

func (w *loggingWriter) Write(p []byte) (int, error) {
	log.Print(w.marker)
	return w.safeBuffer.Write(p)
}

// TestRun_writesTheVerdictOnceTheRunEnds pins when the binary's lines leave
// it: nothing while a later URL is still being probed, then every failure line
// in order. A stop before that write loses them all.
func TestRun_writesTheVerdictOnceTheRunEnds(t *testing.T) {
	first := statusServer(t, http.StatusServiceUnavailable)
	reached, release := make(chan struct{}), make(chan struct{})
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(reached)
		<-release
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(second.Close)

	prev := log.Writer()
	t.Cleanup(func() { log.SetOutput(prev) })
	out := &safeBuffer{}
	done := make(chan int, 1)
	go func() { done <- run([]string{"-timeout", "10s", first.URL + "/a", second.URL + "/b"}, out) }()
	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("the second listener saw no request")
	}
	if got := out.String(); got != "" {
		t.Errorf("output while the second URL is pending = %q, want none", got)
	}
	close(release)
	if code := <-done; code != 1 {
		t.Errorf("run = %d, want 1", code)
	}
	want := "unhealthy: URL 1: answered 503 Service Unavailable\nunhealthy: URL 2: answered 404 Not Found\n"
	if got := out.String(); got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

// TestMain_writesToStderrOnly pins the stream: Docker's health log keeps both,
// and the binary promises stderr for the verdict and the usage text alike.
func TestMain_writesToStderrOnly(t *testing.T) {
	srv := statusServer(t, http.StatusServiceUnavailable)
	healthy := statusServer(t, http.StatusNoContent)
	tests := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"a verdict", []string{"-timeout", "4s", srv.URL + "/healthz"}, 1, "unhealthy: URL 1: answered 503 Service Unavailable\n"},
		{"a healthy answer", []string{"-timeout", "4s", healthy.URL + "/healthz"}, 0, ""},
		{"help", []string{"-h"}, 0, wantUsage},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runMainStreams(t, nil, tc.args...)
			if code != tc.code {
				t.Errorf("exit code = %d, want %d", code, tc.code)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want none", stdout)
			}
			if stderr != tc.want {
				t.Errorf("stderr = %q, want %q", stderr, tc.want)
			}
		})
	}
}

// TestMain_childWritesVerdictsOnly is the end-to-end assertion on the child's
// own output against a hostile listener, one that greets a connection with its
// own bytes before it reads a request: the whole output is verdict lines and
// carries nothing the listener wrote. It is not the red check for the
// default-logger diversion, since net/http logs buffered peer bytes only when
// they arrive before the first request is written on that connection, a window
// no test can force; TestRun_defaultLoggerStaysDiverted owns that.
func TestMain_childWritesVerdictsOnly(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_, _ = io.WriteString(conn, "HTTP-BANNER "+markerBanner+"\r\n")
				// Holding the connection open gives the transport's read loop
				// the window the banner has to be seen in.
				time.Sleep(200 * time.Millisecond)
			}()
		}
	}()

	target := "http://" + ln.Addr().String() + "/healthz"
	code, out := runMain(t, "-timeout", "3s", target, target, target, target, target)
	if code != 1 {
		t.Errorf("exit code = %d, want 1; output: %s", code, out)
	}
	if strings.Contains(out, markerBanner) {
		t.Errorf("the child's output carries the banner the listener wrote: %q", out)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 5 || !strings.HasSuffix(out, "\n") {
		t.Fatalf("output = %q, want five verdict lines", out)
	}
	// A reset or a closed pipe reads as the operating system's message: Unix's
	// text, or on Windows its system message for WSAECONNABORTED or
	// WSAECONNRESET. Plan 9 carries no errno, so the generic reason.
	allowed := map[string]bool{"the request failed": true, "connection reset by peer": true, "broken pipe": true}
	if runtime.GOOS == "windows" {
		for _, n := range []uintptr{10053, 10054} {
			allowed[socketReason(syscall.Errno(n))] = true
		}
	}
	for i, line := range lines {
		prefix := "unhealthy: URL " + strconv.Itoa(i+1) + ": "
		if reason, ok := strings.CutPrefix(line, prefix); !ok || !allowed[reason] {
			t.Errorf("line %d = %q, want %q and one of the reasons a malformed answer gives", i+1, line, prefix+"<reason>")
		}
	}
}

// TestMain_noSourceReachesTheChildOutput is the absence matrix observed on the
// process's own output rather than on a writer the test holds: every source
// the probe meets plants its own marker, and each case asserts the child's
// whole output. The refused connection's reason is the operating system's own
// text, so that case takes it from the dial that established its premise.
func TestMain_noSourceReachesTheChildOutput(t *testing.T) {
	const (
		unavailable = "unhealthy: URL 1: answered 503 Service Unavailable\n"
		failed      = "unhealthy: URL 1: the request failed\n"
	)
	tests := []struct {
		name   string
		setup  func(t *testing.T) (target, want string)
		absent []string
	}{
		{
			name: "the target the caller wrote",
			setup: func(t *testing.T) (string, string) {
				srv := statusServer(t, http.StatusServiceUnavailable)
				return srv.URL + "/" + markerTarget + "?token=" + markerTarget, unavailable
			},
			absent: []string{markerTarget},
		},
		{
			name: "the peer's reason phrase",
			setup: func(t *testing.T) (string, string) {
				return phraseServer(t, markerPhrase).URL + "/healthz", unavailable
			},
			absent: []string{markerPhrase},
		},
		{
			name: "a response header",
			setup: func(t *testing.T) (string, string) {
				return headerServer(t, markerHeader).URL + "/healthz", unavailable
			},
			absent: []string{markerHeader},
		},
		{
			name: "the response body",
			setup: func(t *testing.T) (string, string) {
				return bodyServer(t, markerBody).URL + "/healthz", unavailable
			},
			absent: []string{markerBody},
		},
		{
			name: "a malformed Location",
			setup: func(t *testing.T) (string, string) {
				return locationServer(t, "://"+markerLocation).URL + "/old", failed
			},
			absent: []string{markerLocation},
		},
		{
			name: "a refused connection's remote address",
			setup: func(t *testing.T) (string, string) {
				port, reason := refusedPort(t)
				return "http://127.0.0.1:" + port + "/" + markerTarget, "unhealthy: URL 1: " + reason + "\n"
			},
			absent: []string{markerTarget},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			target, want := tc.setup(t)
			code, out := runMain(t, "-timeout", "4s", target)
			if code != 1 {
				t.Fatalf("exit code = %d, want 1; output: %s", code, out)
			}
			if out != want {
				t.Errorf("output = %q, want %q", out, want)
			}
			for _, value := range withPort(t, target, tc.absent) {
				if strings.Contains(out, value) {
					t.Errorf("output = %q carries %q", out, value)
				}
			}
		})
	}
}

// TestMain_certificateNameNeverReachesTheChildOutput is the certificate source
// through the binary. The child trusts the test CA through SSL_CERT_FILE, so
// verification fails on the name alone and the error names the certificate's
// own, which a control client confirms before the child runs.
func TestMain_certificateNameNeverReachesTheChildOutput(t *testing.T) {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" || runtime.GOOS == "ios" || runtime.GOOS == "plan9" {
		t.Skipf("%s verifies against a store SSL_CERT_FILE does not replace", runtime.GOOS)
	}
	ca := newTestCA(t)
	srv := ca.mismatchedServer(t, markerCert+".invalid")
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	target := "https://localhost:" + port + "/healthz"
	control := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: ca.pool}}}
	if resp, err := control.Get(target); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("premise: GET %s succeeded, want a verification failure", target)
	} else if !strings.Contains(err.Error(), markerCert) {
		t.Fatalf("premise: GET %s error = %v, want it to carry %q", target, err, markerCert)
	}

	code, stdout, stderr := runMainStreams(t, []string{"SSL_CERT_FILE=" + ca.pemFile(t), "SSL_CERT_DIR=" + t.TempDir()}, "-timeout", "4s", target)
	if code != 1 {
		t.Errorf("exit code = %d, want 1; stderr: %s", code, stderr)
	}
	if want := "unhealthy: URL 1: the request failed\n"; stdout+stderr != want {
		t.Errorf("output = %q, want %q", stdout+stderr, want)
	}
	for _, absent := range []string{markerCert, port} {
		if strings.Contains(stdout+stderr, absent) {
			t.Errorf("output = %q carries %q", stdout+stderr, absent)
		}
	}
}

// withPort adds target's port to absent, since the port is a part of the
// target like any other. It parses the URL, because net.SplitHostPort reads
// everything after the last colon as the port, path included.
func withPort(t *testing.T, target string, absent []string) []string {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatalf("test target %q does not parse: %v", target, err)
	}
	if u.Port() == "" {
		return absent
	}
	return append(append([]string{}, absent...), u.Port())
}

// safeBuffer is a writer the probed handler's goroutine and the test can both
// reach, since the server may still log after the check returns.
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// statusServer answers every request with status.
func statusServer(t *testing.T, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// phraseServer answers 503 with marker as the status line's reason phrase,
// which needs the connection itself.
func phraseServer(t *testing.T, marker string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("ResponseWriter = %T, want an http.Hijacker", w)
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			t.Errorf("Hijack() error = %v", err)
			return
		}
		defer func() { _ = conn.Close() }()
		if _, err := buf.WriteString("HTTP/1.1 503 " + marker + "\r\nContent-Length: 0\r\n\r\n"); err != nil {
			t.Errorf("write status line error = %v", err)
			return
		}
		if err := buf.Flush(); err != nil {
			t.Errorf("flush error = %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// headerServer answers 503 with marker in a response header.
func headerServer(t *testing.T, marker string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Probe-Leak", marker)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// bodyServer answers 503 with marker as the whole body.
func bodyServer(t *testing.T, marker string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, marker)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// locationServer answers 302 with location in the Location header, which the
// client quotes in the error it returns when it cannot parse it.
func locationServer(t *testing.T, location string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// testCA issues the certificate of the TLS fixture. A client that trusts it
// fails verification on the name alone, and Go's HostnameError lists the
// certificate's names in its text.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "probe test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &testCA{cert: cert, key: key, pool: pool}
}

// pemFile writes the CA certificate as a PEM bundle and returns its path.
func (ca *testCA) pemFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// mismatchedServer serves TLS on loopback with a certificate the CA issued
// for name alone, so a client dialing localhost fails on the name.
func (ca *testCA) mismatchedServer(t *testing.T, name string) *httptest.Server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: name},
		DNSNames:     []string{name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	srv.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

// refusedPort returns a loopback port that refuses connections and the reason
// the probe gives for the refusal, for which this dial is the oracle. The port is the local end of a connection this test holds open,
// bound and not listening, so no other process can take it while the child
// runs.
func refusedPort(t *testing.T) (port, reason string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	peer, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	_, port, err = net.SplitHostPort(conn.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	probe, err := net.DialTimeout("tcp", "127.0.0.1:"+port, time.Second)
	if err == nil {
		_ = probe.Close()
		t.Fatalf("premise: port %s, bound and not listening, accepted a connection", port)
	}
	return port, socketReason(err)
}

// socketReason is the reason the package documents for a failed dial: the
// operating system's message joined into one line when the failure carries an
// errno, and the generic reason when it carries none, as on Plan 9, whose
// network errors are text.
func socketReason(err error) string {
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return strings.Join(strings.Fields(errno.Error()), " ")
	}
	return "the request failed"
}
