package sqlitestore

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cplieger/go/sqlitestore/internal/silent"
)

// partial begins the name of a backup that is not finished. A backup tool leaves
// such files out.
const partial = ".partial-"

// scratchName is the folder SQLite makes a backup in, inside the live one. The
// folder of the backups may be a network share, where its locks do not work.
const scratchName = "scratch"

// Backup writes the file as it is at one moment to a new file at to, while saves
// go on. It holds every table. Rows of the tables in [Part.NoBackup] are left
// out, and columns in [Part.Secret] are NULL. The file has its name only when it
// is whole, checked and on the disk, and its folder has to exist.
func (d *DB) Backup(ctx context.Context, to string) error { return d.BackupWith(ctx, to, nil) }

// BackupWith is [DB.Backup] with a word about the backup in it, for [Look]. about
// is called with the path of the finished copy, and with q to read it, before the
// backup has its name. The copy has nothing in it that stays out. An error of
// about ends the backup, and nothing is left of it.
func (d *DB) BackupWith(ctx context.Context, to string, about func(ctx context.Context, path string, q Queryer) (string, error)) (err error) {
	if !filepath.IsAbs(to) {
		return errors.New("sqlitestore: a backup needs an absolute path")
	}
	u, e := d.enter("backup")
	if e != nil {
		return e
	}
	defer d.leave(u)
	ctx, ended := d.long(ctx)
	defer ended(&err)
	done, err := d.noBackup(ctx)
	if err != nil {
		return err
	}
	defer done()
	if e := d.inPlace(); e != nil {
		return e
	}
	// The first copy still holds every secret, so it lies in the live folder,
	// which no backup tool takes, and goes at the next start at the latest.
	room := filepath.Join(d.dir, scratchName)
	if e := os.Mkdir(room, 0o700); e != nil && !errors.Is(e, fs.ErrExist) {
		return plain(e)
	}
	all, wanted := filepath.Join(room, rand.Text()), filepath.Join(room, rand.Text())
	mine := partial + d.name + "." + d.in.id + "." // another app can have its backups in the same folder
	there := filepath.Join(filepath.Dir(to), mine+rand.Text())
	// The folder may be on a share that has gone silent, and the app has to end all the same.
	share := func(do ...func() error) error {
		_, e := silent.Let(ctx, func() (none struct{}, _ error) { return none, inOrder(do...) })
		return e
	}
	defer func() { err = errors.Join(err, remove(all, wanted)) }()
	return inOrder(
		func() error {
			return share(func() error { return isFree(to) }, func() error { return removeOld(filepath.Dir(to), mine) })
		},
		func() error { return enoughFor(room, d.path, walOf(d.path)) },
		func() error { return copyInto(ctx, d.path, writing, all) },
		d.inPlace, // else it can have been another file
		func() error { return d.strip(ctx, all) },
		func() error { return enoughForUsed(ctx, room, all) },
		// Written anew, so that no page of a row taken out is left in it.
		func() error { return copyInto(ctx, all, scratch, wanted) },
		func() error { return remove(all) }, // its room is needed
		func() error { return putAbout(ctx, wanted, about) },
		func() error { return whole(ctx, wanted, scratch) },
		func() error {
			return share(func() error {
				e := inOrder(
					func() error { return enoughFor(filepath.Dir(to), wanted) },
					func() error { return copyUntil(ctx, wanted, there) },
					func() error { return sameBytes(ctx, wanted, there) },
					ctx.Err, // nobody waits for it any more
					func() error { return publish(there, to) },
					func() error { return syncFolder(filepath.Dir(to)) },
				)
				if e != nil {
					e = errors.Join(e, remove(there))
				}
				return e
			})
		},
	)
}

func isFree(p string) error {
	here, err := exists(p)
	if here {
		err = ErrExists
	}
	return err
}

// removeOld removes what a backup that was cut short has left.
func removeOld(dir, mine string) error {
	left, err := list(dir, func(name string) bool { return strings.HasPrefix(name, mine) })
	if err != nil {
		return err
	}
	return remove(left...)
}

