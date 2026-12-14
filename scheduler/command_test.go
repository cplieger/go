package scheduler

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestNewCommandRunnerConstruction(t *testing.T) {
	t.Parallel()
	c := NewCommandRunner(9*time.Second)(t.Context(), "echo", "hi", "there")
	if c.cmd.WaitDelay != 9*time.Second || c.grace != 9*time.Second {
		t.Errorf("WaitDelay = %s, grace = %s, want 9s for both", c.cmd.WaitDelay, c.grace)
	}
	if c.cmd.Cancel == nil {
		t.Error("Cancel is nil, want the group SIGTERM")
	}
	if c.cmd.SysProcAttr == nil || !c.cmd.SysProcAttr.Setpgid {
		t.Error("Setpgid is not set, want the child to lead its own process group")
	}
	if args := c.cmd.Args; len(args) != 3 || args[1] != "hi" || args[2] != "there" {
		t.Errorf("Args = %v, want the verbatim [echo hi there]", args)
	}
}

func TestNewCommandRunnerDefaultGrace(t *testing.T) {
	t.Parallel()
	c := NewCommandRunner(0)(t.Context(), "echo")
	if c.cmd.WaitDelay != DefaultGrace || c.grace != DefaultGrace {
		t.Errorf("WaitDelay = %s, grace = %s, want DefaultGrace %s", c.cmd.WaitDelay, c.grace, DefaultGrace)
	}
}

func TestNewCommandRunnerRuns(t *testing.T) {
	t.Parallel()
	c := NewCommandRunner(DefaultGrace)(t.Context(), "true")
	if err := c.Run(); err != nil {
		t.Errorf("running `true` = %v, want nil", err)
	}
	if code := c.ExitCode(); code != 0 {
		t.Errorf("ExitCode = %d, want 0", code)
	}
}

func TestNewCommandRunnerCancelSendsSIGTERM(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	ready := filepath.Join(t.TempDir(), "ready")
	// Exit 42 is reachable only through the trap, so it proves SIGTERM and not
	// SIGKILL; the ready file is written after the trap is installed.
	c := NewCommandRunner(2*time.Second)(ctx, "sh", "-c",
		`trap 'exit 42' TERM; : > "$1"; sleep 30 & wait`, "sh", ready)
	if err := c.Start(); err != nil {
		t.Fatalf("Start = %v", err)
	}
	waitForFile(t, ready)
	cancel()

	err := c.Wait()
	if exitErr, ok := errors.AsType[*exec.ExitError](err); !ok || exitErr.ExitCode() != 42 {
		t.Errorf("Wait = %v, want an *exec.ExitError with code 42 (the child caught SIGTERM)", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Wait = %v, want it to match context.Canceled", err)
	}
}

func TestCommandLeadsItsOwnProcessGroup(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	c := NewCommandRunner(DefaultGrace)(ctx, "sleep", "30")
	if err := c.Start(); err != nil {
		t.Fatalf("Start = %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = c.Wait()
	})

	pid := c.cmd.Process.Pid
	childPgid, err := syscall.Getpgid(pid)
	if err != nil {
		t.Fatalf("Getpgid(child) = %v", err)
	}
	ownPgid, err := syscall.Getpgid(os.Getpid())
	if err != nil {
		t.Fatalf("Getpgid(self) = %v", err)
	}
	if childPgid != pid {
		t.Errorf("child pgid = %d, want its own pid %d", childPgid, pid)
	}
	if childPgid == ownPgid {
		t.Errorf("child pgid = %d equals the test's own, want a group of its own", childPgid)
	}
}

func TestCommandCancelStopsAGrandchild(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	pidFile := filepath.Join(t.TempDir(), "grandchild")
	// The trap's wait returns before the grace only if the grandchild sleep got
	// the SIGTERM too, so a signal to the child alone ends it by SIGKILL
	// instead of exit 42.
	c := NewCommandRunner(2*time.Second)(ctx, "sh", "-c",
		`trap 'wait; exit 42' TERM; sleep 30 & echo $! > "$1.tmp"; mv "$1.tmp" "$1"; wait`, "sh", pidFile)
	if err := c.Start(); err != nil {
		t.Fatalf("Start = %v", err)
	}
	grandchild := readPid(t, pidFile)
	cancel()

	err := c.Wait()
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Wait = %v, want it to match context.Canceled", err)
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); !ok || exitErr.ExitCode() != 42 {
		t.Errorf("Wait = %v, want an *exec.ExitError with code 42 (the grandchild died of the SIGTERM)", err)
	}
	if err := syscall.Kill(grandchild, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("signal 0 to the grandchild = %v, want ESRCH: it outlived the cancel", err)
	}
}

