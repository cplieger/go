package filesafe

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

func TestLockHoldsForOneAtATime(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.lock")
	a, b := open(t, dir), open(t, dir)
	l, err := a.TryLock("x.lock")
	must(t, err)
	wantMode(t, path, 0o600)
	for _, d := range []*Dir{a, b} {
		_, err = d.TryLock("x.lock")
		wantErr(t, err, ErrLocked, path)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*lockEvery)
	defer cancel()
	_, err = b.Lock(ctx, "x.lock")
	wantErr(t, err, ErrLocked, path)
	wantErr(t, err, context.DeadlineExceeded, path)

	time.AfterFunc(2*lockEvery, func() { l.Close() })
	next, err := b.Lock(soon(t), "x.lock")
	must(t, err)
	fmt.Fprint(next.File(), "a note")
	must(t, next.Close())
	wantContent(t, path, "a note") // the file stays, also for the next one
	_, err = b.Lock(ctx, "x.lock")
	wantErr(t, err, context.DeadlineExceeded, path)
	if errors.Is(err, ErrLocked) {
		t.Errorf("%v, but nobody holds it", err)
	}
}

func TestLockEndsWithTheProcess(t *testing.T) {
	dir := t.TempDir()
	d := open(t, dir)
	for range 10 {
		holder := startChild(t, "lock", dir)
		_, err := d.TryLock("x.lock")
		wantErr(t, err, ErrLocked, filepath.Join(dir, "x.lock"))
		must(t, holder.Process.Kill())
		l, err := d.Lock(soon(t), "x.lock")
		must(t, err)
		must(t, l.Close())
		_ = holder.Wait()
	}
}

func childLocks(dir string) error {
	d, err := Open(dir)
	if err != nil {
		return err
	}
	if _, err := d.TryLock("x.lock"); err != nil {
		return err
	}
	fmt.Print("!")
	select {}
}

// Reading, adding one and writing loses numbers unless the lock holds.
func TestLockKeepsProcessesApart(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "count"), "0")
	const processes = 6
	started := make([]*exec.Cmd, processes)
	for i := range started {
		started[i] = child(t, "count", dir)
		must(t, started[i].Start())
	}
	for _, cmd := range started {
		must(t, cmd.Wait())
	}
	wantContent(t, filepath.Join(dir, "count"), strconv.Itoa(processes*childAdds))
}

const childAdds = 20

func childCounts(dir string) error {
	d, err := Open(dir)
	if err != nil {
		return err
	}
	add := func() error {
		l, err := d.Lock(context.Background(), "count.lock")
		if err != nil {
			return err
		}
		defer l.Close()
		content, err := d.Read("count", 100)
		if err != nil {
			return err
		}
		n, err := strconv.Atoi(string(content))
		if err != nil {
			return err
		}
		return d.Write("count", []byte(strconv.Itoa(n+1)), 0o600)
	}
	for range childAdds {
		if err := add(); err != nil {
			return err
		}
	}
	return nil
}

func TestStartedProgramDoesNotKeepTheLock(t *testing.T) {
	d := open(t, t.TempDir())
	l, err := d.TryLock("x.lock")
	must(t, err)
	sleep := exec.Command("sleep", "60")
	must(t, sleep.Start())
	defer func() { _ = sleep.Process.Kill(); _ = sleep.Wait() }()
	must(t, l.Close())
	l, err = d.TryLock("x.lock")
	must(t, err)
	must(t, l.Close())
}

func TestForgottenLockIsStillHeld(t *testing.T) {
	d := open(t, t.TempDir())
	_, err := d.TryLock("x.lock")
	must(t, err)
	for range 5 {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	_, err = d.TryLock("x.lock")
	wantErr(t, err, ErrLocked, filepath.Join(d.Path(), "x.lock"))
}

func TestLockRefusesWhatIsNoFile(t *testing.T) {
	dir := t.TempDir()
	d := open(t, dir)
	for name, want := range oddities(t, dir) {
		_, err := d.TryLock(name)
		wantErr(t, err, want, filepath.Join(dir, name))
		_, err = d.Lock(soon(t), name)
		wantErr(t, err, want, filepath.Join(dir, name))
	}
	if _, err := os.Lstat(filepath.Join(dir, "nothing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a file was made behind the dangling link: %v", err)
	}
}