// noBackup waits until no backup runs, and lets none begin before done. Inside a read or a
// save it does not wait: a rewrite may be what it would wait for, and that for the read.
func (d *DB) noBackup(ctx context.Context) (done func(), err error) {
	done = func() { <-d.backing }
	if ctx.Value(insideR{d}) != nil {
		select {
		case d.backing <- struct{}{}:
			return done, nil
		default:
			return nil, ErrBusy
		}
	}
	select {
	case d.backing <- struct{}{}:
		return done, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// spare stays free while a backup is made: on a full disk the app could not save.
const spare = 64 << 20

// enoughFor says whether a folder's disk can take a copy of these files.
func enoughFor(dir string, files ...string) error {
	need := int64(spare)
	for _, p := range files {
		st, err := os.Stat(p)
		if err != nil {
			return plain(err)
		}
		need += st.Size()
	}
	return enough(dir, need)
}

// enoughForUsed is that for what is left in a file after rows were taken out.
func enoughForUsed(ctx context.Context, dir, p string) error {
	var n int64
	err := with(ctx, p, scratch, func(c *conn) (err error) { n, err = used(ctx, c); return err })
	if err != nil {
		return err
	}
	return enough(dir, n+spare)
}

// used is what a file takes without its free pages.
func used(ctx context.Context, c *conn) (n int64, err error) {
	err = c.QueryRowContext(ctx, "select (page_count - freelist_count) * page_size from pragma_page_count, pragma_freelist_count, pragma_page_size").Scan(&n)
	return n, err
}

func putAbout(ctx context.Context, p string, about func(ctx context.Context, path string, q Queryer) (string, error)) error {
	if about == nil {
		return nil
	}
	return with(ctx, p, scratch, func(c *conn) error {
		text, err := about(ctx, p, c)
		if err != nil {
			return err
		}
		return c.do(ctx, "create table sqlitestore_about(text text not null) strict; insert into sqlitestore_about values(?1)", text)
	})
}

// with opens a file, runs do and closes it.
func with(ctx context.Context, p string, as role, do func(*conn) error) error {
	c, err := openConn(ctx, p, as)
	if err != nil {
		return err
	}
	return errors.Join(known(do(c)), c.close())
}

func copyInto(ctx context.Context, from string, as role, to string) error {
	if err := put(eof{}, to); err != nil { // SQLite takes an empty file, which nobody else can read
		return err
	}
	return with(ctx, from, as, func(c *conn) error { return c.do(ctx, "vacuum into ?", to) })
}

func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func texts(ctx context.Context, q Queryer, query string, args ...any) ([]string, error) {
	return All(ctx, q, func(r *sql.Rows) (s string, err error) { err = r.Scan(&s); return s, err }, query, args...)
}

// searchTable is an FTS5 table. over is set when its text lies in another table, which
// text names in lower case and without spaces, blind when it keeps no text at all.
type searchTable struct {
	name, text  string
	over, blind bool
}

func searchTables(ctx context.Context, q Queryer) ([]searchTable, error) {
	all, err := All(ctx, q, func(r *sql.Rows) (t [2]string, err error) { err = r.Scan(&t[0], &t[1]); return t, err }, "select name, sql from sqlite_schema where type = 'table' and sql like 'create virtual%'")
	var search []searchTable
	for _, t := range all {
		// How a declaration is laid out is up to its author. One that cannot be
		// read is refused: an index of words nobody knows of would go into a backup.
		text := strings.ToLower(strings.Join(strings.Fields(t[1]), ""))
		_, options, is := strings.Cut(text, "usingfts5(")
		if !is && strings.Contains(text, "fts5") || strings.Contains(text, "/*") || strings.Contains(text, "--") {
			return nil, fmt.Errorf("%w: declare %q with USING fts5(...) and without a comment", ErrConfig, t[0])
		}
		_, content, outside := strings.Cut(","+options, ",content=")
		if is {
			blind := outside && (strings.HasPrefix(content, "''") || strings.HasPrefix(content, `""`))
			search = append(search, searchTable{t[0], unquoted(content), outside && !blind, blind})
		}
	}
	return search, err
}

// unquoted is the name that a declaration goes on with.
func unquoted(text string) string {
	if text == "" {
		return ""
	}
	ends := map[byte]string{'\'': "'", '"': `"`, '`': "`", '[': "]"}[text[0]]
	if ends == "" {
		return text[:strings.IndexAny(text+",", ",)")]
	}
	name, _, _ := strings.Cut(text[1:], ends)
	return name
}

// leavesOut looks at what the parts want to leave out of a backup, so that a
// mistake shows at the first start and not in the night of the first backup.
func leavesOut(ctx context.Context, c *conn, f File) error {
	var out []string
	for _, p := range f.Parts {
		if err := p.exists(ctx, c); err != nil {
			return err
		}
		out = append(out, p.NoBackup...)
	}
	if err := numbered(ctx, c); err != nil {
		return err
	}
	return Each(ctx, c, func(r *sql.Rows) error {
		var from, to string
		err := r.Scan(&from, &to)
		is := func(name string) bool {
			return slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, name) })
		}
		if err == nil && is(to) && !is(from) {
			err = fmt.Errorf("%w: a backup would hold the rows of %q without those of %q they point at", ErrConfig, from, to)
		}
		return err
	}, `select t.name, k."table" from sqlite_schema t, pragma_foreign_key_list(t.name) k where t.type = 'table'`)
}

