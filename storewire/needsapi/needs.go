package needsapi

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
)

// Part is the two tables, for one file of the app's store.
func Part() sqlitestore.Part {
	return sqlitestore.Part{Name: "needsapi", Steps: []sqlitestore.Step{{SQL: `
create table needs_mutes(
  code text not null,
  id text not null,
  mark text not null,
  muted_at integer not null,
  muted_by text not null,
  until_at integer,
  gone_at integer,
  primary key(code, id)
) strict, without rowid;
create table needs_seen(
  person text not null primary key,
  seen_at integer not null
) strict, without rowid;`}, {SQL: "alter table needs_mutes add column person text not null default ''"}, {SQL: `
create table needs_first(
  code text not null,
  id text not null,
  since integer not null,
  primary key(code, id)
) strict, without rowid;`}}}
}

// Entry is something that waits.
type Entry struct {
	// Since is when it began, by the facts of where it is, zero where nobody can say.
	Since time.Time
	// Up is when the app first knew of it. What came up after a person's last look is new
	// to them.
	Up time.Time
	// Code is what waits, a word of the app's own for each kind, and ID which one: the same
	// for as long as it is the same thing.
	Code, ID string
	// Mark is what happened there last, such as the newest commit. A mute holds for as long
	// as it is the same, so no mark comes back.
	Mark string
	// Person is whose it is alone, as [Config.Caller] names them, and empty for one that is
	// everybody's. Nobody else can mute it or end its mute, and to them it is not there. What
	// waits for several persons is an entry for each, with an ID of its own, such as "7@ada".
	Person string
	Level  Level
}

// OfCondition makes an entry of a condition, for an app with a list of its own that has them
// in it. It is another one when it begins anew, and when a warning becomes a problem.
func OfCondition(c *health.Condition) Entry {
	e := Entry{Since: c.Since, Code: c.Code, ID: c.ID, Level: Stale}
	if c.Level == health.LevelProblem {
		e.Level = Broken
	}
	e.Mark = string(e.Level) + " " + strconv.FormatInt(c.Since.Unix(), 10)
	// It has whole seconds, and may have come up at the end of this one.
	e.Up = c.Since.Truncate(time.Second).Add(time.Second - time.Millisecond)
	return e
}

// Config is what an app says about what waits.
type Config struct {
	// Open returns the store as it is open now, or nil, and File is the file of it that has
	// [Part].
	Open func() *sqlitestore.Set
	// Conditions is the one function behind the app's status: what is wrong now. Its Since is
	// when this start of the app found it: [Needs.Conditions] has the first time of all.
	// unasked are the codes of which nobody can tell now, such as those of a disk that does
	// not answer: they are not taken for over.
	Conditions func(ctx context.Context) (active []health.Condition, unasked []string, err error)
	// Entries is what waits besides, for an app that has a list of its own: it then serves
	// needs.list itself, over [Needs.Judge], and the call here is left out. It runs in the
	// save of a mute, so read File through tx. It answers the entries of all persons, and
	// those that the settings leave out, or their mutes end some time.
	Entries func(ctx context.Context, tx *sqlitestore.Tx) ([]Entry, error)
	// Caller is the person behind a call, as the app's guard names them for the live lists,
	// and the name that stands beside a mute, which a key has too.
	Caller func(ctx context.Context) (person, name string)
	File   string
	// Changes is the name of the list that a page shows, for the live lists. It is
	// optional.
	Changes string
	// Read says who may see the list, and Mute who may mute for everybody. See is for a person
	// who has seen it: a Session with PersonOnly, since an agent with a key would take the
	// "new" away from its person.
	Read, Mute, See httpwire.Access
}

// Needs is what people did with what waits. C is what can wait in the app.
type Needs[C Codes] struct {
	tell    map[int]func(kind string, persons ...string)
	timer   *time.Timer
	ends    time.Time // when timer tells the open pages that a mute is over
	c       Config
	telling int
	mu      sync.Mutex // but for c and first
	first   firstSight
}

