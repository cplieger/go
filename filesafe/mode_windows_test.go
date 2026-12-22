package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// TestModeOptionsRefuse pins that every mode-setting entry point refuses on
// Windows with ErrModeUnsupported, as a plain error and before anything is
// created: no target, temp or directory appears and an existing target keeps
// its content.
func TestModeOptionsRefuse(t *testing.T) {
	t.Parallel()
	opts := map[string]WriteOption{"WithMode": WithMode(0o600), "WithDataMode": WithDataMode(0o644), "WithMkdirMode": WithMkdirMode(0o700)}

	for _, form := range writeForms() {
		for optName, opt := range opts {
			t.Run(form.name+"_"+optName, func(t *testing.T) {
				t.Parallel()
				root, dir := openTestRoot(t)
				existing := filepath.Join(dir, "existing")
				if err := os.WriteFile(existing, []byte("old"), 0o644); err != nil {
					t.Fatalf("seed: %v", err)
				}

				_, err := form.write(t.Context(), root, dir, "existing", []byte("new"), opt)
				if !errors.Is(err, ErrModeUnsupported) {
					t.Fatalf("%s(existing, %s) = %v, want ErrModeUnsupported", form.name, optName, err)
				}
				if _, ok := errors.AsType[*WriteError](err); ok {
					t.Errorf("err = %v is a *WriteError, want a plain pre-write error", err)
				}
				assertContent(t, existing, "old")

				_, err = form.write(t.Context(), root, dir, filepath.Join("sub", "new"), []byte("new"), opt)
				if !errors.Is(err, ErrModeUnsupported) {
					t.Fatalf("%s(sub/new, %s) = %v, want ErrModeUnsupported", form.name, optName, err)
				}
				if _, statErr := os.Lstat(filepath.Join(dir, "sub")); !errors.Is(statErr, fs.ErrNotExist) {
					t.Errorf("Lstat(sub) = %v, want fs.ErrNotExist (no directory created)", statErr)
				}
				assertNoTempLeak(t, dir)
			})
		}
	}

	for optName, opt := range opts {
		t.Run("ProbeWritable_"+optName, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "probe")
			if _, err := ProbeWritable(t.Context(), dir, opt); !errors.Is(err, ErrModeUnsupported) {
				t.Fatalf("ProbeWritable(%s) = %v, want ErrModeUnsupported", optName, err)
			}
			if _, statErr := os.Lstat(dir); !errors.Is(statErr, fs.ErrNotExist) {
				t.Errorf("Lstat(probe dir) = %v, want fs.ErrNotExist", statErr)
			}
		})
		t.Run("ProbeWritableInRoot_"+optName, func(t *testing.T) {
			t.Parallel()
			root, dir := openTestRoot(t)
			if _, err := ProbeWritableInRoot(t.Context(), root, "probe", opt); !errors.Is(err, ErrModeUnsupported) {
				t.Fatalf("ProbeWritableInRoot(%s) = %v, want ErrModeUnsupported", optName, err)
			}
			if _, statErr := os.Lstat(filepath.Join(dir, "probe")); !errors.Is(statErr, fs.ErrNotExist) {
				t.Errorf("Lstat(probe dir) = %v, want fs.ErrNotExist", statErr)
			}
		})
	}

	t.Run("EnforceMode", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "f")
		f, err := os.Create(path)
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		defer f.Close()
		// 0o400 would set the read-only attribute if a chmod ran.
		if _, err := EnforceMode(f, 0o400); !errors.Is(err, ErrModeUnsupported) {
			t.Fatalf("EnforceMode = %v, want ErrModeUnsupported", err)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatalf("Stat: %v", err)
		}
		if fi.Mode().Perm()&0o200 == 0 {
			t.Errorf("mode = %v, want the file still writable (no chmod)", fi.Mode())
		}
	})

	t.Run("EnsurePrivateDir", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "private")
		if _, err := EnsurePrivateDir(dir); !errors.Is(err, ErrModeUnsupported) {
			t.Fatalf("EnsurePrivateDir = %v, want ErrModeUnsupported", err)
		}
		if _, statErr := os.Lstat(dir); !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("Lstat(private) = %v, want fs.ErrNotExist (nothing created)", statErr)
		}
	})

	t.Run("CheckPrivateDir", func(t *testing.T) {
		t.Parallel()
		if err := CheckPrivateDir(t.TempDir()); !errors.Is(err, ErrModeUnsupported) {
			t.Fatalf("CheckPrivateDir = %v, want ErrModeUnsupported", err)
		}
	})

	t.Run("CheckPrivateFile", func(t *testing.T) {
		t.Parallel()
		f, err := os.Create(filepath.Join(t.TempDir(), "key"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := CheckPrivateFile(f); !errors.Is(err, ErrModeUnsupported) {
			t.Fatalf("CheckPrivateFile = %v, want ErrModeUnsupported", err)
		}
	})

	t.Run("CheckDataDir", func(t *testing.T) {
		t.Parallel()
		if reach, err := CheckDataDir(t.TempDir()); !errors.Is(err, ErrModeUnsupported) || reach != nil {
			t.Fatalf("CheckDataDir = (%v, %v), want (nil, ErrModeUnsupported)", reach, err)
		}
	})

	t.Run("EnsureDataDir", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "data")
		if reach, err := EnsureDataDir(dir); !errors.Is(err, ErrModeUnsupported) || reach != nil {
			t.Fatalf("EnsureDataDir = (%v, %v), want (nil, ErrModeUnsupported)", reach, err)
		}
		if _, statErr := os.Lstat(dir); !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("Lstat(data) = %v, want fs.ErrNotExist (nothing created)", statErr)
		}
	})

	t.Run("CheckDataFile", func(t *testing.T) {
		t.Parallel()
		f, err := os.Create(filepath.Join(t.TempDir(), "data"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if reach, err := CheckDataFile(f); !errors.Is(err, ErrModeUnsupported) || reach != nil {
			t.Fatalf("CheckDataFile = (%v, %v), want (nil, ErrModeUnsupported)", reach, err)
		}
	})

	t.Run("ReachOf", func(t *testing.T) {
		t.Parallel()
		if reach, err := ReachOf(nil); !errors.Is(err, ErrUnsafePath) || reach != nil {
			t.Fatalf("ReachOf(nil) = (%v, %v), want (nil, ErrUnsafePath)", reach, err)
		}
		f, err := os.Create(filepath.Join(t.TempDir(), "data"))
		if err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		if reach, err := ReachOf(f); !errors.Is(err, ErrModeUnsupported) || reach != nil {
			t.Fatalf("ReachOf(closed) = (%v, %v), want (nil, ErrModeUnsupported)", reach, err)
		}
	})

	t.Run("CheckPrivateDirInRoot", func(t *testing.T) {
		t.Parallel()
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if err := CheckPrivateDirInRoot(root, "."); !errors.Is(err, ErrModeUnsupported) {
			t.Fatalf("CheckPrivateDirInRoot = %v, want ErrModeUnsupported", err)
		}
	})

	t.Run("the rooted data forms", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		for name, call := range map[string]func(*os.Root, string) (*Reach, error){
			"CheckDataDirInRoot":  CheckDataDirInRoot,
			"EnsureDataDirInRoot": EnsureDataDirInRoot,
		} {
			if reach, err := call(root, "data"); !errors.Is(err, ErrModeUnsupported) || reach != nil {
				t.Errorf("%s(data) = (%v, %v), want (nil, ErrModeUnsupported)", name, reach, err)
			}
			if reach, err := call(root, `..\x`); !errors.Is(err, ErrUnsafePath) || reach != nil {
				t.Errorf("%s(..\\x) = (%v, %v), want (nil, ErrUnsafePath) before the platform refusal", name, reach, err)
			}
		}
		if res, err := EnsurePrivateDirInRoot(root, "keys"); !errors.Is(err, ErrModeUnsupported) || res != (PrivateDirResult{}) {
			t.Errorf("EnsurePrivateDirInRoot(keys) = (%+v, %v), want ErrModeUnsupported", res, err)
		}
		if _, err := os.Lstat(filepath.Join(dir, "keys")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Lstat(keys) = %v, want nothing created", err)
		}
		if err := CheckPrivateDirInRoot(root, ".."); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("CheckPrivateDirInRoot(..) = %v, want ErrUnsafePath before the platform refusal", err)
		}
		if _, err := os.Lstat(filepath.Join(dir, "data")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Lstat(data) = %v, want nothing created", err)
		}
	})
}
