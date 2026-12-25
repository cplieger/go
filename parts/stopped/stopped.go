// Package stopped has the commands for an app's bolttable stores that need
// the app stopped: bringing back a copy, going back to the data from before
// an update, and a new key for sealed values. They go into command.Env.Stopped:
//
//	set := &copies.Set{App: "subflux", Folder: folder}
//	stopped.Restore("restore", "Replaces the data by a copy.", set, stopped.File{
//		Name: "subflux.db",
//		Restore: func(ctx context.Context, from string) error {
//			_, err := bolttable.Restore(ctx, path, from, schema, options)
//			return err
//		},
//	})
//	stopped.GoBack("go-back", "Goes back to the data from before the last update.", path, accountsPath)
package stopped

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"text/tabwriter"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/copies"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/process/command"
)

// File is one file of a copy that a command brings back.
type File struct {
	Name string // in the copy, such as "app.db"
	// Restore puts the file at from in the place of the app's.
	Restore func(ctx context.Context, from string) error
}

// Restore is the command that brings back files of a copy. Without an
// argument it lists the copies. The accounts of an app have a command of
// their own, so that nobody brings old passwords back by mistake.
func Restore(name, about string, set *copies.Set, files ...File) command.Stopped {
	return command.Stopped{Name: name, Args: "[<copy>]", About: about + " Without a copy's name it lists the copies.", Run: func(ctx context.Context, args []string, out io.Writer) error {
		switch len(args) {
		case 0:
			return list(set, out)
		case 1:
			return restore(ctx, set, args[0], files, out)
		}
		return command.ErrUse
	}}
}

