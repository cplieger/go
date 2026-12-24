package sealed

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/core/filesafe"
)

// captureDefaultLog points slog.Default at a buffer taking every level
// until the test ends.
func captureDefaultLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// setgidDir returns a new 0700 directory with the setgid bit, under which
// Linux stores every new directory as 02700 whatever mkdir asked for.
func setgidDir(t *testing.T) string {
	t.Helper()
	dir := privateDir(t)
	if err := os.Chmod(dir, 0o700|os.ModeSetgid); err != nil {
		t.Fatalf("chmod the directory: %v", err)
	}
	probe := filepath.Join(dir, "probe")
	if err := os.Mkdir(probe, 0o700); err != nil {
		t.Fatalf("mkdir the probe: %v", err)
	}
	fi, err := os.Lstat(probe)
	if err != nil {
		t.Fatalf("Lstat the probe: %v", err)
	}
	if fi.Mode()&os.ModeSetgid == 0 {
		t.Fatalf("fixture invalid: a new directory here is %v, want it widened with setgid", fi.Mode())
	}
	if err := os.Remove(probe); err != nil {
		t.Fatalf("remove the probe: %v", err)
	}
	return dir
}

// checkPrivateMode checks that dir is a directory at exactly 0700, no
// setgid, setuid or sticky bit kept.
func checkPrivateMode(t *testing.T, dir string) {
	t.Helper()
	fi, err := os.Lstat(dir)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if got := fi.Mode() & (os.ModeType | os.ModePerm | os.ModeSetgid | os.ModeSetuid | os.ModeSticky); got != os.ModeDir|0o700 {
		t.Errorf("%s mode = %v, want a directory at 0700", filepath.Base(dir), fi.Mode())
	}
}

// TestNoLogOnRepairedDir checks that sealed logs nothing, its directory
// paths included, when the filesystem stores a directory it creates wider
// than 0700 and filesafe repairs it: neither rotate-key's rotation
// directory nor Create's key directory writes to slog.Default, and both
// end at 0700. Each write of a key file, a copy or the record carries the
// same logger, so a repair under its options logs nothing either. Serial:
// it swaps slog.Default.
func TestNoLogOnRepairedDir(t *testing.T) {
	t.Run("rotate-key in a setgid key directory", func(t *testing.T) {
		path := filepath.Join(setgidDir(t), "sealing.key")
		f := createKeyFile(t, path)
		c := fileIDs(t, path).Current
		h := newAtRestHolder(t, f.Sealer(), "x")
		logged := captureDefaultLog(t)
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 0 || errOut != "" {
			t.Fatalf("RunRotateKey: exit %d, stderr %q; want 0 and nothing", code, errOut)
		}
		if logged.Len() != 0 {
			t.Errorf("slog.Default received %q, want nothing", logged.String())
		}
		rot := path + ".rotation"
		checkPrivateMode(t, rot)
		if got := fileIDs(t, filepath.Join(rot, "before-"+c)); got != (KeyIDs{Current: c}) {
			t.Errorf("before-C holds %+v, want {%s}", got, c)
		}
		ids := fileIDs(t, path)
		if got := fileIDs(t, filepath.Join(rot, "after-"+ids.Current)); got != ids || ids.Previous != c {
			t.Errorf("after-N holds %+v, want the key file's %+v with previous %s", got, ids, c)
		}
	})
	t.Run("Create under a setgid parent", func(t *testing.T) {
		dir := filepath.Join(setgidDir(t), "keys")
		path := filepath.Join(dir, "sealing.key")
		f := openKeyless(t, path)
		logged := captureDefaultLog(t)
		if err := f.Create(t.Context()); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if logged.Len() != 0 {
			t.Errorf("slog.Default received %q, want nothing", logged.String())
		}
		checkPrivateMode(t, dir)
		if ids := fileIDs(t, path); ids.Current == "" || ids.Previous != "" {
			t.Errorf("the key file holds %+v, want one key", ids)
		}
	})
	t.Run("every key file, copy and record write", func(t *testing.T) {
		probes := setgidDir(t)
		writes := 0
		stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
			writes++
			var dirOpts []filesafe.PrivateDirOption
			for _, o := range opts {
				if d, ok := o.(filesafe.PrivateDirOption); ok {
					dirOpts = append(dirOpts, d)
				}
			}
			if _, err := filesafe.EnsurePrivateDir(filepath.Join(probes, fmt.Sprint(writes)), dirOpts...); err != nil {
				t.Errorf("probe the options of the write of %s: %v", name, err)
			}
			return filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
		})
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		logged := captureDefaultLog(t)
		if err := f.Create(t.Context()); err != nil {
			t.Fatalf("Create: %v", err)
		}
		h := newAtRestHolder(t, f.Sealer(), "x")
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 0 || errOut != "" {
			t.Fatalf("RunRotateKey: exit %d, stderr %q; want 0 and nothing", code, errOut)
		}
		if writes < 6 {
			t.Fatalf("writes = %d, want Create's, the before copy, two records, Rotate's and the after copy at least", writes)
		}
		if logged.Len() != 0 {
			t.Errorf("slog.Default received %q, want nothing", logged.String())
		}
	})
}
