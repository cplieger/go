package sqlitestore_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/internal/testhook"
	"github.com/cplieger/go/sqlitestore/storetest"
)

func state(t *testing.T, d *sqlitestore.DB) sqlitestore.State {
	t.Helper()
	s, err := d.State(t.Context())
	if err != nil {
		t.Fatalf("State() error = %v", err)
	}
	return s
}

func TestLimit_stopsGrowth(t *testing.T) {
	d := db(t, create(t, config(t, file("app", people...))), "app")
	const limit = 1 << 20
	if err := d.Limit(t.Context(), limit); err != nil {
		t.Fatalf("Limit() error = %v", err)
	}
	long := strings.Repeat("x", 50_000)
	var err error
	near := false
	for i := 0; err == nil && i < 100; i++ {
		err = add(d, long+string(rune('a'+i)))
		near = near || slices.Contains(codes(t, state(t, d).Conditions), sqlitestore.CondNearFull)
	}
	if !errors.Is(err, sqlitestore.ErrFull) {
		t.Fatalf("Save() beyond the limit error = %v, want %v", err, sqlitestore.ErrFull)
	}
	if !near {
		t.Errorf("no condition %s before the limit", sqlitestore.CondNearFull)
	}
	s := state(t, d)
	if s.Bytes > limit || s.MaxBytes != limit || s.NotSaved != 1 || s.Saves == 0 {
		t.Errorf("State() = %+v", s)
	}
	if err := add(d, "small"); err != nil {
		t.Errorf("a small save after a refused one: %v", err)
	}
	if err := d.Limit(t.Context(), sqlitestore.NoLimit); err != nil {
		t.Fatal(err)
	}
	if err := add(d, long); err != nil {
		t.Errorf("Save() without a limit error = %v", err)
	}
}

// An app saves seldom, and its disk takes nothing any more. Somebody who looks at its state hears
// of it before the next save is lost, and the store itself goes on.
func TestState_aDiskThatTakesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := config(t, file("app", people...))
		set := create(t, c)
		d := db(t, set, "app")
		look := func(minutes int) (s sqlitestore.State) {
			t.Helper()
			for range minutes {
				time.Sleep(time.Minute)
				s = state(t, d)
				synctest.Wait()
			}
			return s
		}
		if s := look(150); len(s.Conditions) > 0 || s.Saves != 0 || s.NotSaved != 0 {
			t.Errorf("State() on a good disk = %+v with %v, want nothing", s, s.Conditions)
		}
		if left, err := filepath.Glob(filepath.Join(c.Dir, "*.try")); err != nil || len(left) > 0 {
			t.Errorf("the store has left %v, %v", left, err)
		}
		defer testhook.SmallFile.Store(nil)
		for name, tt := range map[string]struct {
			err  error
			want []string
		}{
			"a disk that turned read-only": {&os.PathError{Op: "open", Path: "x", Err: syscall.EROFS}, []string{sqlitestore.CondFailing}},
			"too many open files":          {syscall.EMFILE, nil},
		} {
			refuse := func() error { return tt.err }
			testhook.SmallFile.Store(&refuse)
			if s := look(64); !slices.Equal(codes(t, s.Conditions), tt.want) || s.Failed != 0 {
				t.Errorf("%s: State() = %+v with %v, want %v", name, s, s.Conditions, tt.want)
			}
			if _, err := d.State(t.Context()); err != nil || d.Read(t.Context(), func(context.Context, *sqlitestore.Tx) error { return nil }) != nil {
				t.Errorf("%s: the store no longer reads, %v", name, err)
			}
			testhook.SmallFile.Store(nil)
			if s := look(2); len(s.Conditions) > 0 || !s.FailingSince.IsZero() {
				t.Errorf("%s: State() with the disk in order again = %+v, want nothing", name, s)
			}
		}
		closed(t, set)
	})
}