func list(set *copies.Set, out io.Writer) error {
	all, err := set.List()
	if err != nil {
		return err
	}
	if len(all) == 0 {
		return errors.New("there is no copy")
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "COPY\tMADE\tVERSION\tMiB")
	for _, c := range all {
		var size int64
		for _, f := range c.Files {
			size += f.Size
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%.1f\n", c.Name, c.Made.Local().Format(time.DateTime), c.Version, float64(size)/(1<<20))
	}
	return w.Flush()
}

func restore(ctx context.Context, set *copies.Set, name string, files []File, out io.Writer) error {
	all, err := set.List()
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(all, func(c copies.Copy) bool { return c.Name == name }) {
		return fmt.Errorf("no complete copy is called %q", name)
	}
	names := make([]string, len(files))
	for i, f := range files {
		names[i] = f.Name
	}
	// A damaged file that nobody asked for keeps no other one away.
	if _, err := set.Check(ctx, name, names...); err != nil {
		return fmt.Errorf("the copy is not what it was when it was made: %w", err)
	}
	for _, f := range files {
		if err := f.Restore(ctx, filepath.Join(set.Path(name), f.Name)); err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
		fmt.Fprintf(out, "%s is back as of %s\n", f.Name, name)
	}
	return nil
}

// Sealed is one file with sealed values.
type Sealed struct {
	Path string
	// Change seals every value in it anew: opened with both, sealed with
	// fresh, on the disk when it returns nil, and no kept file left that needs
	// the old key. It locks the file, and may be called again for one that is
	// partly or wholly new. For a bolttable store it is a bolttable.Rewrite
	// with fresh as the Key.
	Change func(ctx context.Context, both, fresh *sealed.Sealer) error
}

// NewKey is the command that gives the app a new key for its sealed values,
// or finishes a change that was cut short. keyFile is the path of the key
// file, and files are all files with values under that key: one that is left
// out can never be read again.
func NewKey(name, about, keyFile string, files ...Sealed) command.Stopped {
	return command.Stopped{Name: name, About: about + " If it was cut short, run it again.", Run: func(ctx context.Context, args []string, out io.Writer) error {
		if len(args) > 0 {
			return command.ErrUse
		}
		// A running app has the old key in its memory and would go on sealing
		// with it.
		for _, f := range files {
			if err := isStopped(f.Path); err != nil {
				return fmt.Errorf("%s: %w", filepath.Base(f.Path), err)
			}
		}
		return newKey(ctx, keyFile, files, out)
	}}
}

func isStopped(path string) error {
	lock, err := lockStopped(path)
	if err != nil {
		return err
	}
	return lock.Release()
}

func newKey(ctx context.Context, keyFile string, files []Sealed, out io.Writer) error {
	key, err := sealed.OpenKeyFile(keyFile)
	if err != nil {
		return err
	}
	if key.Changing() {
		fmt.Fprintln(out, "finishing the change that was begun")
	}
	err = key.Change(ctx, func(ctx context.Context, both, fresh *sealed.Sealer) error {
		for _, f := range files {
			name := filepath.Base(f.Path)
			if err := f.Change(ctx, both, fresh); err != nil { //nolint:govet // shadow: the key's own error comes after this
				return fmt.Errorf("%s: %w", name, err)
			}
			fmt.Fprintf(out, "%s is sealed with the new key\n", name)
		}
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "the app has the new key %s; the old one is gone\n", key.ID())
	return nil
}

// GoBack is the command that puts back what the last update of the app
// changed: the files from before it, for the version of the app that wrote
// them. paths are all stores of the app. One that this update did not change
// stays as it is, or somebody would lose months of it for nothing.
func GoBack(name, about string, paths ...string) command.Stopped {
	return command.Stopped{Name: name, About: about + " What was saved since is not in it. Start the older version of the app next.", Run: func(ctx context.Context, args []string, out io.Writer) error {
		if len(args) > 0 {
			return command.ErrUse
		}
		return goBack(ctx, paths, out)
	}}
}

// oneUpdate is how long an app may take at its start to update all its stores.
const oneUpdate = time.Hour

func goBack(ctx context.Context, paths []string, out io.Writer) (err error) {
	// All are held before the first is touched: nobody starts the app halfway.
	var locks []*bolttable.Lock
	defer func() {
		for _, lock := range locks {
			err = errors.Join(err, lock.Release())
		}
	}()
	for _, path := range paths {
		lock, held := lockStopped(path)
		if held != nil {
			return fmt.Errorf("%s: %w", filepath.Base(path), held)
		}
		locks = append(locks, lock)
	}
	changed, err := lastUpdate(paths)
	if err != nil {
		return err
	}
	for i, path := range paths {
		name := filepath.Base(path)
		if !changed[i] {
			fmt.Fprintf(out, "%s stays as it is: the last update did not change it\n", name)
			continue
		}
		was, err := bolttable.GoBack(ctx, path, locks[i])
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		fmt.Fprintf(out, "%s is back as of %s\n", name, was.Taken.Local().Format(time.DateTime))
	}
	return nil
}

// lastUpdate says for each store whether the last update changed it: then what
// was there before was put aside in the same start as the newest of them all.
func lastUpdate(paths []string) (changed []bool, err error) {
	before := make([]*bolttable.Copy, len(paths))
	var last time.Time
	for i, path := range paths {
		if before[i], err = beforeUpdate(path); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		if before[i] != nil && before[i].Kept.After(last) {
			last = before[i].Kept
		}
	}
	changed = make([]bool, len(paths))
	for i, b := range before {
		changed[i] = b != nil && last.Sub(b.Kept) <= oneUpdate
	}
	if !slices.Contains(changed, true) {
		return nil, errors.New("there is nothing from before an update")
	}
	return changed, nil
}

// beforeUpdate is the file bolttable.GoBack would take, nil when there is none.
func beforeUpdate(path string) (*bolttable.Copy, error) {
	all, err := bolttable.Copies(path) // the newest first
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(all, func(c bolttable.Copy) bool { return !c.Replaced })
	if i < 0 {
		return nil, nil //nolint:nilnil // none is no error here
	}
	return &all[i], nil
}

func lockStopped(path string) (*bolttable.Lock, error) {
	lock, err := bolttable.TryLockPath(path)
	if errors.Is(err, bolttable.ErrLocked) {
		return nil, errors.New("the app is running: stop it first")
	}
	return lock, err
}