func TestCommandCancelSignalsTheWholeGroup(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	c := startLeader(t, NewCommandRunner(DefaultGrace)(ctx, "sleep", "30"))
	member := joinGroup(t, c, "sleep", "30")
	cancel()

	if got := member.status(t); !got.Signaled() || got.Signal() != syscall.SIGTERM {
		t.Errorf("group member status = %v, want killed by SIGTERM", got)
	}
	if err := c.Wait(); !errors.Is(err, context.Canceled) {
		t.Errorf("Wait = %v, want it to match context.Canceled", err)
	}
}

func TestCommandCancelKillsATermIgnoringMember(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	c := startLeader(t, NewCommandRunner(300*time.Millisecond)(ctx, "sleep", "30"))
	member := joinTermIgnoring(t, c)
	cancel()

	err := c.Wait()
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrGroupSurvived) {
		t.Errorf("Wait = %v, want context.Canceled and not ErrGroupSurvived", err)
	}
	if got := member.status(t); !got.Signaled() || got.Signal() != syscall.SIGKILL {
		t.Errorf("group member status = %v, want killed by SIGKILL", got)
	}
}

func TestCommandExitStopsWhatIsLeft(t *testing.T) {
	t.Parallel()
	cases := []struct {
		join func(*testing.T, *Command) *groupMember
		name string
		want syscall.Signal
	}{
		{
			name: "a member that honours SIGTERM exits on it", want: syscall.SIGTERM,
			join: func(t *testing.T, c *Command) *groupMember { return joinGroup(t, c, "sleep", "30") },
		},
		{name: "a member that ignores SIGTERM gets SIGKILL", want: syscall.SIGKILL, join: joinTermIgnoring},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, release := startHeldLeader(t, NewCommandRunner(300*time.Millisecond)(t.Context(), "sh", "-c", "read _"))
			member := tc.join(t, c)
			release()

			if err := c.Wait(); err != nil {
				t.Errorf("Wait = %v, want nil: the leftover died before Wait returned", err)
			}
			if got := member.status(t); !got.Signaled() || got.Signal() != tc.want {
				t.Errorf("group member status = %v, want killed by %v", got, tc.want)
			}
		})
	}
}

func TestCommandGroupThatOutlivesTheStopIsAnError(t *testing.T) {
	t.Parallel()
	const grace = time.Second
	// Bound is Wait's documented limit, two graces from the exit or the
	// context's SIGTERM, plus slack under one grace, so one extra grace fails.
	const bound = 2*grace + 600*time.Millisecond
	cases := []struct {
		check  func(t *testing.T, rest error)
		name   string
		script string
		cancel bool
	}{
		{
			name: "after a clean exit the rest is nil", script: "read _",
			check: func(t *testing.T, rest error) {
				if rest != nil {
					t.Errorf("errors.Unwrap = %v, want nil for a clean exit", rest)
				}
			},
		},
		{
			name: "after a failed exit the exit error is kept", script: "read _; exit 3",
			check: func(t *testing.T, rest error) {
				if exitErr, ok := errors.AsType[*exec.ExitError](rest); !ok || exitErr.ExitCode() != 3 {
					t.Errorf("errors.Unwrap = %v, want an *exec.ExitError with code 3", rest)
				}
			},
		},
		{
			name: "after a cancel the context error is kept", script: "read _", cancel: true,
			check: func(t *testing.T, rest error) {
				if !errors.Is(rest, context.Canceled) {
					t.Errorf("errors.Unwrap = %v, want it to match context.Canceled", rest)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c, release := startHeldLeader(t, NewCommandRunner(grace)(ctx, "sh", "-c", tc.script))
			member := joinZombie(t, c)
			start := time.Now()
			if tc.cancel {
				cancel()
			} else {
				release()
			}

			err := c.Wait()
			elapsed := time.Since(start)
			member.reap(t)
			if elapsed < 2*grace || elapsed > bound {
				t.Errorf("Wait took %s, want between %s and %s", elapsed, 2*grace, bound)
			}
			if !errors.Is(err, ErrGroupSurvived) {
				t.Fatalf("Wait = %v, want it to match ErrGroupSurvived", err)
			}
			tc.check(t, errors.Unwrap(err))
		})
	}
}

func TestCommandCopiedPipeAddsOneGrace(t *testing.T) {
	t.Parallel()
	const grace = 300 * time.Millisecond
	var out strings.Builder
	c := NewCommandRunner(grace)(t.Context(), "sh", "-c", "sleep 30 & read _")
	c.Stdout = &out
	c, release := startHeldLeader(t, c)
	start := time.Now()
	release()

	err := c.Wait()
	elapsed := time.Since(start)
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Errorf("Wait = %v, want it to match exec.ErrWaitDelay", err)
	}
	if bound := 3*grace + 600*time.Millisecond; elapsed < grace || elapsed > bound {
		t.Errorf("Wait took %s, want between %s and %s", elapsed, grace, bound)
	}
}

