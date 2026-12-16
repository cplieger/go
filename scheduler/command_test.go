package scheduler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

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

func TestCommandCancelKillsATermIgnoringLeader(t *testing.T) {
	t.Parallel()
	const grace = 300 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	ready := filepath.Join(t.TempDir(), "ready")
	// The sleep outlasts the bound, so only os/exec's SIGKILL after the grace
	// ends the leader in time.
	c := startLeader(t, NewCommandRunner(grace)(ctx, "sh", "-c", `trap '' TERM; : > "$1"; exec sleep 5`, "sh", ready))
	waitForFile(t, ready)
	start := time.Now()
	cancel()

	err := c.Wait()
	elapsed := time.Since(start)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Wait = %v, want it to match context.Canceled", err)
	}
	if ws, ok := c.cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Errorf("leader status = %v, want killed by SIGKILL", c.cmd.ProcessState)
	}
	if bound := 2*grace + 600*time.Millisecond; elapsed < grace || elapsed > bound {
		t.Errorf("Wait took %s, want between %s and %s", elapsed, grace, bound)
	}
}

func TestCommandWaitWithoutAStartOrTwiceSignalsNothing(t *testing.T) {
	t.Parallel()
	t.Run("a Command never started", func(t *testing.T) {
		t.Parallel()
		if err := NewCommandRunner(DefaultGrace)(t.Context(), "true").Wait(); err == nil {
			t.Error("Wait before Start = nil, want an error")
		}
	})
	t.Run("a Command already waited", func(t *testing.T) {
		t.Parallel()
		// The zombie keeps the group, so a second stop would take two graces
		// and answer ErrGroupSurvived again.
		c, release := startHeldLeader(t, NewCommandRunner(200*time.Millisecond)(t.Context(), "sh", "-c", "read _"))
		member := joinZombie(t, c)
		release()
		if err := c.Wait(); !errors.Is(err, ErrGroupSurvived) {
			t.Fatalf("Wait = %v, want it to match ErrGroupSurvived", err)
		}
		start := time.Now()
		if err := c.Wait(); err == nil || errors.Is(err, ErrGroupSurvived) {
			t.Errorf("a second Wait = %v, want os/exec's error and not ErrGroupSurvived", err)
		}
		member.reap(t)
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("a second Wait took %s, want it to answer at once", elapsed)
		}
	})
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
		msg    string
		cancel bool
	}{
		{
			name: "after a clean exit the rest is nil", script: "read _",
			msg: "scheduler: process group survived its stop",
			check: func(t *testing.T, rest error) {
				if rest != nil {
					t.Errorf("errors.Unwrap = %v, want nil for a clean exit", rest)
				}
			},
		},
		{
			name: "after a failed exit the exit error is kept", script: "read _; exit 3",
			msg: "scheduler: process group survived its stop: exit status 3",
			check: func(t *testing.T, rest error) {
				if exitErr, ok := errors.AsType[*exec.ExitError](rest); !ok || exitErr.ExitCode() != 3 {
					t.Errorf("errors.Unwrap = %v, want an *exec.ExitError with code 3", rest)
				}
			},
		},
		{
			name: "after a cancel the context error is kept", script: "read _", cancel: true,
			msg: "scheduler: process group survived its stop: context canceled: signal: terminated",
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
			if got := err.Error(); got != tc.msg {
				t.Errorf("Wait's message = %q, want %q", got, tc.msg)
			}
			tc.check(t, errors.Unwrap(err))
		})
	}
}

