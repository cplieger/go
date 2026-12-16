package scheduler

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// DefaultGrace is the grace the scheduling apps use: a process group that got
// SIGTERM has this long to exit before it gets SIGKILL.
const DefaultGrace = 5 * time.Second

const groupPollInterval = 50 * time.Millisecond

// ErrGroupSurvived is matched by Wait's error whenever the child's process
// group is still there one grace after its SIGKILL, whatever ended the child:
// a clean exit, a failed exit or a cancel. errors.Unwrap on that error returns
// the error it wraps, the one Wait describes, nil when there is none.
var ErrGroupSurvived = errors.New("scheduler: process group survived its stop")

// Command is one child process a CommandRunner built. The child leads its own
// process group, and the Command stops that whole group when its context ends
// and again once the child has exited. Set Stdin, Stdout, Stderr and Env as on
// an exec.Cmd before Start. A zero Command is not usable, and a Command is not
// safe for concurrent use.
type Command struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer

	// stopped is when the cancel's SIGTERM reached a live group, zero when it
	// did not. os/exec runs cancel before it hands the context result to Wait,
	// so Wait reads it without a lock.
	stopped time.Time
	cmd     *exec.Cmd
	ctxErr  func() error
	copies  chan error

	Env []string
	// pipeEnds are the Command's own ends of the pipes it copies through.
	pipeEnds []*os.File

	grace time.Duration
}

// CommandRunner builds a Command for a context and an argument vector, so a
// test can inject a fake. NewCommandRunner returns the production one.
type CommandRunner func(ctx context.Context, name string, args ...string) *Command

// NewCommandRunner returns a CommandRunner whose Command starts the child in
// its own process group. When the context ends while the child runs, the
// whole group gets SIGTERM, then SIGKILL once grace has passed. After the
// child exits, Wait stops whatever is left in the group the same way, so a
// background grandchild that stays in the group cannot outlive its job. A
// non-positive grace uses DefaultGrace.
func NewCommandRunner(grace time.Duration) CommandRunner {
	if grace <= 0 {
		grace = DefaultGrace
	}
	return func(ctx context.Context, name string, args ...string) *Command {
		// #nosec G204 -- name and args are consumer-supplied (operator config),
		// not an untrusted boundary; this is a generic subprocess runner.
		cmd := exec.CommandContext(ctx, name, args...)
		c := &Command{cmd: cmd, ctxErr: ctx.Err, grace: grace}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = c.cancel
		// os/exec SIGKILLs a leader that ignores the cancel's SIGTERM; Wait's
		// group stop runs only once the leader is reaped.
		cmd.WaitDelay = grace
		return c
	}
}

// Start starts the child in a new process group whose id is its pid. A
// failure other than the context's own end is an *Error naming no path,
// since the path os/exec resolved through PATH is not yours. Its cause is the
// errno, or os/exec's *exec.Error naming the executable as you passed it, so
// errors.Is matches exec.ErrNotFound for a command not found and exec.ErrDot
// for one found only through a relative PATH entry.
func (c *Command) Start() error {
	var p pipes
	// The child holds its own copies of its ends once it started.
	defer func() { closeFiles(p.childEnds) }()
	var err error
	c.cmd.Env = c.Env
	if c.cmd.Stdin, err = p.in(c.Stdin); err == nil {
		if c.cmd.Stdout, err = p.out(c.Stdout); err == nil {
			c.cmd.Stderr = c.cmd.Stdout
			if !sameWriter(c.Stderr, c.Stdout) {
				c.cmd.Stderr, err = p.out(c.Stderr)
			}
		}
	}
	if err == nil {
		err = c.cmd.Start()
	}
	if err != nil {
		closeFiles(p.parentEnds)
		return startFault(err)
	}
	c.pipeEnds, c.copies = p.parentEnds, make(chan error, len(p.copies))
	for _, copyStream := range p.copies {
		go func() { c.copies <- copyStream() }()
	}
	return nil
}

// Wait reaps the child, then stops the rest of its group: SIGTERM, then SIGKILL
// one grace after the context's SIGTERM or the exit. It returns within two
// graces of that, except while a copy is in your Read or Write. Its error is
// what [exec.Cmd.Wait] returns for the child and its copied streams, joined
// with the context's error only when the context's SIGTERM reached a live
// group. When the group outlived its SIGKILL, that error is wrapped in one
// that matches ErrGroupSurvived.
func (c *Command) Wait() error {
	if c.cmd.Process == nil || c.cmd.ProcessState != nil {
		// Not started, or waited: os/exec's error, and no group of ours to
		// signal, since a gone group's id can belong to another one by now.
		return c.cmd.Wait()
	}
	err := c.cmd.Wait()
	from := time.Now()
	if ctxErr := c.ctxErr(); !c.stopped.IsZero() && !errors.Is(err, ctxErr) {
		err = fmt.Errorf("%w: %w", ctxErr, err)
	}
	if !c.stopped.IsZero() {
		from = c.stopped
	}
	gone := c.stopGroup()
	if copyErr := c.drain(from.Add(2 * c.grace)); err == nil {
		err = copyErr
	}
	if !gone {
		return &groupSurvivedError{cause: holdCause(err)}
	}
	return err
}

// Run starts the child and waits for it, as Start then Wait.
func (c *Command) Run() error {
	if err := c.Start(); err != nil {
		return err
	}
	return c.Wait()
}

// ExitCode answers the child's exit code, -1 before it exited or when a
// signal ended it.
func (c *Command) ExitCode() int { return c.cmd.ProcessState.ExitCode() }

