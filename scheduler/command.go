package scheduler

import (
	"context"
	"errors"
	"io"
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
// a clean exit, a failed exit or a cancel. errors.Unwrap on that error answers
// the rest of Wait's error, nil for a clean exit.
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

	Env []string

	grace time.Duration
}

// CommandRunner builds a Command for a context and an argument vector, so a
// test can inject a fake. NewCommandRunner returns the production one.
type CommandRunner func(ctx context.Context, name string, args ...string) *Command

// NewCommandRunner returns a CommandRunner whose Command starts the child in
// its own process group. When the context ends while the child runs, the
// whole group gets SIGTERM, then SIGKILL once grace has passed. After the
// child exits, Wait stops whatever is left in the group the same way, so a
// background grandchild cannot outlive its job. A non-positive grace uses
// DefaultGrace.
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
		// os/exec still kills a leader that outlives the grace and closes the
		// pipes a leftover holds; the group SIGKILL is Wait's.
		cmd.WaitDelay = grace
		return c
	}
}

// Start starts the child in a new process group whose id is its pid.
func (c *Command) Start() error {
	c.cmd.Stdin, c.cmd.Stdout, c.cmd.Stderr, c.cmd.Env = c.Stdin, c.Stdout, c.Stderr, c.Env
	return c.cmd.Start()
}

// Wait waits for the child, then stops what is left of its group: SIGTERM,
// then SIGKILL once the grace since the context's SIGTERM, or since the exit,
// has passed. It returns within two graces of the exit or of the context's
// SIGTERM; a leftover holding a pipe the Command copies adds one grace when
// the context did not end first. The error is the child's own, joined with the
// context's error only when its SIGTERM reached the group, and it matches
// ErrGroupSurvived whenever the group outlived the stop.
func (c *Command) Wait() error {
	if c.cmd.Process == nil || c.cmd.ProcessState != nil {
		// Not started, or waited: os/exec's error, and no group of ours to
		// signal, since a gone group's id can belong to another one by now.
		return c.cmd.Wait()
	}
	err := c.cmd.Wait()
	if ctxErr := c.ctxErr(); !c.stopped.IsZero() && !errors.Is(err, ctxErr) {
		err = errors.Join(err, ctxErr)
	}
	if !c.stopGroup() {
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
// reused while any member lives, and a member that died is no member.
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

// groupSurvivedError is Wait's error for a group that outlived its stop. It
// holds the child's error behind Unwrap and renders only ErrGroupSurvived.
type groupSurvivedError struct{ cause *cause }

func (*groupSurvivedError) Error() string { return ErrGroupSurvived.Error() }

func (e *groupSurvivedError) Unwrap() error { return causeOf(e.cause) }

func (*groupSurvivedError) Is(target error) bool { return target == ErrGroupSurvived }
