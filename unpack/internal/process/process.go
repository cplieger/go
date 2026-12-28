// Package process runs a program that turns one stream into another.
package process

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"github.com/cplieger/go/unpack/internal/seal"
)

// Program is what to start: the program at Path with Args, the first of which is its own name, and exactly Env.
type Program struct {
	Path      string
	Args, Env []string
	Used      *time.Duration // gets the time of the processor it took, unless nil
	Bounds    Bounds
	Go        bool // it is a Go program, whose runtime says why it gave up
}

// Start runs p fed from in. The result reads its output, and a Read answers io.EOF only when the program exited with 0
// and has read all of in, and else its *exec.ExitError or another failure. What it writes to its standard error is
// dropped. The program is bounded before it gets the first byte of in. An error of Start is a [seal.ProgramError], and so
// is the end of a program that says nothing about in.
//
// Close and the end of ctx kill the program. Once a Read has ended or Close has returned, the program is gone with
// whatever it started, and in is not read any more; what may still block is a Read of in itself.
func Start(ctx context.Context, p Program, in io.Reader) (io.ReadCloser, error) {
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, seal.NotStarted(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_, _ = inR.Close(), inW.Close()
		return nil, seal.NotStarted(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, p.Path) //nolint:gosec // the caller names the program; no part of the input reaches the arguments
	cmd.Args, cmd.Stdin, cmd.Stdout = p.Args, inR, outW
	cmd.Env = append([]string{}, p.Env...) // never nil: exec reads a nil Env as the app's own environment
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	said := &head{}
	if p.Go {
		cmd.Stderr, cmd.WaitDelay = said, time.Second
	}
	if err = cmd.Start(); err == nil {
		pid := cmd.Process.Pid
		// A machine without memory looks at this program before the app. The bounds hold where the system refuses this.
		_ = os.WriteFile("/proc/"+strconv.Itoa(pid)+"/oom_score_adj", []byte("1000"), 0o600)
		if err = p.Bounds.set(pid); err != nil {
			_, _ = cmd.Cancel(), cmd.Wait()
		}
	}
	_ = outW.Close() // the program has its own
	if err != nil {
		cancel()
		_, _, _ = inR.Close(), inW.Close(), outR.Close()
		return nil, seal.NotStarted(err)
	}
	r := &running{out: outR, cancel: cancel, ended: make(chan error, 1)}
	fed := make(chan error, 1)
	go func() {
		_, err := io.Copy(inW, in)
		_ = inW.Close()
		fed <- err
	}()
	go func() {
		err := cmd.Wait()
		if p.Used != nil {
			*p.Used += cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()
		}
		err = p.end(err, said.b)
		_ = cmd.Cancel()         // what it started
		_ = inW.Close()          // a feeder that still writes fails now
		err = cmp.Or(err, <-fed) //nolint:errorlint // the first of the two that is there
		if left(inR) && err == nil {
			err = errLeft
		}
		_ = inR.Close()
		r.ended <- err
	}()
	return r, nil
}

// noThread is how Go's runtime says that the system lets it start no thread more, without and with cgo; it ends as at a
// fault of the program.
var noThread = [][]byte{[]byte("runtime: failed to create new OS thread"), []byte("runtime/cgo: pthread_create failed")}

// notLoaded is the exit code of the system's loader for a program whose libraries it cannot load.
const notLoaded = 127

// end is err, with which p ended, or what it means: [seal.ErrTime] when the system ended p for the time it took, and a
// [seal.ProgramError] when the end says nothing about the input, since a machine without memory kills, and so may a
// person. A signal that p raised by a fault of its own stays what it is.
func (p Program) end(err error, said []byte) error {
	if err == exec.ErrWaitDelay { //nolint:errorlint // Wait answers the sentinel itself
		return nil // it ended well, and something else holds its standard error open
	}
	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		return err
	}
	status, _ := exit.Sys().(syscall.WaitStatus)
	switch {
	case exit.ExitCode() == notLoaded, bytes.Contains(said, noThread[0]), bytes.Contains(said, noThread[1]):
		return seal.ProgramError{}
	case !status.Signaled():
		return err
	}
	switch status.Signal() {
	case syscall.SIGSEGV, syscall.SIGBUS, syscall.SIGILL, syscall.SIGFPE, syscall.SIGABRT:
		return err
	}
	// The system counts the time of a bound a little differently than the one it tells here.
	if used := exit.UserTime() + exit.SystemTime(); p.Bounds.Seconds > 0 && used.Seconds() > 0.9*float64(p.Bounds.Seconds) {
		return seal.ErrTime
	}
	return seal.ProgramError{Ended: true}
}

// head keeps the first KiB written to it.
type head struct{ b []byte }

func (h *head) Write(p []byte) (int, error) {
	h.b = append(h.b, p[:min(len(p), 1024-len(h.b))]...)
	return len(p), nil
}

var errLeft = errors.New("the program ended before it had read its input")

// left reports whether the pipe still holds a byte. Nobody writes to it any more, so the Read does not wait.
func left(r *os.File) bool {
	n, _ := r.Read(make([]byte, 1))
	return n > 0
}

type running struct {
	out    *os.File
	cancel context.CancelFunc
	ended  chan error
	done   bool
}

// lingering is how long a program may go on once it has closed its output.
const lingering = 10 * time.Second

func (r *running) Read(b []byte) (int, error) {
	n, err := r.out.Read(b)
	if err == nil {
		return n, nil
	}
	defer time.AfterFunc(lingering, r.cancel).Stop()
	return n, cmp.Or(r.wait(), err)
}

func (r *running) wait() error {
	err := <-r.ended
	r.cancel()
	_ = r.out.Close()
	r.done = true
	return err
}

func (r *running) Close() error {
	if r.done {
		return nil
	}
	r.cancel()
	return r.wait()
}
