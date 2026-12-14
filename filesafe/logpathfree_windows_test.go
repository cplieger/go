package filesafe

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

// closedTempInRoot creates name in root and closes it, so the commit's flush
// and close fail with an *fs.PathError naming the file's absolute path.
func closedTempInRoot(t *testing.T, root *os.Root, name string) *os.File {
	t.Helper()
	f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return f
}

// A flush failing after the rename, and the close after it, log the
// root-relative name (none for the absolute-path family, whose name is the
// caller's base name), never the root's path or the error naming the file.
func TestLogPathFree_PublishFailureLines(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		build  func([]WriteOption) *cfg
		name   string
		target string
		inRoot bool
	}{
		{name: "in_root", build: buildRootWriteCfg, target: "f", inRoot: true},
		{name: "absolute", build: buildWriteCfg, target: "state.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, _ := canaryRoot(t)
			tmp := closedTempInRoot(t, root, "tmp")
			h := &captureHandler{}
			c := tc.build([]WriteOption{WithLogger(slog.New(h))})
			durable, err := commitTempInRoot(t.Context(), root, tmp, "tmp", tc.target, ".", c)
			if err != nil {
				t.Fatalf("commitTempInRoot = %v, want nil once the rename succeeded", err)
			}
			if durable {
				t.Error("durable = true, want false after a failed flush")
			}
			var want []string
			if tc.inRoot {
				want = []string{"path=f"}
			} else {
				refuteNameAttr(t, h, "path")
			}
			assertLogLine(t, h, slog.LevelWarn, "filesafe: flush after the rename failed; write is not durable", want...)
			assertLogLine(t, h, slog.LevelDebug, "filesafe: published file close failed", want...)
		})
	}
}

// A temp whose replace failed and whose close then fails logs the temp's
// root-relative name, never the error naming the file.
func TestLogPathFree_FailedReplaceTempClose(t *testing.T) {
	t.Parallel()
	root, _ := canaryRoot(t)
	tmp := closedTempInRoot(t, root, "tmp")
	h := &captureHandler{}
	if _, err := commitTempInRoot(t.Context(), root, tmp, "absent", "f", ".", buildRootWriteCfg([]WriteOption{WithLogger(slog.New(h))})); err == nil {
		t.Fatal("commitTempInRoot(absent temp) = nil, want the rename's error")
	}
	assertLogLine(t, h, slog.LevelDebug, "filesafe: temp file close failed", "path=absent")
}

// The once-per-volume Info logs WriteFileInRoot's name and no name for
// WriteFile, never the root's path. Serial: it clears nonDurableVolumes,
// which the parallel tests share. A missing share skips off CI and fails on
// it.
func TestLogPathFree_NonDurableVolumeInfo(t *testing.T) {
	const msg = "filesafe: writes on this volume report Durable=false"
	share := loopbackShare(t, canaryDir(t))
	t.Run("WriteFileInRoot", func(t *testing.T) {
		root, err := os.OpenRoot(share)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		nonDurableVolumes.Clear()
		h := &captureHandler{}
		res, err := WriteFileInRoot(t.Context(), root, "f", []byte("x"), WithLogger(slog.New(h)))
		if err != nil || res.Durable {
			t.Fatalf("WriteFileInRoot over the share = %+v, %v; want Durable=false, nil", res, err)
		}
		assertLogLine(t, h, slog.LevelInfo, msg, "path=f", "remote=true")
	})
	t.Run("WriteFile", func(t *testing.T) {
		nonDurableVolumes.Clear()
		h := &captureHandler{}
		res, err := WriteFile(t.Context(), filepath.Join(share, "state.json"), []byte("x"), WithLogger(slog.New(h)))
		if err != nil || res.Durable {
			t.Fatalf("WriteFile over the share = %+v, %v; want Durable=false, nil", res, err)
		}
		refuteNameAttr(t, h, "path")
		assertLogLine(t, h, slog.LevelInfo, msg, "remote=true")
	})
}

// SyncDir's no-sync Info carries no path, since only the caller's argument
// names the directory; SyncDirInRoot's carries the root-relative name.
func TestLogPathFree_NoDirSyncInfo(t *testing.T) {
	t.Parallel()
	const msg = "filesafe: no directory sync on this platform, so the directory was not flushed"
	t.Run("SyncDir", func(t *testing.T) {
		t.Parallel()
		h := &captureHandler{}
		if _, err := SyncDir(canaryDir(t), WithLogger(slog.New(h))); err != nil {
			t.Fatalf("SyncDir = %v, want nil", err)
		}
		assertLogLine(t, h, slog.LevelInfo, msg)
	})
	t.Run("SyncDirInRoot", func(t *testing.T) {
		t.Parallel()
		root, dir := canaryRoot(t)
		if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
			t.Fatal(err)
		}
		h := &captureHandler{}
		if _, err := SyncDirInRoot(root, "sub", WithLogger(slog.New(h))); err != nil {
			t.Fatalf("SyncDirInRoot = %v, want nil", err)
		}
		assertLogLine(t, h, slog.LevelInfo, msg, "dir=sub")
	})
}