func TestCommandSurvivedGroupKeepsFinishedCopies(t *testing.T) {
	t.Parallel()
	// The survived stop leaves the drain's deadline already past, so each run
	// races the deadline against a copy that finished at the exit.
	for i := range 20 {
		t.Run(fmt.Sprint("run ", i), func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			c := NewCommandRunner(200*time.Millisecond)(t.Context(), "sh", "-c", "echo out; read _")
			c.Stdout = &out
			c, release := startHeldLeader(t, c)
			member := joinZombie(t, c)
			release()

			err := c.Wait()
			member.reap(t)
			if !errors.Is(err, ErrGroupSurvived) {
				t.Fatalf("Wait = %v, want it to match ErrGroupSurvived", err)
			}
			if got := err.Error(); got != "scheduler: process group survived its stop" {
				t.Errorf("Wait's message = %q, want only ErrGroupSurvived's", got)
			}
			if rest := errors.Unwrap(err); rest != nil {
				t.Errorf("errors.Unwrap = %v, want nil: the child exited cleanly and its copy finished", rest)
			}
			if got := out.String(); got != "out\n" {
				t.Errorf("Stdout = %q, want %q", got, "out\n")
			}
		})
	}
}

func TestCommandStopsTheGroupBeforeTheCopiesDrain(t *testing.T) {
	t.Parallel()
	const grace = 2 * time.Second
	var out strings.Builder
	// The background sleep holds the copied stdout until the group stop ends it.
	c := NewCommandRunner(grace)(t.Context(), "sh", "-c", "echo before; sleep 30 & read _; echo after")
	c.Stdout = &out
	c, release := startHeldLeader(t, c)
	start := time.Now()
	release()

	err := c.Wait()
	elapsed := time.Since(start)
	if err != nil {
		t.Errorf("Wait = %v, want nil: the stop ended the pipe's last holder", err)
	}
	if elapsed > grace {
		t.Errorf("Wait took %s, want it under one grace %s", elapsed, grace)
	}
	if got := out.String(); got != "before\nafter\n" {
		t.Errorf("Stdout = %q, want all the child wrote", got)
	}
}

func TestCommandHolderThatLeftTheGroupIsAWaitDelay(t *testing.T) {
	t.Parallel()
	const grace = time.Second
	var out strings.Builder
	pidFile := filepath.Join(t.TempDir(), "holder")
	// setsid runs in the background child, which leads no group, so it does
	// not fork and $! is the escaped holder's pid.
	c := NewCommandRunner(grace)(t.Context(), "sh", "-c",
		`setsid sleep 30 & echo $! > "$1.tmp"; mv "$1.tmp" "$1"; echo before; read _`, "sh", pidFile)
	c.Stdout = &out
	c, release := startHeldLeader(t, c)
	holder := readPid(t, pidFile)
	t.Cleanup(func() { _ = syscall.Kill(holder, syscall.SIGKILL) })
	// The shell writes $! right after its fork, before the background child
	// calls setsid, so the holder can still be in the group here. Releasing
	// then lets the exit stop kill it with the group.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if pgid, err := syscall.Getpgid(holder); err == nil && pgid == holder {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("holder %d never left the group", holder)
		}
	}
	start := time.Now()
	release()

	err := c.Wait()
	elapsed := time.Since(start)
	if !errors.Is(err, exec.ErrWaitDelay) || errors.Is(err, ErrGroupSurvived) {
		t.Errorf("Wait = %v, want exec.ErrWaitDelay and not ErrGroupSurvived", err)
	}
	// The group is gone at the exit, so the drain alone waits, for one grace.
	if bound := grace + 600*time.Millisecond; elapsed < grace || elapsed > bound {
		t.Errorf("Wait took %s, want between %s and %s", elapsed, grace, bound)
	}
	if got := out.String(); got != "before\n" {
		t.Errorf("Stdout = %q, want what the child wrote before it exited", got)
	}
}