// numbered looks at the tables that search tables take their text from. SQLite may give
// the rows of one without a number of its own new ones when it writes a file anew, and
// then the search finds the wrong rows.
func numbered(ctx context.Context, c *conn) error {
	search, err := searchTables(ctx, c)
	for _, t := range search {
		if err != nil || !t.over {
			continue
		}
		var bare []string
		bare, err = texts(ctx, c, "select t.name from sqlite_schema t where t.type = 'table' and lower(replace(t.name, ' ', '')) = ? and (select count(*) != 1 or max(type) != 'INTEGER' collate nocase from pragma_table_info(t.name) where pk > 0)", t.text)
		if err == nil && len(bare) > 0 {
			err = fmt.Errorf("%w: %q takes its text from %q, which has no INTEGER PRIMARY KEY", ErrConfig, t.name, bare[0])
		}
	}
	return err
}

// exists looks for the tables and columns that a part names.
func (p *Part) exists(ctx context.Context, c *conn) error {
	for _, t := range p.NoBackup {
		if is, err := texts(ctx, c, "select name from sqlite_schema where type = 'table' and name = ?", t); err != nil || len(is) == 0 {
			return errors.Join(fmt.Errorf("%w: NoBackup of %q names %q, which is no table", ErrConfig, p.Name, t), err)
		}
	}
	for _, s := range p.Secret {
		t, col, _ := strings.Cut(s, ".")
		if is, err := texts(ctx, c, `select t.name from sqlite_schema t, pragma_table_info(t.name) c where t.type = 'table' and t.name = ? and c.name = ? and not c."notnull" and not c.pk`, t, col); err != nil || len(is) == 0 {
			return errors.Join(fmt.Errorf("%w: Secret of %q names %q, which is no column that can be NULL", ErrConfig, p.Name, s), err)
		}
	}
	for _, s := range p.Sealed {
		t, col, _ := strings.Cut(s, ".")
		if !slices.Contains(p.Secret, s) && !slices.Contains(p.NoBackup, t) {
			return fmt.Errorf("%w: Sealed of %q names %q, which would go into a backup: name it in Secret too, or its table in NoBackup", ErrConfig, p.Name, s)
		}
		if is, err := texts(ctx, c, "select t.name from sqlite_schema t, pragma_table_info(t.name) c where t.type = 'table' and t.name = ? and c.name = ?", t, col); err != nil || len(is) == 0 { // of a table in NoBackup
			return errors.Join(fmt.Errorf("%w: Sealed of %q names %q, which is no column", ErrConfig, p.Name, s), err)
		}
	}
	return nil
}

type trigger struct{ name, sql string }

// strip takes out of a copy what a backup does not hold.
func (d *DB) strip(ctx context.Context, p string) error {
	return with(ctx, p, scratch, func(c *conn) error {
		if err := leaveOut(ctx, c, d.parts, true); err != nil {
			return err
		}
		return c.do(ctx, "drop table if exists sqlitestore_from; drop table if exists sqlitestore_keys; drop table if exists sqlitestore_lost") // of this machine alone
	})
}

