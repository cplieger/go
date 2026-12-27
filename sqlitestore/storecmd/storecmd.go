// Package storecmd is the command "store" of an app: what a person does with its
// store on the server while the app is stopped, above all on the day it does not
// start. It needs no shell in the image:
//
//	docker run --rm -v notes:/data example/notes store check
package storecmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
)

// The exit codes.
const (
	Done   = 0
	Failed = 1 // it could not be done, or something is wrong with the store
	Usage  = 2 // the command was not understood, and nothing was done
)

// Run runs a command: args are the words after "store". c is what the app makes its
// backups with, and has the store in it. Answers go to out, whatever went wrong to
// errs.
func Run(ctx context.Context, c backup.Config, args []string, out, errs io.Writer) int {
	r := &run{c: c, out: out}
	r.c.Open = func() *sqlitestore.Set { return r.set }
	if len(args) == 0 || args[0] == "help" {
		r.help()
		return Done
	}
	i := slices.IndexFunc(verbs, func(v verb) bool { return v.name == args[0] })
	if i < 0 {
		fmt.Fprintf(errs, "store: there is no command %q. %s store help lists them.\n", args[0], c.App)
		return Usage
	}
	v := verbs[i]
	r.verb = v.name
	var flags []string
	for _, a := range args[1:] {
		if !strings.HasPrefix(a, "-") {
			r.names = append(r.names, a)
			continue
		}
		if !slices.Contains(v.flags, a) {
			fmt.Fprintf(errs, "store: %s takes no %s.\n", v.name, a)
			return Usage
		}
		flags = append(flags, a)
	}
	r.flags = flags
	if len(r.names) < v.least || len(r.names) > v.most {
		fmt.Fprintf(errs, "store: write it as: %s store %s\n", c.App, v.usage())
		return Usage
	}
	if err := v.do(r, ctx); err != nil {
		fmt.Fprintln(errs, "store:", r.words(err))
		return Failed
	}
	return Done
}

type run struct {
	c     backup.Config
	set   *sqlitestore.Set
	out   io.Writer
	verb  string
	names []string
	flags []string
}

type verb struct {
	name, args  string
	least, most int
	flags       []string
	says        string
	do          func(*run, context.Context) error
}

func (v verb) usage() string {
	all := []string{v.name}
	if v.args != "" {
		all = append(all, v.args)
	}
	for _, f := range v.flags {
		all = append(all, "["+f+"]")
	}
	return strings.Join(all, " ")
}

const (
	trusted      = "--trusted"
	withoutToday = "--without-today"
	many         = 99

	restoring = "restore"
)

var verbs = []verb{
	{name: "check", says: "reads every file of the store and says what is wrong. It runs no update.", do: (*run).check},
	{name: "backup", says: "makes a backup of every file.", do: (*run).backup},
	{name: "backups", says: "lists the backups, the newest first.", do: (*run).list},
	{name: restoring, args: "NAME...", least: 1, most: many, flags: []string{trusted, withoutToday}, says: "takes backups of the list back, one for each file, all of them or none.", do: (*run).restore},
	{name: "back", says: "returns to how the store was before the last update, restore or reset.", do: (*run).back},
	{name: "confirm", args: "FILE", least: 1, most: 1, says: "takes a file that you have moved here together with its log.", do: (*run).confirm},
	{name: "reset", args: "FILE...", least: 1, most: many, says: "puts new, empty files in the place of these. \"back\" returns to the old ones.", do: (*run).reset},
}

func (r *run) say(format string, args ...any) { fmt.Fprintf(r.out, format+"\n", args...) }

func (r *run) help() {
	r.say("Stop %s before you use these commands.\n", r.c.App)
	for _, v := range verbs {
		r.say("%s store %s\n    %s", r.c.App, v.usage(), v.says)
	}
	names := make([]string, len(r.c.Store.Files))
	for i, f := range r.c.Store.Files {
		names[i] = f.Name
	}
	r.say("\nThe files of the store are: %s.", strings.Join(names, ", "))
}

var errWrong = errors.New("something is wrong with the store, see above")

func (r *run) check(ctx context.Context) error {
	all, err := sqlitestore.Examine(ctx, r.c.Store)
	if err != nil {
		return err
	}
	wrong := false
	for _, x := range all {
		switch {
		case x.Err != nil:
			r.say("%s: %s", x.File, r.words(x.Err))
		case len(x.Problems) > 0:
			r.say("%s: damaged. Take a backup back: %s store backups lists them.", x.File, r.c.App)
			for _, p := range x.Problems {
				r.say("    %s", p)
			}
		case x.Behind:
			r.say("%s: in order. The next start of this version updates it.", x.File)
		default:
			r.say("%s: in order.", x.File)
		}
		wrong = wrong || x.Err != nil || len(x.Problems) > 0
	}
	if wrong {
		return errWrong
	}
	return nil
}