// New refuses a Config that cannot work.
func New[C Codes](c Config) (*Needs[C], error) { //nolint:gocritic // once, at the start
	if c.Open == nil || c.File == "" || c.Conditions == nil || c.Caller == nil {
		return nil, errors.New("needsapi: Config needs Open, File, Conditions and Caller")
	}
	if c.See.Class != httpwire.Session || !c.See.PersonOnly {
		return nil, errors.New("needsapi: See is a Session with PersonOnly, or a key could say what its person has seen")
	}
	if lo, hi := C("").Bytes(); lo != 1 || hi != maxCode || !C("").Open() || len(C("").Values()) == 0 {
		return nil, errors.New("needsapi: the type of the codes needs Values that list them, an Open that answers true and Bytes of 1 and 64")
	}
	return &Needs[C]{c: c, tell: map[int]func(string, ...string){}, first: firstSight{start: time.Now()}}, nil
}

type key struct{ code, id string }

type mute struct {
	at, until, gone time.Time
	key             key
	mark, by        string
	person          string // whose entry it was
}

// of reports a mute of just this entry, with nothing new in it.
func (m *mute) of(e *Entry) bool { return m.mark == e.Mark && m.person == e.Person }

// over reports a mute whose time has come.
func (m *mute) over(now time.Time) bool { return !m.until.IsZero() && !now.Before(m.until) }

func mutes(ctx context.Context, tx *sqlitestore.Tx) ([]mute, error) {
	return sqlitestore.All(ctx, tx, func(r *sql.Rows) (m mute, err error) {
		var at, until, gone sql.NullInt64
		err = r.Scan(&m.key.code, &m.key.id, &m.mark, &at, &m.by, &until, &gone, &m.person)
		m.at, m.until, m.gone = timeOf(at), timeOf(until), timeOf(gone)
		return m, err
	}, "select code, id, mark, muted_at, muted_by, until_at, gone_at, person from needs_mutes")
}

// Judge says of each entry whether it is muted, and whether it is new to a person. all is
// what that person may see. The answer has the order of all.
func (n *Needs[C]) Judge(ctx context.Context, person string, all []Entry) ([]Need[C], error) {
	db, err := n.db()
	if err != nil {
		return nil, err
	}
	muted, last := map[key]mute{}, int64(0)
	err = db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		rows, e := mutes(ctx, tx)
		for _, m := range rows {
			muted[m.key] = m
		}
		if e != nil {
			return e
		}
		return tx.QueryRowContext(ctx, "select coalesce(max(seen_at), 0) from needs_seen where person = ?", person).Scan(&last)
	})
	if err != nil {
		return nil, err
	}
	now, out := time.Now(), make([]Need[C], len(all))
	last = min(last, now.UnixMilli()) // the clock can have been ahead
	var back []key
	for i := range all {
		e := &all[i]
		up, x := e.Up, &out[i]
		*x = Need[C]{Since: when(e.Since), Code: C(e.Code), ID: ID(e.ID), Mark: Mark(e.Mark), Level: e.Level}
		m, is := muted[key{e.Code, e.ID}]
		switch {
		case !is || !m.of(e):
		case m.over(now): // whoever has looked meanwhile has not seen it
			up = later(up, m.until)
		default:
			x.MutedAt, x.MutedUntil, x.MutedBy = &m.at, when(m.until), m.by
			n.tellAt(m.until)
		}
		if is && !m.gone.IsZero() {
			back = append(back, m.key)
		}
		x.New = !up.IsZero() && up.UnixMilli() >= last
	}
	n.areBack(ctx, back)
	return out, nil
}

// Forget ends the mutes of entries that have ended for certain, in the save in which the
// app learns it: a review that nobody asks for any more. When the same comes up once more,
// it is news. The mute of an entry that is only away for a while, as when a site does not
// answer, needs no word.
func Forget(ctx context.Context, tx *sqlitestore.Tx, code string, ids ...string) error {
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, "delete from needs_mutes where code = ? and id = ?", code, id); err != nil {
			return err
		}
	}
	return nil
}

// MutedEntries are the muted entries, each with its Code, ID, Mark and Person alone. An app
// that no longer reads something, because its settings leave it out, hands those back in
// [Config.Entries] after what waits now, or their mutes end some time.
func MutedEntries(ctx context.Context, tx *sqlitestore.Tx) ([]Entry, error) {
	all, err := mutes(ctx, tx)
	entries := make([]Entry, len(all))
	for i := range all {
		m := &all[i]
		entries[i] = Entry{Code: m.key.code, ID: m.key.id, Mark: m.mark, Person: m.person}
	}
	return entries, err
}

