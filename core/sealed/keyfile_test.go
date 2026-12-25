package sealed

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

func create(t *testing.T) (path string, f *KeyFile) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "keys", "app.key")
	f, err := CreateKeyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, f
}

func TestCreateAndOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys", "app.key")
	if _, err := OpenKeyFile(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("OpenKeyFile without one = %v, want ErrNotExist", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("OpenKeyFile made the folder: %v", err)
	}
	// Ten starts at once make one key.
	var wg sync.WaitGroup
	ids := make([]string, 10)
	for i := range ids {
		wg.Go(func() {
			f, err := CreateKeyFile(path)
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = f.ID()
		})
	}
	wg.Wait()
	if len(slices.Compact(ids)) != 1 {
		t.Errorf("ten starts made the keys %v, want one", ids)
	}
	f, err := OpenKeyFile(path)
	if err != nil || f.Exposed() || f.Changing() || f.ID() != ids[0] || !f.Has(ids[0]) || f.Has("") {
		t.Fatalf("OpenKeyFile = %+v, %v", f, err)
	}
	for name, want := range map[string]fs.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		if info, err := os.Stat(name); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s has the rights %v, %v; want %v", name, info.Mode().Perm(), err, want)
		}
	}
}

// A new app gets a key; beside data a lost one is said and not replaced.
func TestKeyFileFor(t *testing.T) {
	dir := t.TempDir()
	path, accounts, store := filepath.Join(dir, "key", "app.key"), filepath.Join(dir, "accounts.db"), filepath.Join(dir, "app.db")
	made, err := KeyFileFor(path, accounts, store)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if again, err := KeyFileFor(path, accounts, store); err != nil || again.ID() != made.ID() {
		t.Errorf("the second start: %v, want the same key", err)
	}
	if err := os.RemoveAll(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	_, err = KeyFileFor(path, accounts, store)
	if _, there := os.Stat(path); !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "app.db cannot be read without it") || !errors.Is(there, fs.ErrNotExist) {
		t.Errorf("the key is lost: %v, want that said and no new key", err)
	}
	if err := errors.Join(os.Mkdir(filepath.Dir(path), 0o700), os.WriteFile(path, []byte("junk"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if _, err := KeyFileFor(path); !errors.Is(err, ErrKeyFile) {
		t.Errorf("a damaged key: %v", err)
	}
}

func TestRights(t *testing.T) {
	path, _ := create(t)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	var said bytes.Buffer
	was := slog.Default()
	defer slog.SetDefault(was)
	slog.SetDefault(slog.New(slog.NewTextHandler(&said, nil)))
	if f, err := OpenKeyFile(path); err != nil || !f.Exposed() || strings.Count(said.String(), "can read the app's key") != 1 {
		t.Errorf("a key everybody can read: %v, want it opened and told once: %s", err, said.String())
	}
	said.Reset()
	for name, spoil := range map[string]func(path string) error{
		"everybody can change it":         func(p string) error { return os.Chmod(p, 0o666) },
		"everybody can change the folder": func(p string) error { return os.Chmod(filepath.Dir(p), 0o777) },
		"the file is a link": func(p string) error {
			return errors.Join(os.Rename(p, p+"2"), os.Symlink(p+"2", p))
		},
		"the folder is a link to nothing": func(p string) error {
			d := filepath.Dir(p)
			return errors.Join(os.RemoveAll(d), os.Symlink(d+"2", d))
		},
	} {
		path, _ := create(t)
		if err := spoil(path); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenKeyFile(path); err == nil || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), filepath.Dir(path)) {
			t.Errorf("%s: OpenKeyFile = %v, want a refusal with the path", name, err)
		}
		if _, err := CreateKeyFile(path); err == nil {
			t.Errorf("%s: CreateKeyFile made or took a key", name)
		}
	}
}

// Whatever bit of a key file changes, it is refused, and the refusal does not
// show the key.
func TestDamaged(t *testing.T) {
	whole := encode(newKey(), newKey())
	bad := [][]byte{
		nil, []byte("sealed-key/v1\n"), []byte("sealed-key/v2\n"), whole[:len(whole)-1], append(slices.Clone(whole), '\n'),
		append(slices.Clone(whole), whole[120:]...), bytes.ToUpper(whole), bytes.ReplaceAll(whole, []byte("\n"), []byte("\r\n")),
	}
	one := newKey()
	bad = append(bad, encode(one, one))
	for i := range len(whole) * 8 {
		b := slices.Clone(whole)
		b[i/8] ^= 1 << (i % 8)
		bad = append(bad, b)
	}
	for _, b := range bad {
		_, err := decode(b)
		if !errors.Is(err, ErrKeyFile) {
			t.Fatalf("decode of %q = %v, want ErrKeyFile", b, err)
		}
		if len(err.Error()) > 90 {
			t.Errorf("the refusal is long enough to hold a key: %v", err)
		}
	}
	path, _ := create(t)
	if err := os.WriteFile(path, bytes.Repeat(whole, 3), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenKeyFile(path); !errors.Is(err, filesafe.ErrTooLarge) {
		t.Errorf("a long file: %v, want ErrTooLarge", err)
	}
	if _, err := CreateKeyFile(path); err == nil {
		t.Error("CreateKeyFile replaced a damaged file")
	}
}

// data is what an app has under the key: two files with a value in each line.
type data struct{ dir string }

func (d data) files() []string { return []string{d.dir + "/one", d.dir + "/two"} }

func (d data) write(s *Sealer) error {
	for _, name := range d.files() {
		var out []byte
		for i := range 5 {
			v, err := s.Seal(Purpose(filepath.Base(name)), fmt.Append(nil, i))
			if err != nil {
				return err
			}
			out = append(out, v+"\n"...)
		}
		if err := filesafe.WriteFile(name, out, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (d data) check(s *Sealer) error {
	for _, name := range d.files() {
		text, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		lines := strings.Fields(string(text))
		if len(lines) != 5 {
			return fmt.Errorf("%s has %d values", name, len(lines))
		}
		for i, v := range lines {
			if got, err := s.Open(Purpose(filepath.Base(name)), v); err != nil || string(got) != strconv.Itoa(i) {
				return fmt.Errorf("%s, value %d = %q, %w", name, i, got, err)
			}
		}
	}
	return nil
}

// rewrite is what an app does in Change; at is called before each step.
func (d data) rewrite(at func()) func(context.Context, *Sealer, *Sealer) error {
	return func(_ context.Context, both, fresh *Sealer) error {
		for _, name := range d.files() {
			at()
			text, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			var out []byte
			for v := range strings.FieldsSeq(string(text)) {
				p := Purpose(filepath.Base(name))
				payload, err := both.Open(p, v)
				if err != nil {
					return err
				}
				if v, err = fresh.Seal(p, payload); err != nil {
					return err
				}
				out = append(out, v+"\n"...)
			}
			at()
			if err := filesafe.WriteFile(name, out, 0o600); err != nil {
				return err
			}
		}
		at()
		return d.check(fresh)
	}
}

func nothing() {}

func TestChange(t *testing.T) {
	path, f := create(t)
	d := data{t.TempDir()}
	s := f.Sealer() // the app holds it from its start
	if err := d.write(s); err != nil {
		t.Fatal(err)
	}
	old := f.ID()
	if err := f.Change(t.Context(), func(ctx context.Context, both, fresh *Sealer) error {
		if f.ID() == old || !f.Has(old) || !f.Has(f.ID()) {
			t.Error("meanwhile the file must hold both keys, the new one first")
		}
		return d.rewrite(nothing)(ctx, both, fresh)
	}); err != nil {
		t.Fatal(err)
	}
	after, err := OpenKeyFile(path)
	if err != nil || after.Changing() || after.Has(old) || after.ID() != f.ID() || f.Changing() || f.Has(old) {
		t.Fatalf("after the change the file has %v, %v; the KeyFile %v; the old one was %v", after.ID(), err, f.ID(), old)
	}
	for name, s := range map[string]*Sealer{"the one from before": s, "a new one": after.Sealer()} {
		if err := d.check(s); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Whoever asks the KeyFile something during a change gets a whole answer.
func TestReadDuringChange(t *testing.T) {
	_, f := create(t)
	d := data{t.TempDir()}
	if err := d.write(f.Sealer()); err != nil {
		t.Fatal(err)
	}
	var over atomic.Bool
	var wg sync.WaitGroup
	wg.Go(func() {
		for !over.Load() {
			if f.ID() == "" || f.Has("") || f.Sealer() == nil {
				t.Error("half an answer")
			}
		}
	})
	for range 5 {
		if err := f.Change(t.Context(), d.rewrite(nothing)); err != nil {
			t.Error(err)
		}
	}
	over.Store(true)
	wg.Wait()
}

// A change that fails at any point leaves everything readable, and the next
// one finishes it.
func TestChangeFails(t *testing.T) {
	if os.Getenv("SEALED_TEST_FULL") == "" {
		// In a process of its own: the full disk would hit the log of go test
		// too.
		cmd := exec.Command(os.Args[0], "-test.run=^TestChangeFails$")
		cmd.Env = append(os.Environ(), "SEALED_TEST_FULL=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	away := errors.New("the disk is away")
	for name, tt := range map[string]struct {
		begin    func(t *testing.T)
		rewrite  func(t *testing.T, d data) func(context.Context, *Sealer, *Sealer) error
		changing bool
	}{
		"no room for the new key": {
			begin:   diskFull,
			rewrite: func(_ *testing.T, d data) func(context.Context, *Sealer, *Sealer) error { return d.rewrite(nothing) },
		},
		"the data cannot be written": {
			rewrite: func(_ *testing.T, d data) func(context.Context, *Sealer, *Sealer) error {
				return func(ctx context.Context, both, fresh *Sealer) error {
					return errors.Join(os.Chmod(d.files()[0], 0o600), away)
				}
			},
			changing: true,
		},
		"no room to take the old key out": {
			rewrite: func(t *testing.T, d data) func(context.Context, *Sealer, *Sealer) error {
				return func(ctx context.Context, both, fresh *Sealer) error {
					err := d.rewrite(nothing)(ctx, both, fresh)
					diskFull(t)
					return err
				}
			},
			changing: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			path, f := create(t)
			d := data{t.TempDir()}
			if err := d.write(f.Sealer()); err != nil {
				t.Fatal(err)
			}
			t.Run("fails", func(t *testing.T) {
				if tt.begin != nil {
					tt.begin(t)
				}
				if err := f.Change(t.Context(), tt.rewrite(t, d)); err == nil {
					t.Fatal("Change = nil, want its error")
				}
			})
			again, err := OpenKeyFile(path)
			if err != nil || again.Changing() != tt.changing || f.Changing() != tt.changing || again.ID() != f.ID() {
				t.Fatalf("the file has %v, %v, the KeyFile %v; want both the same, changing %v", again.ID(), err, f.ID(), tt.changing)
			}
			if err := d.write(f.Sealer()); err != nil { // the app goes on writing
				t.Fatal(err)
			}
			want := again.ID()
			if err := again.Change(t.Context(), d.rewrite(nothing)); err != nil {
				t.Fatal(err)
			}
			if tt.changing && again.ID() != want {
				t.Error("the second change took a third key instead of finishing the first")
			}
			if last, err := OpenKeyFile(path); err != nil || last.Changing() || d.check(last.Sealer()) != nil {
				t.Errorf("at the end: %v, %v, %v", last.ID(), err, d.check(last.Sealer()))
			}
		})
	}
}

// diskFull lets no file grow until the test ends.
func diskFull(t *testing.T) {
	var was syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &was); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Max: was.Max}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &was); err != nil {
			t.Fatal(err)
		}
	})
}

// Two commands at once: one changes, the other is told so.
func TestTwoChanges(t *testing.T) {
	path, f := create(t)
	d := data{t.TempDir()}
	if err := d.write(f.Sealer()); err != nil {
		t.Fatal(err)
	}
	err := f.Change(t.Context(), func(ctx context.Context, both, fresh *Sealer) error {
		other, err := OpenKeyFile(path)
		if err != nil {
			return err
		}
		if err := other.Change(ctx, d.rewrite(nothing)); !errors.Is(err, filesafe.ErrLocked) {
			t.Errorf("the second change = %v, want ErrLocked", err)
		}
		return d.rewrite(nothing)(ctx, both, fresh)
	})
	if err != nil {
		t.Error(err)
	}
}

// TestKilled kills a real process while it changes the key, at each step and
// at random moments. Every value opens afterwards, and the next change ends
// what was begun.
func TestKilled(t *testing.T) {
	if dir := os.Getenv("SEALED_TEST_DIR"); dir != "" {
		child(dir, os.Getenv("SEALED_TEST_STEP"))
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[bool]int{}
	kill := func(t *testing.T, step string, after time.Duration) {
		path, f := create(t)
		d := data{filepath.Dir(path)}
		if err := d.write(f.Sealer()); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(self, "-test.run=^TestKilled$")
		cmd.Env = append(os.Environ(), "SEALED_TEST_DIR="+d.dir, "SEALED_TEST_STEP="+step)
		ready, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		_, _ = ready.Read(make([]byte, 1)) // it begins now
		time.Sleep(after)
		if step == "" {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
		f, err = OpenKeyFile(path)
		if err != nil {
			t.Fatalf("the key file after the kill: %v", err)
		}
		seen[f.Changing()]++
		if err := d.check(f.Sealer()); err != nil {
			t.Fatalf("after the kill: %v", err)
		}
		if err := f.Change(t.Context(), d.rewrite(nothing)); err != nil {
			t.Fatalf("the change after the kill: %v", err)
		}
		if err := d.check(f.Sealer()); err != nil || f.Changing() {
			t.Fatalf("at the end: %v, changing %v", err, f.Changing())
		}
		if left, err := os.ReadDir(d.dir); err != nil || len(left) != 4 { // the key, its lock, two files
			t.Fatalf("left in the folder: %v, %v", left, err)
		}
	}
	for step := 1; step <= 5; step++ {
		kill(t, strconv.Itoa(step), 0)
	}
	if seen[true] != 5 {
		t.Errorf("killed five times inside the change, %d were unfinished", seen[true])
	}
	for range 60 {
		kill(t, "", time.Duration(rand.Int64N(int64(6*time.Millisecond))))
	}
	t.Logf("unfinished after a kill: %d of %d", seen[true], seen[true]+seen[false])
}

// child changes the key of dir and dies at the given step, if any.
func child(dir, step string) {
	f, err := OpenKeyFile(filepath.Join(dir, "app.key"))
	if err != nil {
		panic(err)
	}
	fmt.Print("x")
	n := 0
	err = f.Change(context.Background(), data{dir}.rewrite(func() {
		if n++; strconv.Itoa(n) == step {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {}
		}
	}))
	if err != nil {
		panic(err)
	}
}