func (r *run) backup(ctx context.Context) error {
	all, err := sqlitestore.Examine(ctx, r.c.Store)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(all, func(x sqlitestore.Examined) bool { return x.Err == nil && x.Behind }) {
		return errors.New("this version would update the store first. Use the version that ran last, or start the app")
	}
	b, err := backup.New(r.c)
	if err != nil {
		return err
	}
	if r.set, err = sqlitestore.Open(ctx, r.c.Store); err != nil {
		return err
	}
	made, err := b.Run(ctx, backup.ByHand, "")
	for _, x := range made {
		r.say("%s", line(x))
	}
	return errors.Join(err, r.set.Close(context.WithoutCancel(ctx)))
}

func (r *run) list(ctx context.Context) error {
	b, err := backup.New(r.c)
	if err != nil {
		return err
	}
	f, err := b.List(ctx)
	if err != nil {
		return err
	}
	if len(f.Backups) == 0 {
		r.say("There is no backup in %s.", f.Dir)
	}
	for _, x := range f.Backups {
		r.say("%s", line(x))
	}
	return nil
}

func line(x backup.Backup) string {
	s := fmt.Sprintf("%s  %s  %.1f MB  %s", x.Name, x.Made.Format(time.DateTime+" MST"), float64(x.Bytes)/(1<<20), x.Why)
	if x.Fits != "" {
		s = fmt.Sprintf("%s  cannot be taken back: %s", s, x.Fits)
	}
	return s
}

func (r *run) restore(ctx context.Context) error {
	b, err := backup.New(r.c)
	if err != nil {
		return err
	}
	if err := b.Restore(ctx, backup.Choice{Names: r.names, Trusted: slices.Contains(r.flags, trusted), WithoutToday: slices.Contains(r.flags, withoutToday)}); err != nil {
		return err
	}
	r.say("Taken back. Start %s: it says which passwords and keys it needs again. %[1]s store back returns to how it was.", r.c.App)
	return nil
}

func (r *run) back(ctx context.Context) error {
	if err := sqlitestore.Back(ctx, r.c.Store); err != nil {
		return err
	}
	r.say("Done. To undo this, run the command once more, after an update with the newer version.")
	return nil
}

func (r *run) confirm(ctx context.Context) error {
	if err := sqlitestore.Confirm(ctx, r.c.Store, r.names[0]); err != nil {
		return err
	}
	r.say("%s: taken.", r.names[0])
	return nil
}

func (r *run) reset(ctx context.Context) error {
	if err := sqlitestore.Reset(ctx, r.c.Store, r.names...); err != nil {
		return err
	}
	r.say("%s: new and empty. %s store back returns to the old ones, until the next update.", strings.Join(r.names, ", "), r.c.App)
	return nil
}

// words says what a person can do about an error.
func (r *run) words(err error) string {
	app := r.c.App
	if r.verb == restoring && errors.Is(err, sqlitestore.ErrNewer) {
		return "a newer version of " + app + " made this backup. Install that version, then take it back."
	}
	if r.verb == restoring && errors.Is(err, sqlitestore.ErrDamaged) && !errors.Is(err, sqlitestore.ErrToday) {
		return "this backup is damaged. Nothing was changed. Take another one."
	}
	for _, x := range []struct {
		is   error
		says string
	}{
		{sqlitestore.ErrLocked, app + " is running. Stop it first."},
		{sqlitestore.ErrMissing, "there is no such file. Is the disk mounted? Else take a backup back: " + app + " store backups lists them."},
		{sqlitestore.ErrNetworkFolder, "the folder is on a network share. The store needs a local disk. Backups may be on a share."},
		{sqlitestore.ErrCopied, "this is a copy of a file that was in use. Take a backup back. If you have moved it here with its log: " + app + " store confirm FILE."},
		{sqlitestore.ErrLogMissing, "its log is gone, so its newest data is lost, or it is a copy of a file that was in use. Take a backup back. If you have opened it with another SQLite program: " + app + " store confirm FILE."},
		{sqlitestore.ErrNewer, "a newer version of " + app + " wrote it. Install that version again, or: " + app + " store back."},
		{sqlitestore.ErrOlder, "an older version of " + app + " wrote what was before. Run this command with that version."},
		{sqlitestore.ErrNothingBefore, "there is nothing to go back to."},
		{sqlitestore.ErrToday, "what only today's file has would be lost, such as passwords for other services. If that is fine: add " + withoutToday + "."},
		{backup.ErrOthersCanChange, "somebody else could have changed this backup, by the rights of the file or its folder. If you trust it: add " + trusted + "."},
		{backup.ErrNotOurs, "there is no such backup. " + app + " store backups lists them."},
		{backup.ErrFolderGone, "the folder for the backups is not there. Is the share mounted?"},
		{sqlitestore.ErrDamaged, "damaged. Take a backup back: " + app + " store backups lists them."},
	} {
		if errors.Is(err, x.is) {
			if errors.Is(err, sqlitestore.ErrToday) && x.is != sqlitestore.ErrToday {
				continue // why today's file cannot be read is not the question here
			}
			return x.says
		}
	}
	return err.Error()
}
