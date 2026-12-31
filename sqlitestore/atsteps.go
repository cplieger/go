package sqlitestore

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	lib "modernc.org/sqlite/lib"
)

// AtSteps carries over what came out of an older version in another form than a backup, such
// as a file of its settings. It makes an empty file with the tables as they were after so many
// steps of each part, runs fill over it, takes it through the steps it lacks, and runs read
// over it. The app's own file does not change, and nothing is left of the other. A part that
// steps does not name begins with none, and one that the app has given up since is left out.
// With a part or a step that this version does not have the error is [ErrNewer], and with
// something that a table of then or the SQL of a step does not take it is [ErrRule].
func (d *DB) AtSteps(ctx context.Context, steps map[string]int, fill, read func(ctx context.Context, tx *Tx) error) (err error) {
	then, at := slices.Clone(d.parts), have{}
	for name, n := range steps {
		if slices.Contains(d.gone, name) {
			continue
		}
		i := slices.IndexFunc(then, func(p Part) bool { return p.Name == name })
		if i < 0 || n < 0 || n > len(then[i].Steps) {
			return fmt.Errorf("%w: it has %d steps of %q", ErrNewer, n, name)
		}
	}
	for i, p := range then {
		x := at[p.Name]
		x.step = steps[p.Name]
		at[p.Name], then[i].Steps = x, p.Steps[:x.step]
	}
	u, e := d.enter("read")
	if e != nil {
		return e
	}
	defer d.leave(u)
	ctx, ended := d.long(ctx)
	defer ended(&err)
	room := filepath.Join(d.dir, scratchName)
	if e := os.Mkdir(room, 0o700); e != nil && !errors.Is(e, fs.ErrExist) {
		return plain(e)
	}
	p := filepath.Join(room, rand.Text())
	defer func() { err = errors.Join(err, remove(p)) }()
	s := d.set
	return inOrder(
		func() error { return put(eof{}, p) },
		func() error {
			return with(ctx, p, scratch, func(c *conn) error {
				return c.inTx(ctx, func() error {
					return inOrder(
						func() error { return known(c.do(ctx, ownSQL)) },
						func() error { return s.catchUp(ctx, c, then, nil) },
						func() error { return known(s.noteParts(ctx, c, File{Parts: then})) },
						func() error { return notTaken(c.runOver(ctx, fill)) },
						func() error { return notTaken(s.catchUp(ctx, c, d.parts, at)) },
						func() error { return known(s.noteParts(ctx, c, File{Parts: d.parts})) },
					)
				})
			})
		},
		func() error { return with(ctx, p, looking, func(c *conn) error { return c.runOver(ctx, read) }) },
	)
}

// notTaken is [ErrRule] also for SQL that fails, such as on a text that is no JSON. Every new
// file goes through the same steps, so it is what fill has put there that does not fit.
func notTaken(err error) error {
	if err = asRule(err); code(err) == lib.SQLITE_ERROR {
		return fmt.Errorf("%w: %w", ErrRule, err)
	}
	return err
}