// leaveOut empties what the parts keep out of a backup, and with notes also what
// SQLite has noted about the rows.
func leaveOut(ctx context.Context, c *conn, parts []Part, notes bool) error {
	triggers, err := All(ctx, c, func(r *sql.Rows) (t trigger, err error) { err = r.Scan(&t.name, &t.sql); return t, err }, "select name, sql from sqlite_schema where type = 'trigger'")
	if err != nil {
		return err
	}
	search, err := searchTables(ctx, c)
	if err != nil {
		return err
	}
	stats, err := texts(ctx, c, "select name from sqlite_schema where name glob 'sqlite_stat*' and ?", notes)
	if err != nil {
		return err
	}
	return c.inTx(ctx, func() error {
		for _, q := range stripping(parts, triggers, search, stats) {
			if err := c.do(ctx, q); err != nil {
				return fmt.Errorf("sqlitestore: %.60s: %w", q, err)
			}
		}
		return nil
	})
}

func stripping(parts []Part, triggers []trigger, search []searchTable, stats []string) (do []string) {
	for _, t := range triggers { // they would act on every row taken out
		do = append(do, "drop trigger "+quote(t.name))
	}
	kind := map[string]searchTable{}
	for _, t := range search {
		kind[t.name] = t
		if t.over {
			do = append(do, tell(t.name, "delete-all"))
		}
	}
	for _, p := range parts {
		do = append(do, p.leaveOut(kind)...)
	}
	for _, t := range triggers {
		do = append(do, t.sql)
	}
	for _, t := range stats { // SQLite's own notes hold values of columns with an index
		do = append(do, "drop table "+quote(t))
	}
	// A backup is no file a running app has open.
	return append(do, "pragma application_id=0")
}

func (p *Part) leaveOut(kind map[string]searchTable) (do []string) {
	var changed []string
	for _, t := range p.NoBackup {
		switch {
		case kind[t].blind:
			do = append(do, tell(t, "delete-all"))
		case !kind[t].over:
			do = append(do, "delete from "+quote(t))
			changed = append(changed, t)
		}
	}
	for _, s := range p.Secret {
		t, col, _ := strings.Cut(s, ".")
		do = append(do, fmt.Sprintf("update %s set %s = null", quote(t), quote(col)))
		changed = append(changed, t)
	}
	for _, t := range changed {
		if _, is := kind[t]; is { // its index still has the words of the rows
			do = append(do, tell(t, "rebuild"))
		}
	}
	return do
}

// tell is a command to a search table.
func tell(table, what string) string {
	return fmt.Sprintf("insert into %s(%[1]s) values('%s')", quote(table), what)
}

// whole reads all of a file and checks it.
func whole(ctx context.Context, p string, as role) error {
	return with(ctx, p, as, func(c *conn) error { return sound(ctx, c) })
}

func sound(ctx context.Context, c *conn) error {
	problems, err := check(ctx, c)
	if err == nil && len(problems) > 0 {
		err = fmt.Errorf("%w: %s", ErrDamaged, strings.Join(problems, "; "))
	}
	return err
}

func check(ctx context.Context, c *conn) ([]string, error) {
	problems, err := texts(ctx, c, "pragma integrity_check(20)")
	if err != nil {
		return nil, known(err)
	}
	if slices.Equal(problems, []string{"ok"}) {
		problems = nil
	}
	err = links(ctx, c)
	if errors.Is(err, ErrRule) {
		return append(problems, err.Error()), nil
	}
	return problems, err
}

// Check reads the whole file and returns what is wrong with it: damage SQLite
// finds, and links to rows that are not there. No problem is an empty list. It
// takes as long as reading the file does, and saves go on beside it. It waits for a backup
// under way, and lets none begin. [State.DamagedSince]
// has the outcome until the next one.
func (d *DB) Check(ctx context.Context) (problems []string, err error) {
	u, e := d.enter("check")
	if e != nil {
		return nil, e
	}
	defer d.leave(u)
	ctx, ended := d.long(ctx)
	defer ended(&err)
	done, err := d.noBackup(ctx) // nor a rewrite, whose log could not get shorter
	if err != nil {
		return nil, err
	}
	defer done()
	if e := d.inPlace(); e != nil {
		return nil, e
	}
	err = with(ctx, d.path, reading, func(c *conn) (err error) {
		problems, err = check(ctx, c)
		return err
	})
	if e := d.inPlace(); e != nil { // it can have been another file
		return nil, e
	}
	d.judged(problems, err)
	return problems, err
}

