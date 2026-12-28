package process

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/unpack/internal/seal"
)

func TestMain(m *testing.M) {
	switch os.Args[0] {
	case "copy":
		if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	case "exit":
		code, _ := strconv.Atoi(os.Args[1])
		os.Exit(code)
	case "lingers": // closes its output and stays
		_ = os.Stdout.Close()
		time.Sleep(time.Hour)
	case "leaves": // ends well and leaves another program behind, which holds the output open
		c := exec.Command("/proc/self/exe")
		c.Args, c.Stdout = []string{"lingers on"}, os.Stdout
		if c.Start() != nil {
			os.Exit(1)
		}
		_, _ = os.Stdout.WriteString(strconv.Itoa(c.Process.Pid))
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	case "leaves its words": // ends well and leaves another program behind, which holds its standard error open
		c := exec.Command("/proc/self/exe")
		c.Args, c.Stderr = []string{"lingers on"}, os.Stderr
		if c.Start() != nil {
			os.Exit(1)
		}
		os.Exit(0)
	case "lingers on":
		time.Sleep(time.Hour)
	case "killed":
		s := syscall.SIGKILL
		if len(os.Args) > 1 {
			s = syscall.SIGHUP
		}
		_ = syscall.Kill(os.Getpid(), s)
		time.Sleep(time.Hour)
	case "gives up":
		_, _ = os.Stderr.WriteString(os.Args[1])
		os.Exit(2)
	case "greedy":
		greedy(os.Args[1])
	}
	os.Exit(m.Run())
}

func self(args ...string) Program { return Program{Path: "/proc/self/exe", Args: args} }

func run(ctx context.Context, in io.Reader, args ...string) ([]byte, error) {
	p, err := Start(ctx, self(args...), in)
	if err != nil {
		return nil, err
	}
	out, err := io.ReadAll(p)
	return out, errors.Join(err, p.Close())
}

func TestStart_Copies(t *testing.T) {
	t.Parallel()
	want := bytes.Repeat([]byte("more than a pipe holds\n"), 50_000)
	if got, err := run(t.Context(), bytes.NewReader(want), "copy"); err != nil || !bytes.Equal(got, want) {
		t.Errorf("copy = %d bytes, %v; want %d", len(got), err, len(want))
	}
}

// TestStart_InputLeft pins that a program which ends well without reading its input has not done its work, also when
// the input fits into the pipe.
func TestStart_InputLeft(t *testing.T) {
	t.Parallel()
	for _, n := range []int{1, 1 << 20} {
		if _, err := run(t.Context(), bytes.NewReader(make([]byte, n)), "exit", "0"); err == nil {
			t.Errorf("%d bytes unread = nil, want an error", n)
		}
	}
	if _, err := run(t.Context(), strings.NewReader(""), "exit", "0"); err != nil {
		t.Errorf("no input = %v, want nil", err)
	}
	_, err := run(t.Context(), strings.NewReader(""), "exit", "7")
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 7 {
		t.Errorf("exit 7 = %v, want it named", err)
	}
}

