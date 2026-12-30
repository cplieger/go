package filesafe

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// statOf is a file's stat with another owner.
type statOf struct {
	fs.FileInfo
	uid uint32
}

func (s statOf) Sys() any { return &syscall.Stat_t{Uid: s.uid} }

func TestPrivateFileRules_owner(t *testing.T) {
	t.Parallel()
	me := uint32(os.Geteuid()) //nolint:gosec // a uid fits
	const stranger, named = 41234, 41235
	rules := newPrivateFileRules([]PrivateFileOption{nil, WithOwners(1), WithOwners(named)})
	for _, c := range []struct {
		rules *privateFileRules
		uid   uint32
		want  bool
	}{
		{rules, me, true},
		{rules, 0, true},
		{rules, named, true},
		{rules, 1, false}, // the last WithOwners wins
		{rules, stranger, false},
		{newPrivateFileRules(nil), named, false},
		{newPrivateFileRules([]PrivateFileOption{WithAnyOwner()}), stranger, true},
		{newPrivateFileRules([]PrivateFileOption{WithAnyOwner(), WithOwners(named)}), stranger, false},
		{nil, me, true},
		{nil, 0, me == 0},
		{nil, named, false},
	} {
		err := c.rules.ownerErr(statOf{uid: c.uid}, "key")
		if (err == nil) != c.want || err != nil && !errors.Is(err, ErrNotOwned) {
			t.Errorf("a file of uid %d under %+v = %v, want accepted: %v", c.uid, c.rules, err, c.want)
		}
	}
}

func TestReadPrivate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	write := func(name string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path(name), []byte("the key"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path(name), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("private", 0o600)
	write("group", 0o640)
	write("open", 0o644)
	outside := filepath.Join(t.TempDir(), "x")
	if err := os.WriteFile(outside, []byte("not yours"), 0o600); err != nil {
		t.Fatal(err)
	}
	for link, to := range map[string]string{"link": "private", "outside": outside} {
		if err := os.Symlink(to, path(link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(path("fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	type read func(ctx context.Context, name string, limit int64) ([]byte, *Reach, error)
	follow := map[string]read{
		"ReadPrivate": func(ctx context.Context, name string, limit int64) ([]byte, *Reach, error) {
			return ReadPrivate(ctx, path(name), limit)
		},
		"ReadPrivateInRoot": func(ctx context.Context, name string, limit int64) ([]byte, *Reach, error) {
			return ReadPrivateInRoot(ctx, root, name, limit)
		},
	}
	strict := map[string]read{
		"ReadPrivateNoFollow": func(ctx context.Context, name string, limit int64) ([]byte, *Reach, error) {
			return ReadPrivateNoFollow(ctx, path(name), limit)
		},
		"ReadPrivateInRootNoFollow": func(ctx context.Context, name string, limit int64) ([]byte, *Reach, error) {
			return ReadPrivateInRootNoFollow(ctx, root, name, limit)
		},
	}
	check := func(form string, fn read, linkErr error) {
		for _, c := range []struct {
			name   string
			anyone bool
			err    error
		}{
			{"private", false, nil},
			{"group", false, nil},
			{"open", true, nil},
			{"link", false, linkErr},
			{"fifo", false, ErrNotRegular},
			{"missing", false, fs.ErrNotExist},
		} {
			data, reach, err := fn(t.Context(), c.name, 100)
			if !errors.Is(err, c.err) || (err == nil) != (string(data) == "the key") || reach.Anyone() != c.anyone {
				t.Errorf("%s of %s = %q, %v, %v; want %v and anyone %v", form, c.name, data, reach, err, c.err, c.anyone)
			}
			if c.name == "group" && reach == nil {
				t.Errorf("%s of a file its group can read reports nobody", form)
			}
		}
		if _, _, err := fn(t.Context(), "private", 3); !errors.Is(err, ErrFileTooLarge) {
			t.Errorf("%s over its limit = %v, want ErrFileTooLarge", form, err)
		}
		if _, _, err := fn(t.Context(), "private", -1); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%s with a limit below zero = %v, want ErrInvalidArgument", form, err)
		}
		if _, _, err := fn(ended, "private", 100); !errors.Is(err, context.Canceled) {
			t.Errorf("%s after its context ended = %v", form, err)
		}
	}
	for form, fn := range follow {
		check(form, fn, nil)
	}
	for form, fn := range strict {
		check(form, fn, ErrSymlinkTarget)
	}
	if _, _, err := ReadPrivateInRoot(t.Context(), root, "outside", 100); err == nil {
		t.Error("ReadPrivateInRoot followed a link out of the root")
	}
	if _, _, err := ReadPrivate(t.Context(), "relative", 100); !errors.Is(err, ErrUnsafePath) {
		t.Errorf("ReadPrivate of a relative path = %v, want ErrUnsafePath", err)
	}
}

func TestReadPrivate_anothersFile(t *testing.T) {
	t.Parallel()
	const stranger = 41234
	dir, name, followErr := "/etc", "passwd", error(nil) // root's, which a key file may be
	if os.Geteuid() == 0 {
		dir, name, followErr = t.TempDir(), "key", ErrNotOwned
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(filepath.Join(dir, name), stranger, stranger); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	path := filepath.Join(dir, name)
	for form, c := range map[string]struct {
		read func() ([]byte, *Reach, error)
		want error
	}{
		"ReadPrivate":               {func() ([]byte, *Reach, error) { return ReadPrivate(t.Context(), path, 1<<20) }, followErr},
		"ReadPrivateInRoot":         {func() ([]byte, *Reach, error) { return ReadPrivateInRoot(t.Context(), root, name, 1<<20) }, followErr},
		"ReadPrivate WithOwners":    {func() ([]byte, *Reach, error) { return ReadPrivate(t.Context(), path, 1<<20, WithOwners(stranger)) }, nil},
		"ReadPrivateNoFollow":       {func() ([]byte, *Reach, error) { return ReadPrivateNoFollow(t.Context(), path, 1<<20) }, ErrNotOwned},
		"ReadPrivateInRootNoFollow": {func() ([]byte, *Reach, error) { return ReadPrivateInRootNoFollow(t.Context(), root, name, 1<<20) }, ErrNotOwned},
	} {
		data, reach, err := c.read()
		if !errors.Is(err, c.want) || (err == nil) != (len(data) > 0) || err != nil && reach != nil {
			t.Errorf("%s of another user's file: %d bytes, %v, %v; want %v", form, len(data), reach, err, c.want)
		}
	}
}

func TestReach_Anyone(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		reach *Reach
		want  bool
	}{
		{nil, false},
		{&Reach{Kind: ReachFile, Principals: PrincipalOwningGroup | PrincipalNamedUser | PrincipalGroupBits}, false},
		{&Reach{Kind: ReachFile, Principals: PrincipalEveryone}, true},
		{&Reach{Kind: ReachDir, Principals: PrincipalOtherBits | PrincipalGroupBits}, true},
		{&Reach{Kind: ReachUnproven}, true},
	} {
		if got := c.reach.Anyone(); got != c.want {
			t.Errorf("(%v).Anyone() = %v, want %v", c.reach, got, c.want)
		}
	}
}