// judged keeps what a check says, when it says anything about the file.
func (d *DB) judged(problems []string, err error) {
	switch {
	case err == nil:
		d.found(problems)
	case errors.Is(err, ErrDamaged):
		d.found([]string{err.Error()})
	}
}

// Restoring names a backup and the file it takes the place of.
type Restoring struct {
	File   string
	Backup string
	// WithoutToday goes on after [ErrToday]. Then a part that cannot read the file
	// of today keeps nothing of it: keys, and whatever [Part.Restored] would take
	// over. A person decides that.
	WithoutToday bool
}

// ErrOther says that a backup is of another file of the app.
var ErrOther = errors.New("sqlitestore: this is a backup of another file")

// ErrForeign says that a backup has a table, a trigger or a view that the steps of the
// app do not make. Somebody has changed it, and nothing of it is taken.
var ErrForeign = errors.New("sqlitestore: this backup has tables or triggers that the app has not made, so somebody has changed it")

// ErrToday says that nothing of the file of today could be kept: it is damaged,
// another version of the app wrote it, or only its log is left.
var ErrToday = errors.New("sqlitestore: this version cannot read the file of today, and what it alone holds would be lost")

// Restore puts backups in the place of files, all of them or none: an app with two
// files takes back the two of one night. Each goes through the steps it lacks, no
// number is given a second time, search tables are filled, and every
// [Part.Restored] runs. The store is closed while Restore runs, a power cut leaves
// the old files or the new ones, and [Back] returns to the old ones, where there
// were any.
func Restore(ctx context.Context, c Config, all ...Restoring) error {
	s, err := take(ctx, c, true)
	if err != nil {
		return err
	}
	defer s.release()
	in := make([]*incoming, 0, len(all))
	defer func() {
		for _, x := range in {
			go x.backup.Close() //nolint:errcheck // it was only read, and a share can hang here too
		}
	}()
	var files []changed
	var need int64
	for i, r := range all {
		if slices.ContainsFunc(all[:i], func(o Restoring) bool { return o.File == r.File }) {
			return fmt.Errorf("sqlitestore: two backups for the file %q", r.File)
		}
		x, err := s.receive(ctx, r)
		if err != nil {
			return &fileError{r.File, err}
		}
		in, files, need = append(in, x), append(files, x.as), need+x.need
	}
	if err := s.enough(need); err != nil {
		return err
	}
	return s.change(change{By: byRestore, Files: files}, func(copies string) error {
		for _, x := range in {
			if err := s.bringIn(ctx, x, x.as.readable(copies)); err != nil {
				return &fileError{x.file.Name, err}
			}
		}
		return nil
	})
}

// incoming is a backup that was looked at.
type incoming struct {
	file   File
	backup *os.File
	as     changed
	known  bool  // this version has written today's file
	goOn   bool  // without it, when it turns out to be damaged
	need   int64 // room for it and for the copy of today's
}

// receive looks at a backup and at the file whose place it takes. The backup stays
// open, so that nothing takes its place before it is copied.
func (s *Set) receive(ctx context.Context, r Restoring) (*incoming, error) {
	i := slices.IndexFunc(s.c.Files, func(f File) bool { return f.Name == r.File })
	if i < 0 {
		return nil, errors.New("no such file in this store")
	}
	here, bad, err := s.settled(ctx, r.File)
	why := bad
	if errors.Is(err, ErrLogAlone) {
		why, err = err, nil
	}
	if err != nil {
		return nil, err
	}
	if here && bad == nil {
		if ok, _, e := s.current(ctx, s.path(r.File), s.c.Files[i]); !ok {
			why = cmp.Or(e, errors.New("it has not gone through all steps of this version"))
		}
	}
	if why != nil && !r.WithoutToday {
		return nil, fmt.Errorf("%w: %w", ErrToday, why)
	}
	x := &incoming{file: s.c.Files[i], as: changed{Name: r.File, New: !here, Bad: bad != nil}, known: here && why == nil, goOn: r.WithoutToday}
	if x.backup, err = silent.Call(ctx, silent.Look, func() (*os.File, error) { return os.Open(r.Backup) }); err != nil {
		return nil, plain(err)
	}
	if _, err := silent.Call(ctx, silent.Look, func() (none struct{}, err error) { return none, x.look(s.path(r.File)) }); err != nil {
		go x.backup.Close() //nolint:errcheck // as in Restore
		return nil, err
	}
	return x, nil
}