// ForgetPersons deletes when these persons have last seen the list and the mutes of what
// waited for them alone, for an app that has deleted their accounts. What they have muted for
// everybody stays muted, with their name.
func ForgetPersons(ctx context.Context, tx *sqlitestore.Tx, persons ...string) error {
	for _, p := range persons {
		if p == "" { // everybody's
			continue
		}
		for _, q := range []string{"delete from needs_mutes where person = ?", "delete from needs_seen where person = ?"} {
			if _, err := tx.ExecContext(ctx, q, p); err != nil {
				return err
			}
		}
	}
	return nil
}

// Persons are all of whom something is kept that [ForgetPersons] deletes, for an app that
// compares them with its accounts in another file. In an app of one person there is none.
func Persons(ctx context.Context, tx *sqlitestore.Tx) ([]string, error) {
	return sqlitestore.All(ctx, tx, func(r *sql.Rows) (p string, err error) {
		err = r.Scan(&p)
		return p, err
	}, "select person from (select person from needs_seen union select person from needs_mutes) where person <> '' order by person")
}

func (n *Needs[C]) db() (*sqlitestore.DB, error) {
	set := n.c.Open()
	if set == nil {
		return nil, sqlitestore.ErrClosed
	}
	return set.DB(n.c.File)
}

// muteLife is how long a mute outlives its entry at least.
const muteLife = 30 * 24 * time.Hour

// mute mutes what is still as the person saw it, and answers what is not, and whether any of
// it is not theirs alone.
func (n *Needs[C]) mute(ctx context.Context, want []Marked, until time.Time, person, by string) (refused []Which, others bool, _ error) {
	found, _, err := n.Conditions(ctx)
	if err != nil {
		return nil, false, err
	}
	err = n.save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		there, now := map[key]Entry{}, time.Now()
		if e := n.waits(ctx, tx, found, there); e != nil {
			return e
		}
		if e := settle(ctx, tx, there, now); e != nil {
			return e
		}
		refused, others = []Which{}, false
		for _, w := range want {
			x, is := there[key{string(w.Code), string(w.ID)}]
			if !is || !x.waitsFor(person, string(w.Mark)) {
				refused = append(refused, Which{Code: w.Code, ID: w.ID})
				continue
			}
			others = others || x.Person == ""
			if e := put(ctx, tx, &w, x.Person, until, now, by); e != nil {
				return e
			}
		}
		return nil
	})
	return refused, others, err
}

// waits puts into there all that waits. It runs in the save of a mute: an entry that ended a
// moment ago has to be gone here, since a mute after its [Forget] would hold for the next one.
func (n *Needs[C]) waits(ctx context.Context, tx *sqlitestore.Tx, found []health.Condition, there map[key]Entry) error {
	if n.c.Entries != nil {
		all, err := n.c.Entries(ctx, tx)
		if err != nil {
			return err
		}
		for i := range all {
			k := key{all[i].Code, all[i].ID}
			if _, is := there[k]; !is { // a mute that is handed back is no news of its entry
				there[k] = all[i]
			}
		}
	}
	for i := range found {
		there[key{found[i].Code, found[i].ID}] = OfCondition(&found[i])
	}
	return nil
}