func TestCommandCancelAfterExitIsNotAStop(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	c := NewCommandRunner(DefaultGrace)(ctx, "true")
	if err := c.Run(); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	cancel()
	if err := c.cancel(); !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("cancel on a gone group = %v, want os.ErrProcessDone", err)
	}
	if !c.stopped.IsZero() {
		t.Error("cancel on a gone group recorded a stop")
	}
}

func TestCommandDeadlineDuringTheSweepIsNotATimeout(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	c, release := startHeldLeader(t, NewCommandRunner(DefaultGrace)(ctx, "sh", "-c", "read _"))
	member := joinZombie(t, c)
	go func() {
		<-ctx.Done()
		_, _ = member.cmd.Process.Wait()
	}()
	release()

	if err := c.Wait(); err != nil {
		t.Errorf("Wait = %v, want nil: the child exited before its deadline", err)
	}
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Errorf("ctx.Err() = %v after Wait, want the deadline to have passed during the sweep", ctx.Err())
	}
}

// groupMember is a process the test binary starts in a Command's group, so
// the test reaps it itself and no assertion depends on an init reaping orphans.
type groupMember struct {
	cmd    *exec.Cmd
	exited chan struct{}
}

func (m *groupMember) status(t *testing.T) syscall.WaitStatus {
	t.Helper()
	select {
	case <-m.exited:
	case <-time.After(10 * time.Second):
		t.Fatal("group member still running 10s on")
	}
	ws, ok := m.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok {
		t.Fatalf("ProcessState.Sys() = %T, want syscall.WaitStatus", m.cmd.ProcessState.Sys())
	}
	return ws
}

func (m *groupMember) reap(t *testing.T) {
	t.Helper()
	if _, err := m.cmd.Process.Wait(); err != nil {
		t.Errorf("reaping the group member = %v", err)
	}
}

func startLeader(t *testing.T, c *Command) *Command {
	t.Helper()
	if err := c.Start(); err != nil {
		t.Fatalf("Start = %v", err)
	}
	t.Cleanup(func() {
		if c.cmd.ProcessState == nil {
			_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
			_ = c.Wait()
		}
	})
	return c
}

// startHeldLeader starts c reading its stdin, so it lives until release.
func startHeldLeader(t *testing.T, c *Command) (*Command, func()) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("Pipe = %v", err)
	}
	t.Cleanup(func() { _, _ = r.Close(), w.Close() })
	c.Stdin = r
	startLeader(t, c)
	return c, func() {
		if _, err := w.WriteString("go\n"); err != nil {
			t.Errorf("releasing the leader = %v", err)
		}
	}
}

func startMember(t *testing.T, c *Command, name string, args ...string) *exec.Cmd {
	t.Helper()
	leader := c.cmd.Process.Pid
	member := exec.Command(name, args...)
	member.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: leader}
	if err := member.Start(); err != nil {
		t.Fatalf("Start(group member) = %v", err)
	}
	t.Cleanup(func() { _ = member.Process.Kill() })
	if pgid, err := syscall.Getpgid(member.Process.Pid); err != nil || pgid != leader {
		t.Fatalf("group member pgid = %d, %v, want %d: it never joined the group", pgid, err, leader)
	}
	return member
}

func joinGroup(t *testing.T, c *Command, name string, args ...string) *groupMember {
	t.Helper()
	m := &groupMember{cmd: startMember(t, c, name, args...), exited: make(chan struct{})}
	go func() {
		_ = m.cmd.Wait()
		close(m.exited)
	}()
	return m
}

// joinTermIgnoring joins a member that ignores SIGTERM; exec keeps the ignored
// disposition, and the ready file is written after the trap.
func joinTermIgnoring(t *testing.T, c *Command) *groupMember {
	t.Helper()
	ready := filepath.Join(t.TempDir(), "ready")
	m := joinGroup(t, c, "sh", "-c", `trap '' TERM; : > "$1"; exec sleep 30`, "sh", ready)
	waitForFile(t, ready)
	return m
}

// joinZombie joins a member and kills it unreaped: a zombie keeps its group
// alive until the test reaps it.
func joinZombie(t *testing.T, c *Command) *groupMember {
	t.Helper()
	member := startMember(t, c, "sleep", "30")
	if err := member.Process.Kill(); err != nil {
		t.Fatalf("killing the group member = %v", err)
	}
	t.Cleanup(func() { _, _ = member.Process.Wait() })
	return &groupMember{cmd: member}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s not written within 10s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func readPid(t *testing.T, path string) int {
	t.Helper()
	waitForFile(t, path)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s = %v", path, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatalf("pid file %s = %q, %v", path, b, err)
	}
	return pid
}
