// Package storecmd is the command "store" of an app: what a person does with its
// store on the server while the app is stopped, above all on the day it does not
// start. It needs no shell in the image:
//
//	docker compose run --rm notes store check
package storecmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/core/filesafe"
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
	r := &run{c: c, out: out, app: c.App, program: cmp.Or(c.Program, c.App)}
	r.c.Open = func() *sqlitestore.Set { return r.set }
	if len(args) == 0 || args[0] == "help" {
		r.help()
		return Done
	}
	i := slices.IndexFunc(verbs, func(v verb) bool { return v.name == args[0] })
	if i < 0 {
		fmt.Fprintf(errs, "store: there is no such command. %s store help lists them.\n", r.program) // the word can be a secret
		return Usage
	}
	v := verbs[i]
	r.verb = v.name
	if !r.take(v, args[1:]) {
		fmt.Fprintf(errs, "store: %s does not take one of these options. Write it as: %s store %s\n", v.name, r.program, v.usage())
		return Usage
	}
	if len(r.names) < v.least || len(r.names) > v.most {
		fmt.Fprintf(errs, "store: write it as: %s store %s\n", r.program, v.usage())
		return Usage
	}
	if err := v.do(r, ctx); err != nil {
		if errors.Is(err, backup.ErrFolderGone) {
			r.dir = r.folder(ctx)
		}
		fmt.Fprintln(errs, "store:", r.words(err))
		return Failed
	}
	return Done
}

type run struct {
	c       backup.Config
	app     string
	program string // what a person types before "store"
	set     *sqlitestore.Set
	out     io.Writer
	verb    string
	names   []string
	flags   []string
	today   []string // the files for which a person has agreed to go on without that of today
	from    string
	dir     string // where the backups are
}

// take sorts the words after the verb, and says whether the verb knows all of them.
func (r *run) take(v verb, words []string) bool {
	for _, a := range words {
		dir, is := strings.CutPrefix(a, from)
		file, yes := strings.CutPrefix(a, withoutToday)
		switch {
		case !strings.HasPrefix(a, "-"):
			r.names = append(r.names, a)
		case is && dir != "" && slices.Contains(v.flags, from):
			r.from = dir
		case yes && slices.Contains(v.flags, withoutToday) && slices.ContainsFunc(r.c.Store.Files, func(f sqlitestore.File) bool { return f.Name == file }):
			r.today = append(r.today, file)
		case !strings.HasSuffix(a, "=") && slices.Contains(v.flags, a):
			r.flags = append(r.flags, a)
		default:
			return false
		}
	}
	return true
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
		switch f {
		case from:
			f += "FOLDER"
		case withoutToday:
			f += "FILE"
		}
		all = append(all, "["+f+"]")
	}
	return strings.Join(all, " ")
}

const (
	withoutToday = "--without-today="
	withoutLog   = "--without-log"
	from         = "--from="
	many         = 99

	restoring = "restore"
	goingBack = "back"
)

var verbs = []verb{
	{name: "check", says: "reads every file of the store and says what is wrong. It runs no update.", do: (*run).check},
	{name: "backup", says: "makes a backup of every file.", do: (*run).backup},
	{name: "backups", flags: []string{from}, says: "lists the backups, the newest first, and what was replaced and can come back.", do: (*run).list},
	{name: restoring, args: "NAME...", least: 1, most: many, flags: []string{from, withoutToday}, says: "takes backups of the list back, one for each file, all of them or none. What was saved since is no longer in the store. It is set aside, and \"back\" returns to it.", do: (*run).restore},
	{name: goingBack, args: "[NAME]", most: 1, flags: []string{withoutToday}, says: "returns to how the store was before the last update, restore or reset, or to an older one that \"backups\" lists.", do: (*run).back},
	{name: "confirm", args: "FILE", least: 1, most: 1, flags: []string{withoutLog}, says: "takes a file that you have moved here together with its log. With " + withoutLog + " it takes one that you have opened with another SQLite program.", do: (*run).confirm},
	{name: "reset", args: "FILE...", least: 1, most: many, says: "puts new, empty files in the place of these. What was in them is set aside, and \"back\" returns to it.", do: (*run).reset},
}