func TestCommandCopiesItsStreams(t *testing.T) {
	t.Parallel()
	t.Run("one writer for both outputs keeps their order", func(t *testing.T) {
		t.Parallel()
		var out strings.Builder
		c := NewCommandRunner(DefaultGrace)(t.Context(), "sh", "-c", "cat; echo err >&2; echo out")
		c.Stdin, c.Stdout, c.Stderr = strings.NewReader("in\n"), &out, &out
		if err := c.Run(); err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
		if got := out.String(); got != "in\nerr\nout\n" {
			t.Errorf("output = %q, want %q", got, "in\nerr\nout\n")
		}
	})
	t.Run("two writers each get their own output", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr strings.Builder
		c := NewCommandRunner(DefaultGrace)(t.Context(), "sh", "-c", "echo out; echo err >&2")
		c.Stdout, c.Stderr = &stdout, &stderr
		if err := c.Run(); err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
		if stdout.String() != "out\n" || stderr.String() != "err\n" {
			t.Errorf("Stdout = %q, Stderr = %q, want \"out\\n\" and \"err\\n\"", stdout.String(), stderr.String())
		}
	})
	t.Run("a writer that fails gets its error and does not hold the child", func(t *testing.T) {
		t.Parallel()
		c := NewCommandRunner(DefaultGrace)(t.Context(), "sh", "-c", "echo out; head -c 1048576 /dev/zero; exit 0")
		c.Stdout = failingWriter{}
		done := make(chan error, 1)
		go func() { done <- c.Run() }()
		select {
		case err := <-done:
			if !errors.Is(err, errWrite) {
				t.Errorf("Run = %v, want it to match the writer's error", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Run still blocked 10s on: the child is stuck on a pipe no one reads")
		}
	})
	t.Run("input the child does not read is no error", func(t *testing.T) {
		t.Parallel()
		c := NewCommandRunner(DefaultGrace)(t.Context(), "true")
		c.Stdin = strings.NewReader(strings.Repeat("x", 1<<20))
		if err := c.Run(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
	})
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

var errWrite = errors.New("write refused")

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errWrite }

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

// TestCommandStartErrorOmitsTheResolvedPath runs a script found through PATH
// whose interpreter is missing, so execve fails on the path os/exec resolved,
// which the caller never passed: the error keeps the errno and drops the path.
func TestCommandStartErrorOmitsTheResolvedPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tok3n-abc123")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	script := "#!" + filepath.Join(dir, "no-such-interpreter") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "runme"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	err := NewCommandRunner(DefaultGrace)(t.Context(), "runme").Start()
	if err == nil {
		t.Fatal("Start = nil, want the missing interpreter's error")
	}
	if strings.Contains(err.Error(), "tok3n-abc123") {
		t.Errorf("Start = %q, must not render the resolved path", err)
	}
	if _, ok := errors.AsType[*Error](err); !ok {
		t.Errorf("Start = %v, want an *Error", err)
	}
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		t.Errorf("errors.As reached %#v, want no *fs.PathError", pe)
	}
	if !errors.Is(err, fs.ErrNotExist) || !errors.Is(err, syscall.ENOENT) {
		t.Errorf("errors.Is(%v, fs.ErrNotExist and syscall.ENOENT) = false, want the errno kept", err)
	}
}

// TestCommandStartLookupErrors pins Start's answer when os/exec's lookup
// fails: an *Error whose message names the reason and not the command, and
// whose cause matches os/exec's sentinel.
func TestCommandStartLookupErrors(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		want       error
		msg        string
	}{
		{"not found", "", exec.ErrNotFound, "scheduler: start command: executable not found"},
		{"relative PATH entry", ".", exec.ErrDot, "scheduler: start command: executable found only through a relative PATH entry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "tok3n-cmd"), []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Chdir(dir)
			if tc.path == "" {
				tc.path = t.TempDir()
			}
			t.Setenv("PATH", tc.path)

			err := NewCommandRunner(DefaultGrace)(t.Context(), "tok3n-cmd").Start()
			if !errors.Is(err, tc.want) {
				t.Fatalf("Start = %v, want errors.Is %v", err, tc.want)
			}
			if _, ok := errors.AsType[*Error](err); !ok || err.Error() != tc.msg {
				t.Errorf("Start = %q (an *Error: %t), want %q", err, ok, tc.msg)
			}
		})
	}
}