func (x *incoming) look(today string) error {
	mark, err := markIn(x.backup)
	if err != nil {
		return err
	}
	if mark != 0 {
		return ErrCopied
	}
	st, err := x.backup.Stat()
	if err != nil {
		return plain(err)
	}
	x.need = st.Size()
	if x.as.New || x.as.Bad { // then there is no copy of today's
		return nil
	}
	if st, err = os.Stat(today); err != nil {
		return plain(err)
	}
	x.need += st.Size()
	return nil
}

func (s *Set) bringIn(ctx context.Context, x *incoming, today string) error {
	p := s.path(x.file.Name)
	return inOrder(
		func() error { return remove(p, walOf(p), shmOf(p), noteOf(p)) },
		func() error { return putFromShare(ctx, x.backup, p) },
		func() error { return emptyLog(walOf(p)) },
		func() error { return syncPath(s.c.Dir) },
		func() error { return s.takeOver(ctx, x, today) },
		func() error { return syncPath(p) },
	)
}

// takeOver makes a restored file one of this version, with today's file at hand.
func (s *Set) takeOver(ctx context.Context, x *incoming, today string) error {
	f := x.file
	if err := s.witness(ctx, today); err != nil {
		return err
	}
	before, err := s.numbers(ctx, today, x.known && !x.goOn)
	if err != nil {
		return err
	}
	return with(ctx, s.path(f.Name), making, func(c *conn) error {
		h, in, err := readParts(ctx, c)
		if err != nil {
			return err
		}
		if in.this != f.Name {
			return fmt.Errorf("%w: it is of %q", ErrOther, in.this)
		}
		if _, err := s.judge(h, in, f); err != nil {
			return err
		}
		return inOrder(
			func() error { return s.asMade(ctx, c, f, h, s.in(scratchName)) },
			func() error { return sound(ctx, c) },
			func() error { return raise(ctx, c, before) }, // a step can add rows
			func() error { return keepAbout(ctx, c) },
			func() error { return s.run(ctx, c, f, h, false) },
			func() error { return raise(ctx, c, before) }, // and tables
			// Whoever made the file may not have kept to that.
			func() error { return leaveOut(ctx, c, f.Parts, false) },
			func() error { return refill(ctx, c) },
			func() error { return stayWith(ctx, c, today, x.as.New) },
			// Those of the machine that made the backup say nothing here.
			func() error {
				return c.do(ctx, "drop table if exists sqlitestore_keys; drop table if exists sqlitestore_lost")
			},
			func() error { return carryKeys(ctx, c, today, f.Parts) },
			func() error {
				of := func(p Part) hook { return p.Restored }
				err := s.hooks(ctx, c, f, today, of, false)
				if x.goOn && errors.Is(err, ErrToday) { // damaged further in
					err = s.hooks(ctx, c, f, "", of, false)
				}
				return err
			},
			func() error { return c.settle(ctx) },
		)
	})
}

// stayWith gives a restored file the identity of the one whose place it takes, or a
// new one where there was none: a second machine that begins with a backup of the
// first is another store. One whose file cannot be read goes on as the backup's.
func stayWith(ctx context.Context, c *conn, today string, isNew bool) error {
	id := rand.Text()
	if !isNew {
		if today == "" {
			return nil
		}
		err := with(ctx, today, reading, func(old *conn) error {
			return old.QueryRowContext(ctx, "select id from sqlitestore_store").Scan(&id)
		})
		if err != nil {
			return nil //nolint:nilerr // damaged further in
		}
	}
	return c.do(ctx, "update sqlitestore_store set id = ?", id)
}

// refill makes the index of every search table again from the text it is over.
func refill(ctx context.Context, c *conn) error {
	search, err := searchTables(ctx, c)
	for _, t := range search {
		if t.over {
			err = errors.Join(err, c.do(ctx, tell(t.name, "rebuild")))
		}
	}
	return err
}

