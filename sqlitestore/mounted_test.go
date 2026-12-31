package sqlitestore_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/internal/testhook"
)

func TestCreate_inAContainer(t *testing.T) {
	const root = "1 0 0:50 / / rw - overlay overlay rw\n"
	id := strings.Repeat("0123456789abcdef", 4)
	at := func(from, to string) string { return fmt.Sprintf("2 1 8:1 %s %s rw - ext4 /dev/sda1 rw\n", from, to) }
	for _, tt := range []struct {
		name, folder string
		mounts       func(data string) string
		refused      bool
	}{
		{"nothing is mounted", "data", func(string) string { return root }, true},
		{"nothing is mounted, and the folder is missing", "", func(string) string { return root }, true},
		{"the folder below a mount is missing", "", func(d string) string { return root + at("/srv", filepath.Dir(filepath.Dir(d))) }, false},
		{"a computer without containers", "data", func(string) string { return "1 0 8:1 / / rw - ext4 /dev/sda1 rw\n" }, false},
		{"another folder that begins the same", "data", func(d string) string { return root + at("/srv/x", d+"-old") }, true},
		{"a folder of the machine", "data", func(d string) string { return root + at("/srv/app", d) }, false},
		{"a folder further up", "data", func(d string) string { return root + at("/srv", filepath.Dir(d)) }, false},
		{"a volume with a name", "data", func(d string) string { return root + at("/var/lib/docker/volumes/app_data/_data", d) }, false},
		{"a volume without a name", "data", func(d string) string { return root + at("/var/lib/docker/volumes/"+id+"/_data", d) }, true},
		{"one on a disk of its own", "data", func(d string) string { return root + at("/"+id+"/_data", d) }, true},
		{"a folder over a volume without a name", "data", func(d string) string {
			return root + at("/var/lib/docker/volumes/"+id+"/_data", d) + at("/srv/app", d)
		}, false},
		{"a name with a space", "my data", func(d string) string { return root + at("/srv/app", strings.ReplaceAll(d, " ", `\040`)) }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := config(t, file("app", people...))
			up, err := filepath.EvalSymlinks(filepath.Dir(c.Dir))
			if err != nil {
				t.Fatal(err)
			}
			data := filepath.Join(up, "missing", "data")
			if tt.folder != "" {
				data = filepath.Join(up, tt.folder)
				if err := os.Mkdir(data, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			c.Dir = filepath.Join(data, "sqlite-live")
			mounts := tt.mounts(data)
			testhook.Mounts.Store(&mounts)
			defer testhook.Mounts.Store(nil)
			for name, do := range map[string]func() error{
				"Restore": func() error {
					return sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: "/x"})
				},
				"Reset": func() error { return sqlitestore.Reset(t.Context(), c, "app") },
			} {
				if err := do(); tt.refused && !errors.Is(err, sqlitestore.ErrNotMounted) {
					t.Errorf("%s() error = %v, want %v", name, err, sqlitestore.ErrNotMounted)
				}
			}
			if err := os.RemoveAll(c.Dir); err != nil { // the reset has made one
				t.Fatal(err)
			}
			missing := sqlitestore.ErrMissing
			if tt.refused {
				missing = sqlitestore.ErrNotMounted
			}
			if _, err := sqlitestore.Open(t.Context(), c); !errors.Is(err, missing) {
				t.Errorf("Open() error = %v, want %v", err, missing)
			}
			s, err := sqlitestore.Create(t.Context(), c)
			if err == nil {
				closed(t, s)
			}
			if refused := errors.Is(err, sqlitestore.ErrNotMounted); refused != tt.refused || !refused && err != nil {
				t.Errorf("Create() error = %v, want that it is refused: %v", err, tt.refused)
			}
			if _, err := os.Stat(c.Dir); tt.refused && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("something was made all the same: %v", err)
			}
		})
	}
}

// Data that is in the container already is not shut away.
func TestOpen_notMountedButThere(t *testing.T) {
	c := config(t, file("app", people...))
	closed(t, create(t, c))
	mounts := "1 0 0:50 / / rw - overlay overlay rw\n"
	testhook.Mounts.Store(&mounts)
	defer testhook.Mounts.Store(nil)
	closed(t, open(t, c))
}

// An image brings its data folder along, for the user of the app alone, and somebody runs it
// as another one without a mount.
func TestOpen_aFolderOfTheImage(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can enter every folder")
	}
	c := config(t, file("app", people...))
	data := filepath.Dir(c.Dir)
	if err := os.Chmod(data, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(data, 0o700) //nolint:errcheck // for the clean-up
	const root = "1 0 0:50 / / rw - overlay overlay rw\n"
	for name, tt := range map[string]struct {
		mounts string
		want   error
	}{
		"nothing is mounted":      {root, sqlitestore.ErrNotMounted},
		"a folder of the machine": {root + "2 1 8:1 /srv/app " + data + " rw - ext4 /dev/sda1 rw\n", os.ErrPermission},
	} {
		t.Run(name, func(t *testing.T) {
			testhook.Mounts.Store(&tt.mounts)
			defer testhook.Mounts.Store(nil)
			for call, do := range map[string]func(context.Context, sqlitestore.Config) (*sqlitestore.Set, error){"Open": sqlitestore.Open, "Create": sqlitestore.Create} {
				if _, err := do(t.Context(), c); !errors.Is(err, tt.want) {
					t.Errorf("%s() error = %v, want %v", call, err, tt.want)
				}
			}
		})
	}
}
