// Package process runs a program that turns one stream into another.
package process

import (
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/cplieger/go/unpack/internal/seal"
)

// Program is what to start: the program at Path with Args, the first of which is its own name, and exactly Env.
type Program struct {
	Path      string
	Args, Env []string
	Bounds    Bounds
}

// Start runs p fed from in. The result reads its output, and a Read answers io.EOF only when the program exited with 0
// and has read all of in, and else its *exec.ExitError or another failure. What it writes to its standard error is
// dropped. The program is bounded before it gets the first byte of in. An error of Start is a [seal.StartError].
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
	if err = cmd.Start(); err == nil {
		if err = p.Bounds.set(cmd.Process.Pid); err != nil {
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