// given is the highest number SQLite has given in each table.
func given(ctx context.Context, c *conn) (map[string]int64, error) {
	counting, err := texts(ctx, c, "select name from sqlite_schema where name = 'sqlite_sequence'")
	if err != nil || len(counting) == 0 { // no table counts
		return nil, err
	}
	all := map[string]int64{}
	err = Each(ctx, c, func(r *sql.Rows) (err error) {
		var table string
		var n int64
		err = r.Scan(&table, &n)
		all[table] = n
		return err
	}, "select name, seq from sqlite_sequence")
	return all, err
}

// raise sees to it that no number of before is given again.
func raise(ctx context.Context, c *conn, before map[string]int64) error {
	for table, n := range before {
		counts, err := texts(ctx, c, "select name from sqlite_schema where type = 'table' and name = ? and sql like '%autoincrement%'", table)
		if err != nil {
			return err
		}
		if len(counts) == 0 {
			continue
		}
		if err := c.do(ctx, "update sqlite_sequence set seq = max(seq, ?) where name = ?", n, table); err != nil {
			return err
		}
		if err := c.do(ctx, "insert into sqlite_sequence(name, seq) select ?1, ?2 where not exists (select 1 from sqlite_sequence where name = ?1)", table, n); err != nil {
			return err
		}
	}
	return nil
}

type hook = func(ctx context.Context, today, tx *Tx) error

// numbers are the highest that today's file has given. When it cannot be read and
// the parts do not need it either, a number can come again.
func (s *Set) numbers(ctx context.Context, today string, known bool) (n map[string]int64, err error) {
	if today == "" {
		return nil, nil
	}
	err = with(ctx, today, reading, func(old *conn) (err error) { n, err = given(ctx, old); return err })
	if err != nil && known {
		return nil, fmt.Errorf("%w: %w", ErrToday, err)
	}
	if err != nil {
		s.c.log().Warn("sqlitestore.numbers.unknown", "error", err)
	}
	return n, nil
}

// hooks lets every part take over what it has to, before the app runs. A part gets
// today's file when that has gone through just the steps the part has now. With all it is
// [ErrToday] when one does not.
func (s *Set) hooks(ctx context.Context, c *conn, f File, today string, of func(Part) hook, all bool) error {
	if today == "" {
		return s.runHooks(ctx, c, nil, nil, f, of)
	}
	return with(ctx, today, reading, func(old *conn) error {
		h, _, err := readParts(ctx, old)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrToday, err)
		}
		if all && slices.ContainsFunc(f.Parts, func(p Part) bool { return of(p) != nil && !h.knows(p) }) {
			return ErrToday
		}
		return s.runHooks(ctx, c, old, h, f, of)
	})
}

func (s *Set) runHooks(ctx context.Context, c, old *conn, h have, f File, of func(Part) hook) error {
	// As in the running app, a row takes along what hangs on it. Which comes first
	// does not matter: links looks at all of them at the end.
	if err := c.do(ctx, "pragma foreign_keys=1"); err != nil {
		return known(err)
	}
	return c.inTx(ctx, func() error {
		if err := c.do(ctx, "pragma defer_foreign_keys=1"); err != nil {
			return known(err)
		}
		for _, p := range f.Parts {
			do, today := of(p), old
			if do == nil {
				continue
			}
			if !h.knows(p) {
				today = nil
			}
			if err := s.step(ctx, c, Step{Do: func(ctx context.Context, tx *Tx) error { return s.besideToday(ctx, today, tx, do) }}); err != nil {
				return fmt.Errorf("sqlitestore: %s cannot take over what today's file has: %w", p.Name, err)
			}
		}
		return links(ctx, c)
	})
}

func (s *Set) besideToday(ctx context.Context, old *conn, tx *Tx, do hook) error {
	if old == nil {
		return do(ctx, nil, tx)
	}
	today := &Tx{c: old}
	old.app.Store(true)
	defer old.app.Store(false)
	err := s.guarded(func() error { return do(ctx, today, tx) })
	if e := today.end(); e != nil {
		return fmt.Errorf("%w: %w", ErrToday, e)
	}
	return err
}