// A folder goes away for some minutes and comes back. That is one trouble with one name, and
// nothing begins once it is over but what the disk still refuses.
func TestState_aFolderThatWasAway(t *testing.T) {
	for name, tt := range map[string]struct {
		before, after error  // what the hourly try finds
		saves         bool   // somebody saves while it is away
		room          int64  // when it is back
		then          string // the condition that is left after two minutes
	}{
		"a save is refused meanwhile":             {saves: true},
		"a save is refused, and the room is low":  {saves: true, room: 200 << 20, then: sqlitestore.CondDiskLow},
		"the disk was full before":                {before: syscall.ENOSPC},
		"nobody saves, and it is back read-only":  {after: syscall.EROFS, then: sqlitestore.CondFailing},
		"it was full, and is back with no answer": {before: syscall.ENOSPC, after: syscall.EMFILE, then: sqlitestore.CondFailing},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := config(t, file("app", people...))
				set := create(t, c)
				d := db(t, set, "app")
				defer testhook.SmallFile.Store(nil)
				defer testhook.FreeRoom.Store(nil)
				finds := func(err error) {
					testhook.SmallFile.Store(nil)
					if err != nil {
						says := func() error { return err }
						testhook.SmallFile.Store(&says)
					}
				}
				look := func(minutes int, want ...string) {
					t.Helper()
					for range minutes {
						time.Sleep(time.Minute)
						synctest.Wait()
						if s := state(t, d); !slices.Equal(codes(t, s.Conditions), want) {
							t.Errorf("State() = %+v with %v, want %v", s, s.Conditions, want)
						}
					}
				}
				if tt.before != nil {
					finds(tt.before)
					look(60)
					time.Sleep(3 * time.Minute)
					look(1, sqlitestore.CondFailing)
				}
				if err := os.Rename(c.Dir, c.Dir+"-away"); err != nil {
					t.Fatal(err)
				}
				if tt.saves {
					if err := add(d, "lost"); !errors.Is(err, sqlitestore.ErrGone) {
						t.Fatalf("Save() error = %v, want %v", err, sqlitestore.ErrGone)
					}
				}
				look(70, sqlitestore.CondGone)
				finds(tt.after)
				if tt.room > 0 {
					testhook.FreeRoom.Store(new(func() int64 { return tt.room }))
				}
				if err := os.Rename(c.Dir+"-away", c.Dir); err != nil {
					t.Fatal(err)
				}
				if s := state(t, d); s.Gone || slices.Contains(codes(t, s.Conditions), sqlitestore.CondFailing) {
					t.Errorf("State() with the folder back = %+v with %v, want no trouble with it", s, s.Conditions)
				}
				time.Sleep(3 * time.Minute)
				synctest.Wait()
				if tt.then == "" {
					look(3)
				} else {
					look(3, tt.then)
				}
				finds(nil)
				testhook.FreeRoom.Store(nil)
				time.Sleep(time.Minute)
				look(2)
				closed(t, set)
			})
		})
	}
}

// A save is refused because the folder is away, and nobody asks for the state or saves again. The
// store finds it back by itself, and then it is quiet.
func TestSave_findsTheFolderBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := config(t, file("app", people...))
		var said bytes.Buffer
		c.Logger = slog.New(slog.NewTextHandler(&said, nil))
		set := create(t, c)
		d := db(t, set, "app")
		if err := os.Rename(c.Dir, c.Dir+"-away"); err != nil {
			t.Fatal(err)
		}
		if err := add(d, "lost"); !errors.Is(err, sqlitestore.ErrGone) {
			t.Fatalf("Save() error = %v, want %v", err, sqlitestore.ErrGone)
		}
		time.Sleep(10 * time.Minute)
		if err := os.Rename(c.Dir+"-away", c.Dir); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if got := said.String(); strings.Count(got, "sqlitestore.file.not_in_place") != 1 || strings.Count(got, "sqlitestore.file.back") != 1 {
			t.Errorf("the log has %s, want that it was away and is back", got)
		}
		closed(t, set)
	})
}

