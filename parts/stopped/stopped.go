// Package stopped has the commands for an app's bolttable stores that need
// the app stopped: bringing back a copy, and going back to the data from
// before an update. They go into command.Env.Stopped:
//
//	set := &copies.Set{App: "subflux", Folder: folder}
//	stopped.Restore("restore", "Replaces the data by a copy.", set, stopped.File{
//		Name: "subflux.db",
//		Restore: func(ctx context.Context, from string) error {
//			_, err := bolttable.Restore(ctx, path, from, schema, options)
//			return err
//		},
//	})
//	stopped.GoBack("go-back", "Goes back to the data from before the last update.", path)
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
	if _, err := set.Check(ctx, name); err != nil {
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

// GoBack is the command that puts the files from before the last update of
// the stores at paths back, for the version of the app that wrote them.
func GoBack(name, about string, paths ...string) command.Stopped {
	return command.Stopped{Name: name, About: about + " What was saved since is not in it. Start the older version of the app next.", Run: func(ctx context.Context, args []string, out io.Writer) error {
		if len(args) > 0 {
			return command.ErrUse
		}
		for _, path := range paths {
			if err := goBack(ctx, path, out); err != nil {
				return fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
		}
		return nil
	}}
}

func goBack(ctx context.Context, path string, out io.Writer) (err error) {
	lock, err := bolttable.TryLockPath(path)
	if errors.Is(err, bolttable.ErrLocked) {
		return errors.New("the app is running: stop it first")
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Release()) }()
	was, err := bolttable.GoBack(ctx, path, lock)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s is back as of %s\n", filepath.Base(path), was.Taken.Local().Format(time.DateTime))
	return nil
}