func (r *run) say(format string, args ...any) { fmt.Fprintf(r.out, format+"\n", args...) }

func (r *run) help() {
	if r.keyGone() {
		r.say("The file with the key of %s is not in its place. If %[1]s is running and had the key when it started, it alone still has it: put the file back before you stop it.\n", r.app)
	} else {
		r.say("Stop %s before you use these commands.\n", r.app)
	}
	for _, v := range verbs {
		r.say("%s store %s\n    %s", r.program, v.usage(), v.says)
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
			r.say("%s: damaged. Take a backup back: %s store backups lists them.", x.File, r.program)
			for _, p := range x.Problems {
				r.say("    %s", p)
			}
		case x.Behind:
			r.say("%s: in order. The next start of this version updates it. If that start fails, the version before still works.", x.File)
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
	c := r.c
	c.KeepAll = func() bool { return true } // how many stay is a setting of the app, which nobody has read here
	b, err := backup.New(c)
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

func (r *run) backups() (*backup.Backups, error) {
	b, err := backup.New(r.c)
	if err == nil && r.from != "" {
		b = b.From(r.from)
	}
	return b, err
}

// folder is where the backups are.
func (r *run) folder(ctx context.Context) string {
	b, err := r.backups()
	if err != nil {
		return ""
	}
	f, _ := b.List(ctx) // it names the folder even when that is gone
	return f.Dir
}

func (r *run) list(ctx context.Context) error {
	b, err := r.backups()
	if err != nil {
		return err
	}
	f, err := b.List(ctx)
	for _, x := range f.Backups {
		r.say("%s", line(x))
	}
	if err == nil && len(f.Backups) == 0 {
		r.say("There is no backup in %s.", f.Dir)
	}
	if r.from == "" && len(f.Backups) == 0 {
		r.elsewhere(ctx, b, f.Dir)
	}
	past, e := sqlitestore.Earlier(ctx, r.c.Store)
	for _, x := range past {
		until := x.Until.Format(time.DateOnly)
		if time.Until(x.Until) < 0 {
			until = "the next start at which every file opens"
		}
		if x.By == "update" {
			until += ", or until the room is needed"
		}
		switch {
		case errors.Is(x.Fits, sqlitestore.ErrOlder):
			until += "  only the version from before that update goes back to it"
		case errors.Is(x.Fits, sqlitestore.ErrDamaged):
			until += "  its file " + sqlitestore.FileOf(x.Fits) + " is damaged, and comes back as it is"
		case x.Fits != nil:
			until += "  this version cannot go back to it"
		}
		r.say("%s  replaced at %s by: %s  %s  stays until %s", x.Name, x.At.Format(time.DateTime+" MST"), x.By, strings.Join(x.Files, ", "), until)
	}
	return errors.Join(err, e)
}

// elsewhere lists the backups in the other folders that are mounted. After a loss the app's own
// folder is often empty, and nobody remembers which one had been chosen.
func (r *run) elsewhere(ctx context.Context, b *backup.Backups, own string) {
	at, err := sqlitestore.Left(ctx, r.c.Store)
	for _, dir := range at {
		if dir == own {
			continue
		}
		f, e := b.From(dir).List(ctx)
		if errors.Is(e, sqlitestore.ErrSilent) || !errors.Is(e, backup.ErrFolderGone) { // one is the file with the key
			err = errors.Join(err, e)
		}
		if len(f.Backups) == 0 {
			continue
		}
		r.say("In %s. To take one back, add %s:", dir, quoted(from+dir))
		for _, x := range f.Backups {
			r.say("%s", line(x))
		}
	}
	if err != nil {
		r.say("Not every folder that can have backups could be read: %v", err)
	}
}

// quoted is a word as a person has to type it, in a shell.
func quoted(word string) string {
	if !strings.ContainsAny(word, " \t\n\"'`$&|;<>()*?[]#~\\!{}") {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}

func line(x backup.Backup) string {
	s := fmt.Sprintf("%s  %s  %.1f MB  %s", x.Name, x.Made.Format(time.DateTime+" MST"), float64(x.Bytes)/(1<<20), x.Why)
	if x.Fits == backup.StoreNoAccess {
		return fmt.Sprintf("%s  cannot be taken back yet: user %d may not read it", s, os.Getuid())
	}
	if x.Fits != "" {
		s = fmt.Sprintf("%s  cannot be taken back: %s", s, x.Fits)
	}
	return s
}

func (r *run) restore(ctx context.Context) error {
	b, err := r.backups()
	if err != nil {
		return err
	}
	if err := b.Restore(ctx, backup.Choice{Names: r.names, WithoutToday: r.today}); err != nil {
		return err
	}
	start := "Start " + r.app
	if r.hasSecrets() {
		start += ": it says which passwords and keys it needs again"
	}
	r.say("Taken back. %s. %s", start, r.setAside(ctx))
	r.settings(ctx)
	return nil
}

// settings says what the app goes by from its next start on. What was brought back is there
// in any case, so an error is only told.
func (r *run) settings(ctx context.Context) {
	var lines []string
	for _, f := range r.c.Store.Files {
		all := r.c.Settings[f.Name]
		if all == nil {
			continue
		}
		if err := sqlitestore.ReadClosed(ctx, r.c.Store, f.Name, func(ctx context.Context, tx *sqlitestore.Tx) error {
			some, err := all.Lines(ctx, tx)
			lines = append(lines, some...)
			return err
		}); err != nil {
			r.say("\nThis is done, but the settings in %s cannot be shown here: %v", f.Name, err)
		}
	}
	if len(lines) == 0 {
		return
	}
	r.say("\nThe settings that count from the next start on. You change them in %s:", r.app)
	for _, l := range lines {
		r.say("  %s", l)
	}
}

// setAside says where what was replaced is now.
func (r *run) setAside(ctx context.Context) string {
	past, err := sqlitestore.Earlier(ctx, r.c.Store)
	if err != nil || len(past) == 0 {
		return ""
	}
	return fmt.Sprintf("What was there before stays until %s, and %s store back returns to it.", past[0].Until.Format(time.DateOnly), r.program)
}

func (r *run) back(ctx context.Context) error {
	b, err := r.backups()
	if err != nil {
		return err
	}
	to := backup.Newest
	if len(r.names) > 0 {
		to = r.names[0]
	}
	if err := b.Restore(ctx, backup.Choice{Back: to, WithoutToday: r.today}); err != nil {
		return err
	}
	r.say("Done. %s A newer version has to do that itself if it has updated the store.", r.setAside(ctx))
	r.settings(ctx)
	return nil
}

func (r *run) confirm(ctx context.Context) error {
	log := slices.Contains(r.flags, withoutLog)
	if err := sqlitestore.Confirm(ctx, r.c.Store, r.names[0], log); err != nil {
		return err
	}
	r.say("%s: taken.", r.names[0])
	if log {
		r.say("Look whether the newest entries are in it. If not, take a backup back.")
	}
	return nil
}

func (r *run) reset(ctx context.Context) error {
	b, err := r.backups()
	if err != nil {
		return err
	}
	if err := b.Reset(ctx, r.names...); err != nil {
		return err
	}
	r.say("%s: new and empty. %s", strings.Join(r.names, ", "), r.setAside(ctx))
	return nil
}

// sentence is what a person can do about an error.
type sentence struct {
	is   error
	says string
}

// keyGone says that a stop of the app would lose its key.
func (r *run) keyGone() bool { return r.c.KeyGone != nil && r.c.KeyGone() }

// running is for a command that has found the app running.
func (r *run) running() string {
	if r.keyGone() {
		return r.app + " is running, and the file with its key is not in its place. If it had the key when it started, it alone still has it, and a stop would lose it: put the file back first. If it says that the file was missing at its start, stop it. Nothing was changed."
	}
	return r.app + " is running. Stop it first."
}

// hasSecrets says that a backup leaves passwords or keys of the app out.
func (r *run) hasSecrets() bool {
	return slices.ContainsFunc(r.c.Store.Files, func(f sqlitestore.File) bool {
		return slices.ContainsFunc(f.Parts, func(p sqlitestore.Part) bool { return len(p.Secret)+len(p.Sealed) > 0 })
	})
}

// words says what a person can do about an error of this command.
func (r *run) words(err error) string {
	such := ""
	if r.hasSecrets() {
		such = ", such as passwords for other services"
	}
	app, program := r.app, r.program
	today, file := errors.Is(err, sqlitestore.ErrToday), sqlitestore.FileOf(err)
	switch {
	case today && errors.Is(err, sqlitestore.ErrLogAlone):
		return explain(app, program, sqlitestore.ErrLogAlone)
	case today && r.verb == goingBack:
		return "this version cannot read all of today's file " + file + ". Who or what was removed since, such as a person or an API key, would be there again. If that is fine: add " + withoutToday + file + ", and look through them afterwards."
	case today: // why today's file cannot be read is not the question here
		return "this version cannot read today's file " + file + ". What only that has would be lost" + such + ". If that is fine: add " + withoutToday + file + "."
	case r.verb == restoring && errors.Is(err, sqlitestore.ErrNewer):
		return "a newer version of " + app + " made this backup. Install that version, then take it back."
	case r.verb == restoring && errors.Is(err, sqlitestore.ErrDamaged):
		return "this backup is damaged. Nothing was changed. Take another one."
	case errors.Is(err, filesafe.ErrNotOwned): // whatever could not be read because of it
		return "the store belongs to another user than this command runs as. Run it as the user " + app + " runs as. docker compose run does that."
	case errors.Is(err, fs.ErrPermission):
		return mayNot(app, err)
	}
	own := cmp.Or(r.c.Dir, filepath.Join(filepath.Dir(filepath.Clean(r.c.Store.Dir)), "backups"))
	for _, x := range []sentence{
		{sqlitestore.ErrLocked, r.running()},
		{sqlitestore.ErrForeign, "somebody has changed this backup: it has tables or triggers that " + app + " never makes. Nothing was changed. Take another one."},
		{sqlitestore.ErrOlder, "an older version of " + app + " wrote what was before. Run this command with that version."},
		{sqlitestore.ErrNothingBefore, "there is nothing to go back to."},
		{backup.ErrNotOurs, "there is no such backup. " + program + " store backups lists them."},
		{backup.ErrFolderGone, "the folder for the backups, " + r.dir + ", is not there. Is the share mounted? What was made before that folder was chosen: " + program + " store backups " + from + own},
	} {
		if errors.Is(err, x.is) {
			return x.says
		}
	}
	return explain(app, program, err)
}

// mayNot says what to do about rights: those of one backup, or of this command.
func mayNot(app string, err error) string {
	if errors.Is(err, backup.ErrNoAccess) {
		return fmt.Sprintf("this backup is there, and user %d may not read it. Nothing was changed. On the host, give that user the file, then take it back.", os.Getuid())
	}
	return fmt.Sprintf("user %d, whom this command runs as, cannot read or write there. Run it as the user %s runs as. docker compose run does that. If it is that user already, the files belong to another one. %s", os.Getuid(), app, giveIt)
}

const giveIt = "On the host, give that user the data folder and everything in it."

// Explain says what a person can do about a store that does not open: about an error of
// [sqlitestore.Open] or [sqlitestore.Set.DB], for the line the app logs then. app is the
// app's name. The sentences name the commands of this package, and a folder
// only where a person has to change something about it.
func Explain(app string, err error) string { return explain(app, app, err) }

func explain(app, program string, err error) string {
	if place := sqlitestore.PlaceOf(err); place != "" && errors.Is(err, fs.ErrPermission) {
		return fmt.Sprintf("%s runs as user %d, who may not look into %s. Backups can be in there, so it makes no new store beside them. On the host, give that user this folder and everything in it.", app, os.Getuid(), place)
	}
	for _, x := range []sentence{
		{sqlitestore.ErrLocked, app + " is running. Stop it first."},
		{sqlitestore.ErrLogAlone, "the file is gone, and its log beside it, whose name ends in -wal, can hold the newest data. Put the very file back that was there, for an older copy or a backup does not fit this log. If it is lost: move the log to another folder and keep it there, then take a backup back."},
		{sqlitestore.ErrNotMounted, "the data folder is not mounted: what " + app + " saves would be gone with the container. Mount a folder of the machine or a volume with a name there. Only to try " + app + ", mount a tmpfs. " + err.Error()},
		{sqlitestore.ErrLost, "the data of " + app + " is gone, and a backup or its key is still there. Is the right disk mounted? If it is: " + program + " store backups lists the backups, and " + program + " store restore NAME takes one back, with the " + from + "FOLDER that the list names, if it names one. To begin with nothing: " + program + " store reset FILE, which leaves the backups where they are, for another " + app + " can use the same folder. Without a command line, and only when no other one uses them: move the folder of the backups and the key file somewhere else."},
		{sqlitestore.ErrExists, "the folder has files of a store already, so it makes no new one. If the data is gone: " + program + " store backups lists what can come back. To begin with nothing: " + program + " store reset FILE."},
		{sqlitestore.ErrMissing, "there is no such file. Is the disk mounted? Else take a backup back: " + program + " store backups lists them."},
		{sqlitestore.ErrSilent, "a folder with backups does not answer. Is the share there? Nobody can tell whether " + app + " had data before, so it makes no new store."},
		{sqlitestore.ErrNetworkFolder, "the folder is on a network share. The store needs a local disk. Backups may be on a share."},
		{sqlitestore.ErrCopied, "this is a copy of a file that was in use. If you have moved or copied it here with its log, whose name ends in -wal: " + program + " store confirm FILE. Else take a backup back."},
		{sqlitestore.ErrLogMissing, "its log, whose name ends in -wal, is gone with its newest data, or it is a copy of a file that was in use. If you still have that very log, put it back beside the file, and never one from an older copy, which would undo newer data. If you have opened the file with another SQLite program: " + program + " store confirm FILE " + withoutLog + ". Else take a backup back."},
		{sqlitestore.ErrNewer, "a newer version of " + app + " wrote it. Install that version again, or: " + program + " store back. What was saved since the update is then set aside."},
		{sqlitestore.ErrRule, "what is stored does not fit this version. Nothing was changed, and the version before still works. " + err.Error()},
		{sqlitestore.ErrNoRoom, err.Error() + ". What was set aside takes room too: " + program + " store backups lists it, and its folder can be deleted."},
		{sqlitestore.ErrFull, "the disk is full. Make room, then try again."},
		{filesafe.ErrNotOwned, fmt.Sprintf("the store belongs to another user than %d, whom %s runs as. %s", os.Getuid(), app, giveIt)},
		{fs.ErrPermission, fmt.Sprintf("%s runs as user %d, who cannot read or write there. %s", app, os.Getuid(), giveIt)},
		{sqlitestore.ErrDamaged, "damaged. Take a backup back: " + program + " store backups lists them."},
	} {
		if errors.Is(err, x.is) {
			return x.says
		}
	}
	return err.Error()
}