// Only what SQLite or the disk refuses counts, also when the function has its own word for it.
func TestState_savesThatTheDiskRefuses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		set := create(t, config(t, file("app", people...)))
		d := db(t, set, "app")
		own := errors.New("not today")
		insert := func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "insert into people(mail) values(hex(randomblob(20000)))")
			return err
		}
		for name, fn := range map[string]func(context.Context, *sqlitestore.Tx) error{
			"the app": func(context.Context, *sqlitestore.Tx) error { return own },
			"a rule": func(ctx context.Context, tx *sqlitestore.Tx) error {
				_, err := tx.ExecContext(ctx, "insert into people(mail) values(null)")
				return err
			},
		} {
			if err := d.Save(t.Context(), fn); err == nil {
				t.Fatalf("%s has refused nothing", name)
			}
		}
		gone, cancel := context.WithCancel(t.Context())
		if err := d.Save(gone, func(context.Context, *sqlitestore.Tx) error { cancel(); return nil }); !errors.Is(err, context.Canceled) {
			t.Fatalf("Save() that was given up error = %v", err)
		}
		if s := state(t, d); s.Failed != 0 || !s.FailingSince.IsZero() || s.NotSaved != 3 {
			t.Errorf("State() = %+v, want three that were not saved and none that the disk refused", s)
		}

		// Nothing more fits. A save that writes nothing does not show that something does.
		if err := d.Limit(t.Context(), 1); err != nil {
			t.Fatal(err)
		}
		first := time.Now()
		if err := d.Save(t.Context(), insert); !errors.Is(err, sqlitestore.ErrFull) {
			t.Fatalf("Save() into a full file error = %v", err)
		}
		if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "delete from people where mail='nobody'")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			if insert(ctx, tx) != nil {
				return own
			}
			return nil
		}); !errors.Is(err, own) {
			t.Fatalf("Save() with an error of its own = %v", err)
		}
		if s := state(t, d); s.Failed != 2 || !s.FailingSince.Equal(first) || slices.Contains(codes(t, s.Conditions), sqlitestore.CondFailing) {
			t.Errorf("State() = %+v with %v, want two since %v and no condition yet", s, s.Conditions, first)
		}
		if err := errors.Join(d.Limit(t.Context(), sqlitestore.NoLimit), d.Save(t.Context(), insert)); err != nil {
			t.Fatal(err)
		}
		if s := state(t, d); s.Failed != 2 || !s.FailingSince.IsZero() {
			t.Errorf("State() after a save = %+v, want that nothing fails now", s)
		}

		// Somebody is refused once, and nobody saves after that. The store tries by itself.
		again := storetest.RefuseSaves(t, d, sqlitestore.ErrFull)
		first = time.Now()
		if err := d.Save(t.Context(), insert); !errors.Is(err, sqlitestore.ErrFull) {
			t.Fatalf("Save() onto a full disk error = %v", err)
		}
		time.Sleep(3*time.Minute + time.Second)
		s := state(t, d)
		if s.Failed != 3 || !s.FailingSince.Equal(first) || !slices.Contains(codes(t, s.Conditions), sqlitestore.CondFailing) {
			t.Errorf("State() = %+v with %v, want three since %v, and %s", s, s.Conditions, first, sqlitestore.CondFailing)
		}
		// Something small would fit already, but the room is still short.
		again()
		little := func() int64 { return 1 << 20 }
		testhook.FreeRoom.Store(&little)
		defer testhook.FreeRoom.Store(nil)
		time.Sleep(3 * time.Minute)
		if now := state(t, d); !now.FailingSince.Equal(first) || !slices.Contains(codes(t, now.Conditions), sqlitestore.CondFailing) {
			t.Errorf("State() = %+v with %v on a disk with little room, want %s", now, now.Conditions, sqlitestore.CondFailing)
		}
		testhook.FreeRoom.Store(nil)
		d.SoftLimit(1) // the app takes nothing new, and that keeps nobody from trying the disk
		time.Sleep(time.Minute + time.Second)
		now := state(t, d)
		if !now.FailingSince.IsZero() || slices.Contains(codes(t, now.Conditions), sqlitestore.CondFailing) || now.Saves != s.Saves {
			t.Errorf("State() = %+v with %v, want that the disk takes something again, and no save more", now, now.Conditions)
		}
		if now.LogBytes <= s.LogBytes {
			t.Errorf("the log has %d bytes after the store's own try, %d before: nothing went to the disk", now.LogBytes, s.LogBytes)
		}

		// A close does not wait for the next try.
		storetest.RefuseSaves(t, d, sqlitestore.ErrFull)
		if err := d.Save(t.Context(), insert); !errors.Is(err, sqlitestore.ErrFull) {
			t.Fatalf("Save() onto a full disk error = %v", err)
		}
		closed(t, set)
	})
}