// settle removes the mutes that hold for nothing any more. It runs when somebody mutes, so
// the table grows by nothing else and no job is needed. One whose time is over stays with its
// entry: it says that this one is new to whoever has looked meanwhile.
func settle(ctx context.Context, tx *sqlitestore.Tx, there map[key]Entry, now time.Time) error {
	all, err := mutes(ctx, tx)
	if err != nil {
		return err
	}
	for i := range all {
		m := &all[i]
		switch e, is := there[m.key]; {
		case is && !m.of(&e), !is && !m.gone.IsZero() && now.Sub(m.gone) > muteLife:
			err = Forget(ctx, tx, m.key.code, m.key.id)
		case is != m.gone.IsZero():
			_, err = tx.ExecContext(ctx, "update needs_mutes set gone_at = iif(gone_at is null, ?, null) where code = ? and id = ?", now.UnixMilli(), m.key.code, m.key.id)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// unmute ends mutes, and answers whether any of them was not of an entry of person alone.
func (n *Needs[C]) unmute(ctx context.Context, which []Which, person string) (others bool, _ error) {
	err := n.save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		for _, w := range which {
			done, err := tx.ExecContext(ctx, "delete from needs_mutes where code = ? and id = ? and person = ''", w.Code, w.ID)
			if err == nil {
				n, _ := done.RowsAffected()
				others = others || n > 0
				_, err = tx.ExecContext(ctx, "delete from needs_mutes where code = ? and id = ? and person = ?", w.Code, w.ID, person)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	return others, err
}

// waitsFor says that the entry is still as person saw it, and not somebody else's alone.
func (e *Entry) waitsFor(person, mark string) bool {
	return e.Mark == mark && (e.Person == "" || e.Person == person)
}

// put saves one mute. The same sent once more changes nothing.
func put(ctx context.Context, tx *sqlitestore.Tx, w *Marked, person string, until, now time.Time, by string) error {
	_, err := tx.ExecContext(ctx, `insert into needs_mutes(code, id, mark, muted_at, muted_by, until_at, person) values(?, ?, ?, ?, ?, ?, ?)
		on conflict do update set mark = excluded.mark, muted_at = excluded.muted_at, muted_by = excluded.muted_by, until_at = excluded.until_at, person = excluded.person
		where mark <> excluded.mark or until_at is not excluded.until_at`,
		w.Code, w.ID, w.Mark, now.UnixMilli(), by, sql.NullInt64{Int64: until.UnixMilli(), Valid: !until.IsZero()}, person)
	return err
}

// areBack writes down that entries which were gone are there again, or a short absence weeks
// later would count from the first one. Where the disk takes nothing, the next reading does it.
func (n *Needs[C]) areBack(ctx context.Context, all []key) {
	if len(all) == 0 {
		return
	}
	_ = n.save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		for _, k := range all {
			if _, err := tx.ExecContext(ctx, "update needs_mutes set gone_at = null where code = ? and id = ?", k.code, k.id); err != nil {
				return err
			}
		}
		return nil
	})
}

// seen keeps that a person saw at at what waited. The time never goes back, but for one from
// a clock that was ahead, and one that has not come yet is now.
func (n *Needs[C]) seen(ctx context.Context, person string, at time.Time) error {
	if person == "" {
		return errors.New("needsapi: the app does not say who makes this call")
	}
	now := time.Now()
	if at.After(now) {
		at = now
	}
	return n.save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "insert into needs_seen(person, seen_at) values(?1, ?2) on conflict do update set seen_at = iif(seen_at > ?3, ?2, max(seen_at, ?2))", person, at.UnixMilli(), now.UnixMilli())
		return err
	})
}

func (n *Needs[C]) save(ctx context.Context, do func(ctx context.Context, tx *sqlitestore.Tx) error) error {
	db, err := n.db()
	if err != nil {
		return err
	}
	return db.Save(ctx, do)
}

// Changed tells the open pages that something else waits than before. The app calls it when
// its conditions or its entries have changed, with the persons where the entries are theirs
// alone. A mute tells them by itself.
func (n *Needs[C]) Changed(persons ...string) { n.moved(persons...) }

// moved tells the open pages, those of persons alone where there are any.
func (n *Needs[C]) moved(persons ...string) {
	n.mu.Lock()
	all := slices.Collect(maps.Values(n.tell))
	n.mu.Unlock()
	for _, f := range all {
		f(n.c.Changes, persons...)
	}
}

// tellAt sees to it that the open pages read the list again when a mute is over.
func (n *Needs[C]) tellAt(until time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if until.IsZero() || !n.ends.IsZero() && !until.Before(n.ends) {
		return
	}
	if n.timer != nil {
		n.timer.Stop()
	}
	n.ends = until
	n.timer = time.AfterFunc(time.Until(until), func() {
		n.mu.Lock()
		n.ends = time.Time{} // whoever reads now names the next one
		n.mu.Unlock()
		n.moved()
	})
}

func later(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

func timeOf(ms sql.NullInt64) (t time.Time) {
	if ms.Valid {
		t = time.UnixMilli(ms.Int64).UTC()
	}
	return t
}

func when(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return new(t.UTC())
}