// cancel is the exec.Cmd's Cancel. os.ErrProcessDone tells os/exec the group
// is gone, so it adds no context error.
func (c *Command) cancel() error {
	err := syscall.Kill(-c.cmd.Process.Pid, syscall.SIGTERM)
	if groupGone(err) {
		return os.ErrProcessDone
	}
	if err == nil {
		c.stopped = time.Now()
	}
	return err
}

// stopGroup stops what is left of the reaped child's group and reports whether
// the group is gone. The id still names this group: a process group id is not
// reused while any member remains, a zombie included until it is reaped, and
// the stop ends at the first ESRCH.
func (c *Command) stopGroup() bool {
	pgid := c.cmd.Process.Pid
	killAt := c.stopped.Add(c.grace)
	if c.stopped.IsZero() {
		if groupGone(syscall.Kill(-pgid, syscall.SIGTERM)) {
			return true
		}
		killAt = time.Now().Add(c.grace)
	}
	if awaitGroupGone(pgid, killAt) || groupGone(syscall.Kill(-pgid, syscall.SIGKILL)) {
		return true
	}
	return awaitGroupGone(pgid, time.Now().Add(c.grace))
}

// drain waits for the copies, at most one grace and not past last, then
// closes the Command's pipe ends. It runs after stopGroup, so a copy still
// running then waits on a process the stop did not end, one that left the
// group or one that survived it, or on the caller's reader or writer; that
// answers exec.ErrWaitDelay.
func (c *Command) drain(last time.Time) error {
	if cap(c.copies) == 0 {
		return nil
	}
	defer closeFiles(c.pipeEnds)
	if by := time.Now().Add(c.grace); by.Before(last) {
		last = by
	}
	deadline := time.NewTimer(time.Until(last))
	defer deadline.Stop()
	var err error
	late := false
	for left := cap(c.copies); left > 0; {
		select {
		case copyErr := <-c.copies:
			left--
			err = cmp.Or(err, copyErr)
		case <-deadline.C:
			// A survived group's stop leaves last already past, so the timer
			// races copies that finished in time; those are not late.
			for ; left > 0 && len(c.copies) > 0; left-- {
				err = cmp.Or(err, <-c.copies)
			}
			if left > 0 {
				// A copy error from here on comes from this close.
				late = true
				closeFiles(c.pipeEnds)
			}
		}
	}
	if late {
		return exec.ErrWaitDelay
	}
	return err
}

// awaitGroupGone polls the group until it is gone or until has passed, and
// reports whether it is gone. A zombie member keeps the group.
func awaitGroupGone(pgid int, until time.Time) bool {
	poll := time.NewTicker(groupPollInterval)
	defer poll.Stop()
	deadline := time.NewTimer(time.Until(until))
	defer deadline.Stop()
	for !groupGone(syscall.Kill(-pgid, 0)) {
		select {
		case <-poll.C:
		case <-deadline.C:
			return groupGone(syscall.Kill(-pgid, 0))
		}
	}
	return true
}

func groupGone(err error) bool { return errors.Is(err, syscall.ESRCH) }

// pipes collects the pipes a Command copies a stream through, so the group
// stop can run before the copies are drained: os/exec's own copies would
// make exec.Cmd.Wait wait for them first.
type pipes struct {
	childEnds  []*os.File
	parentEnds []*os.File
	copies     []func() error
}

// in answers what the child reads for r: r itself when it is nil or an
// *os.File, the read end of a pipe the Command copies r into otherwise.
func (p *pipes) in(r io.Reader) (io.Reader, error) {
	if _, ok := r.(*os.File); ok || r == nil {
		return r, nil
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	p.childEnds, p.parentEnds = append(p.childEnds, pr), append(p.parentEnds, pw)
	p.copies = append(p.copies, func() error {
		_, err := io.Copy(pw, r)
		if pathErr, ok := errors.AsType[*fs.PathError](err); ok && pathErr.Op == "write" && errors.Is(err, syscall.EPIPE) {
			// The child need not read all of its input.
			err = nil
		}
		if closeErr := pw.Close(); err == nil {
			err = closeErr
		}
		return err
	})
	return pr, nil
}

// out answers where the child writes for w: w itself when it is nil or an
// *os.File, the write end of a pipe the Command copies into w otherwise.
func (p *pipes) out(w io.Writer) (io.Writer, error) {
	if _, ok := w.(*os.File); ok || w == nil {
		return w, nil
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	p.childEnds, p.parentEnds = append(p.childEnds, pw), append(p.parentEnds, pr)
	p.copies = append(p.copies, func() error {
		_, err := io.Copy(w, pr)
		// A writer that failed must not leave the child blocked on a full pipe.
		_ = pr.Close()
		return err
	})
	return pw, nil
}

// sameWriter reports whether a and b are one writer, so Stdout and Stderr
// share one pipe and one copy, as os/exec does. Comparing two values of one
// uncomparable type panics, and such values are not the same writer.
func sameWriter(a, b io.Writer) (same bool) {
	defer func() {
		if recover() != nil {
			same = false
		}
	}()
	return a == b
}

func closeFiles(files []*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}

// groupSurvivedError is Wait's error for a group that outlived its stop. It
// holds the rest of Wait's error behind Unwrap and renders ErrGroupSurvived,
// then that error when there is one.
type groupSurvivedError struct{ cause *cause }

func (e *groupSurvivedError) Error() string {
	if err := causeOf(e.cause); err != nil {
		return ErrGroupSurvived.Error() + ": " + err.Error()
	}
	return ErrGroupSurvived.Error()
}

func (e *groupSurvivedError) Unwrap() error { return causeOf(e.cause) }

func (*groupSurvivedError) Is(target error) bool { return target == ErrGroupSurvived }
