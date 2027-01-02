package sqlitestore

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// Examined is what [Examine] has seen of one file.
type Examined struct {
	File string
	// Err is why the file does not open, nil when it does.
	Err error
	// Behind says that the next [Open] takes the file through steps it lacks.
	Behind bool
	// Problems is what is wrong inside, as [DB.Check] has it.
	Problems []string
}

// Examine opens every file of a closed store, reads all of it and closes it again.
// It runs no step, so an older and a newer version of the app can both look. A
// change that was cut short is undone and the log is carried into the file, as at
// every start.
func Examine(ctx context.Context, c Config) ([]Examined, error) {
	s, err := take(ctx, c, false)
	if err != nil {
		return nil, err
	}
	defer s.release()
	all := make([]Examined, len(c.Files))
	for i, f := range c.Files {
		all[i].File = f.Name
		d, err := s.open(ctx, f, true)
		if err != nil {
			all[i].Err = err
			continue
		}
		all[i].Behind = d.behind
		all[i].Problems, err = check(ctx, d.w)
		d.judged(all[i].Problems, err)
		all[i].Err = errors.Join(err, d.close(ctx))
	}
	return all, ctx.Err()
}

// ErrBehind says that the next [Open] takes the file through steps it lacks.
var ErrBehind = errors.New("sqlitestore: the next start updates this file first")

// ReadClosed reads one file of a closed store, as [DB.Read] does of an open one. It runs no
// step: a file that lacks one is [ErrBehind].
func ReadClosed(ctx context.Context, c Config, file string, do func(context.Context, *Tx) error) error {
	s, err := take(ctx, c, false)
	if err != nil {
		return err
	}
	defer s.release()
	i := slices.IndexFunc(c.Files, func(f File) bool { return f.Name == file })
	if i < 0 {
		return fmt.Errorf("%w: no file is named %q", ErrConfig, file)
	}
	d, err := s.open(ctx, c.Files[i], true)
	if err != nil {
		return err
	}
	if d.behind {
		err = ErrBehind
	} else {
		err = d.Read(ctx, do)
	}
	return errors.Join(err, d.close(ctx))
}

const byReset = "reset"

// Reset puts new, empty files in the place of these, all of them or none. The store
// is closed while it runs. What was there is set aside, and [Back] returns to it.
func Reset(ctx context.Context, c Config, names ...string) error {
	s, err := take(ctx, c, true) // the folder can be lost as well
	if err != nil {
		return err
	}
	defer s.release()
	files := make([]changed, len(names))
	for i, name := range names {
		if !slices.ContainsFunc(c.Files, func(f File) bool { return f.Name == name }) || slices.Contains(names[:i], name) {
			return fmt.Errorf("sqlitestore: no file %q in this store, or it is named twice", name)
		}
		here, bad, err := s.settled(ctx, name)
		if err != nil {
			return err
		}
		files[i] = changed{Name: name, New: !here, Bad: bad != nil}
	}
	anew := make([]changed, len(names))
	for i, name := range names {
		anew[i] = changed{Name: name, New: true}
	}
	return s.change(change{By: byReset, Files: files}, func(string) error {
		for _, name := range names {
			p := s.path(name)
			if err := remove(p, walOf(p), shmOf(p)); err != nil {
				return err
			}
		}
		return s.build(ctx, anew)
	})
}