// TestStart_LeavesNothing pins that what a program started ends with it.
func TestStart_LeavesNothing(t *testing.T) {
	t.Parallel()
	out, err := run(t.Context(), strings.NewReader("x"), "leaves")
	if err != nil {
		t.Fatalf("leaves = %v, want nil", err)
	}
	pid, err := strconv.Atoi(string(out))
	if err != nil {
		t.Fatal(err)
	}
	for range 200 {
		if gone(pid) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Errorf("program %d still runs", pid)
}

// gone reports whether pid runs no more; a program that has ended and waits for its parent is gone too.
func gone(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	_, state, _ := bytes.Cut(b, []byte(") "))
	return bytes.HasPrefix(state, []byte("Z"))
}

// TestStart_Ends pins the two ways to stop a program that does not end by itself.
func TestStart_Ends(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	p, err := Start(ctx, self("lingers on"), strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(20*time.Millisecond, cancel)
	if _, err := io.ReadAll(p); err == nil {
		t.Error("a program ended by its context = nil, want an error")
	}
	p, err = Start(t.Context(), self("lingers"), strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err == nil {
		t.Error("Close of a running program = nil, want the way it ended")
	}
	if err := p.Close(); err != nil {
		t.Errorf("a second Close = %v, want nil", err)
	}
}

// held is a source whose Read waits until it is let go.
type held struct{ begun, let chan struct{} }

func (h held) Read([]byte) (int, error) {
	close(h.begun)
	<-h.let
	return 0, io.EOF
}

// TestStart_CloseWaitsForTheSource pins that Close returns only when the source is not read any more.
func TestStart_CloseWaitsForTheSource(t *testing.T) {
	t.Parallel()
	src := held{begun: make(chan struct{}), let: make(chan struct{})}
	p, err := Start(t.Context(), self("copy"), src)
	if err != nil {
		t.Fatal(err)
	}
	<-src.begun
	closed := make(chan struct{})
	go func() {
		_ = p.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Error("Close returned while the source was being read")
	case <-time.After(100 * time.Millisecond):
	}
	close(src.let)
	<-closed
}

func TestStart_NoSuchProgram(t *testing.T) {
	t.Parallel()
	want := seal.ProgramError{Errno: syscall.ENOENT}
	if _, err := Start(t.Context(), Program{Path: "/nonexistent", Args: []string{"x"}}, strings.NewReader("")); err != want { //nolint:errorlint // the value itself, by contract
		t.Errorf("Start = %#v, want %#v", err, want)
	}
}

// TestStart_EndedFromOutside pins which ends of a program say nothing about its input.
func TestStart_EndedFromOutside(t *testing.T) {
	t.Parallel()
	const thread = "runtime: failed to create new OS thread (have 2 already; errno=11)\nfatal error: newosproc\n"
	for name, tc := range map[string]struct {
		want error
		args []string
	}{
		"killed":     {seal.ProgramError{Ended: true}, []string{"killed"}},
		"hung up":    {seal.ProgramError{Ended: true}, []string{"killed", "hup"}},
		"no thread":  {seal.ProgramError{}, []string{"gives up", thread}},
		"no pthread": {seal.ProgramError{}, []string{"gives up", "runtime/cgo: pthread_create failed: Resource temporarily unavailable\n"}},
		"not loaded": {seal.ProgramError{}, []string{"exit", "127"}},
		"many words": {nil, []string{"gives up", strings.Repeat("words ", 100_000/6) + thread}},
	} {
		p := self(tc.args...)
		p.Go = true
		r, err := Start(t.Context(), p, strings.NewReader(""))
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.ReadAll(r)
		if exit, ok := errors.AsType[*exec.ExitError](err); tc.want == nil && ok && exit.ExitCode() == 2 {
			continue
		}
		if err != tc.want { //nolint:errorlint // the value itself, by contract
			t.Errorf("%s: ReadAll = %#v, want %#v", name, err, tc.want)
		}
	}
}

// TestStart_WordsHeldOpen pins that a program which ended well did its work, whoever still holds its standard error.
func TestStart_WordsHeldOpen(t *testing.T) {
	t.Parallel()
	p := self("leaves its words")
	p.Go = true
	r, err := Start(t.Context(), p, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(r); err != nil {
		t.Errorf("ReadAll = %v, want nil", err)
	}
}

// greedy waits for its input's end, so for its bounds, and takes what they do not allow.
func greedy(what string) {
	_, _ = io.Copy(os.Stdout, os.Stdin)
	var all [][]byte
	for i := 0; what == "time" || i < 64; i++ {
		if what == "memory" {
			all = append(all, bytes.Repeat([]byte{1}, 16<<20))
		}
	}
	os.Exit(len(all) & 1)
}

// TestStart_Bounds pins that the system ends a program that takes too much time or memory.
func TestStart_Bounds(t *testing.T) {
	t.Parallel()
	for what, b := range map[string]Bounds{"time": {Seconds: 1}, "memory": {Memory: 256 << 20}} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			if Raced && what == "memory" {
				t.Skip("a program with the race detector takes more than any bound before it begins")
			}
			p := self("greedy", what)
			p.Bounds = b
			r, err := Start(t.Context(), p, strings.NewReader("begun"))
			if err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			out, err := io.ReadAll(r)
			if string(out) != "begun" || err == nil || (err == seal.ErrTime) != (what == "time") { //nolint:errorlint // the value itself, by contract
				t.Errorf("ReadAll = %q, %v; want the program ended for its %s after it began", out, err, what)
			}
			if took := time.Since(began); took > 30*time.Second {
				t.Errorf("it went on for %v", took)
			}
		})
	}
}

// TestBounds_Set pins that a bound that stands is lowered and never raised.
func TestBounds_Set(t *testing.T) {
	t.Parallel()
	c := exec.CommandContext(t.Context(), "/proc/self/exe")
	c.Args = []string{"lingers on"}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = c.Process.Kill(), c.Wait() }()
	for _, step := range []struct{ set, want uint64 }{{1 << 32, 1 << 32}, {1 << 33, 1 << 32}, {0, 1 << 32}, {1 << 31, 1 << 31}} {
		err := Bounds{Seconds: step.set, Memory: step.set}.set(c.Process.Pid)
		for _, resource := range []int{syscall.RLIMIT_CPU, syscall.RLIMIT_DATA} {
			var l syscall.Rlimit
			lerr := prlimit(c.Process.Pid, resource, nil, &l)
			want := syscall.Rlimit{Cur: step.want, Max: step.want}
			if err != nil || lerr != nil || l != want {
				t.Errorf("set(%d) = %v; resource %d = %+v, %v; want %+v", step.set, err, resource, l, lerr, want)
			}
		}
	}
	if err := (Bounds{Seconds: 1}).set(1 << 30); !errors.Is(err, syscall.ESRCH) { // above every process
		t.Errorf("set of no process = %v, want ESRCH", err)
	}
}
