package backupapi

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire"
	"github.com/cplieger/go/storewire/settingsapi"
)

// Config is what an app says about the calls over its backups.
type Config struct {
	Backups *backup.Backups
	// Open returns the store as it is open now, or nil, as in the [backup.Config].
	Open func() *sqlitestore.Set
	// Section is that of [Section], and SettingsFile the file of the store that holds it.
	Section *settings.Section[Settings]
	// Who is the name of whoever makes the call, for the list and the state. Where it is
	// empty, as during the setup, "setup" stands there.
	Who func(ctx context.Context) string
	// Restart begins to end the app in order, so that its start runs again and calls
	// [backup.Backups.CarryOut]. It returns at once: the answer still goes out. An app
	// that ends its process needs somebody who starts it again, such as
	// "restart: unless-stopped" in its compose file.
	Restart func()
	// RestartNote is the app's own sentence on what a restart cuts now, such as jobs
	// that run, or empty. It is optional, and nobody asks for it during the setup. Hand on an
	// error of the store as it is: beside a file that is damaged or missing the page then goes
	// without the note.
	RestartNote func(ctx context.Context) (string, error)
	// Before runs before somebody brings a backup, its settings or an earlier state back,
	// takes that back, deletes a backup or chooses another folder, for a line in the app's security
	// log. An error in it stops the call, and nothing is done. It is optional, and hears
	// nothing of the old backups that go by the settings. A restore and a way back
	// replace a log that lies in the store, too.
	Before func(ctx context.Context, a Act) error
	// Zone is the app's own time zone, from its setting general.time_zone. The hour of the
	// nightly backup is one in it. It is asked each time, so a change holds at once. Without
	// it, and where it is nil, the hour is in the time zone of the container.
	Zone func() *time.Location
	// Counts are the tables whose number of rows means something to a person, by the
	// word for them, "notes".
	Counts map[string]Table
	// Dir is the app's own folder for backups, as in the [backup.Config]. Leave it out for
	// "backups" beside the live folder of the store. Place is the one below which a person
	// chooses another, "/backups". Without Place there is only Dir.
	Dir, Place   string
	SettingsFile string
	// Changes is the name of the list that a page shows, for the live lists. It is
	// optional.
	Changes string
	// Read and Make say who may see the backups and who may make one, an API key among
	// them if you like. Settings says who may choose their folder: the Save of the app's
	// settings. Restore says who may bring one back, delete one and keep fewer: a person with a
	// right of its own who has just signed in, and where it is Scoped an API key that somebody
	// has given this right. Then no other of these accesses asks for the same right, or a key
	// that was made for that one could do all of this.
	Read, Make, Settings, Restore httpwire.Access
	// Setup lets whoever sets the app up bring a backup back before there is anybody
	// with a right, such as by a code that a command on the server prints. Its calls are the
	// backups.setup ones, and without it there are none. It is a Key with a scheme that
	// only the setup of the app has: New can compare it with Read, Make, Settings
	// and Restore alone. The guard has to refuse that scheme as soon as the app has an owner.
	Setup httpwire.Access
	// Store is what the app opens its store with.
	Store sqlitestore.Config
	// Logger hears why the settings of a backup did not come back. It is optional.
	Logger *slog.Logger
}

// Act is what somebody is about to do. It can still be refused, because the backup is
// damaged or there is no such earlier state, so State is the text of the caller.
type Act struct {
	Does Deed
	// Run is the backup of a restore, of its settings or of a deletion, and State the earlier state of a
	// way back.
	Run, State Name
	// Folder is where the backups go after a move, empty for the app's own folder.
	Folder FolderName
	// Asked is the time of the wish that a withdraw takes back.
	Asked time.Time
}

// Deed is one word for an [Act].
type Deed string

// The deeds. A withdraw takes back what waits for the restart.
const (
	DeedRestore  Deed = "restore"
	DeedSettings Deed = "settings"
	DeedBack     Deed = "back"
	DeedWithdraw Deed = "withdraw"
	DeedDelete   Deed = "delete"
	DeedMove     Deed = "move"
)

// Table is a table of a file of the store.
type Table struct{ File, Table string }

// Calls are the calls over the backups of one store.
type Calls struct {
	tell     map[int]func(kind string, persons ...string)
	attempts []Attempt // the newest last
	lastKey  time.Time // when a key made one
	settings settingsapi.Importer
	c        Config
	telling  int
	dayOver  *time.Timer // when fewer backups count, see again
	mu       sync.Mutex  // attempts, lastKey, tell, dayOver
	acting   sync.Mutex  // see alone
	applying sync.Mutex  // see Apply
	hour     atomic.Int64
	hung     atomic.Int32 // looks at the folder that nobody has answered
	looking  atomic.Int32 // the same for Found
}

const (
	adapterName = "backupapi"
	area        = "backups"
	remembered  = 20
	keyWaits    = 5 * time.Minute
)

// New refuses a Config that cannot work.
func New(c Config) (*Calls, error) { //nolint:gocritic // once, at the start
	if err := c.check(); err != nil {
		return nil, err
	}
	if c.Dir == "" {
		c.Dir = filepath.Join(filepath.Dir(filepath.Clean(c.Store.Dir)), "backups")
	}
	for word, t := range c.Counts {
		if !slices.ContainsFunc(c.Store.Files, func(f sqlitestore.File) bool { return f.Name == t.File }) || t.Table == "" {
			return nil, fmt.Errorf("backupapi: Counts of %q names no file of the store or no table", word)
		}
	}
	// Apply knows the saved numbers, and until it has gone well no backup is removed.
	if err := c.Backups.SetKeep(keepEach(&c, backup.Keep{Nightly: mostKept, ByHand: mostKept, ByKey: mostKept})); err != nil {
		return nil, err
	}
	return &Calls{c: c, tell: map[int]func(string, ...string){}}, nil
}

func (c *Config) check() error {
	if c.Backups == nil || c.Open == nil || c.Section == nil || c.SettingsFile == "" || c.Who == nil || c.Restart == nil {
		return errors.New("backupapi: Config needs Backups, Open, Section, SettingsFile, Who and Restart")
	}
	if err := c.checkRestore(); err != nil {
		return err
	}
	if s := c.Settings.Class; s == 0 || s == httpwire.Public {
		return errors.New("backupapi: Settings says who may choose the folder for the backups, as the Save of the app's settings does")
	}
	return c.checkSetup()
}

func (c *Config) checkRestore() error {
	switch r := c.Restore; {
	case r.Class != httpwire.Scoped && (r.Class != httpwire.Session || !r.PersonOnly) || r.RecentAuth != httpwire.RecentFullSignIn || r.Scope == "":
		return errors.New("backupapi: Restore replaces all data, so it asks for a right of its own (Scope) and a person for a recent full sign-in (RecentFullSignIn), and it is Scoped, or a Session with PersonOnly")
	case r.Class == httpwire.Scoped && slices.Contains([]string{c.Read.Scope, c.Make.Scope, c.Settings.Scope}, r.Scope):
		return fmt.Errorf("backupapi: Restore takes API keys with the right %q, which Read, Make or Settings asks for too: give it a right of its own, or make it a Session with PersonOnly", r.Scope)
	}
	return nil
}

func (c *Config) checkSetup() error {
	if c.Setup.Class == 0 {
		return nil
	}
	others := slices.Concat(c.Read.Schemes, c.Make.Schemes, c.Settings.Schemes, c.Restore.Schemes)
	if c.Setup.Class != httpwire.Key || slices.ContainsFunc(c.Setup.Schemes, func(s string) bool { return slices.Contains(others, s) }) {
		return errors.New("backupapi: Setup brings a backup back without a sign-in, so it is a Key with a scheme of its own, such as the code of the setup")
	}
	return nil
}

func (c *Calls) before(ctx context.Context, a Act) error {
	if c.c.Before == nil {
		return nil
	}
	if err := c.c.Before(ctx, a); err != nil {
		return fmt.Errorf("backupapi: before a %s: %v", a.Does, err) //nolint:errorlint // the store's errors would be answered as those of the backup
	}
	return nil
}

// Changed tells the open pages, for the Changed of the [backup.Config].
func (c *Calls) Changed() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, moved := range c.tell {
		moved(c.c.Changes)
	}
}

// Found reports whether there is a backup of another store to begin with: in the folder
// for the backups, in the app's own one, or in one that is mounted at the place and not
// chosen yet. An earlier state that a restore or a reset has left counts as one, and so
// does what cannot be read or does not answer, since nobody can tell. An app that asks for
// no code at home while it is empty asks for one then. The backups of the store that is
// open do not count, since a new app makes one at once.
func (c *Calls) Found(ctx context.Context) bool {
	is, err := soon(&c.looking, lookTime, func() (bool, error) { return c.found(ctx), nil })
	return is || err != nil
}

func (c *Calls) found(ctx context.Context) bool {
	ours, _ := c.identities()
	other := func(f backup.Folder) bool {
		return slices.ContainsFunc(f.Backups, func(b backup.Backup) bool {
			return b.Store == "" || b.Store != ours[b.File] // one that cannot be read has no Store
		})
	}
	if f, err := c.c.Backups.List(ctx); err != nil || other(f) {
		return true
	}
	if _, err := os.Stat(c.c.Dir); !errors.Is(err, os.ErrNotExist) {
		if f, err := c.c.Backups.From(c.c.Dir).List(ctx); err != nil || other(f) {
			return true
		}
	}
	past, err := sqlitestore.Earlier(ctx, c.c.Store)
	if err != nil || slices.ContainsFunc(past, func(p sqlitestore.Past) bool { return p.By != "update" }) {
		return true
	}
	return c.c.Place != "" && c.foundAt(ctx, other)
}

// foundAt is found for the place and the folders in it.
func (c *Calls) foundAt(ctx context.Context, other func(backup.Folder) bool) bool {
	names, err := c.places()
	if err != nil {
		return true
	}
	for _, n := range names {
		if n == "lost+found" {
			continue // each new disk has it, closed to everybody
		}
		dir := filepath.Join(c.c.Place, n)
		if st, err := os.Stat(dir); err == nil && !st.IsDir() {
			continue
		}
		f, err := c.c.Backups.From(dir).List(ctx)
		if errors.Is(err, os.ErrNotExist) {
			continue // it is gone by now
		}
		if err != nil || other(f) {
			return true
		}
	}
	return false
}

// Adapter answers the calls, for the Adapters of a table.
func (c *Calls) Adapter() *httpwire.Adapter {
	a := &httpwire.Adapter{
		Name: adapterName, Specs: codeSpecs(),
		Areas: []httpwire.Area{{Name: area, Description: "The backups of the app: each night's, those by hand and by a key, and the way back to one. No call hands out a file."}},
	}
	owners := []*httpwire.Owner{Owner(), storewire.Owner()}
	// setup says that the call is there before anybody has a right, too.
	add := func(setup bool, ep httpwire.Endpoint, bind func(name string) httpwire.Binding) { //nolint:gocritic // once, at the start
		ep.Adapter, ep.Owners = adapterName, owners
		put := func(ep httpwire.Endpoint) { //nolint:gocritic // see above
			a.Endpoints, a.Bindings = append(a.Endpoints, ep), append(a.Bindings, bind(ep.Name))
		}
		if early := ep; setup && c.c.Setup.Class != 0 {
			early.Name, early.Path, early.Access = area+".setup."+ep.Name, "/backups/setup/"+ep.Name, c.c.Setup
			early.Summary += " during the setup"
			put(early)
		}
		if ep.Method == http.MethodGet && c.c.Changes != "" && ep.Name != "folders" {
			ep.Changes = []string{c.c.Changes}
		}
		ep.Name = area + "." + ep.Name
		put(ep)
	}
	add(true, httpwire.Endpoint{
		Name: "runs", Method: http.MethodGet, Path: "/backups/runs", Access: c.c.Read, Response: reflect.TypeFor[Runs](),
		Summary:     "Read which backups there are",
		Description: "Answers each backup with when, why and by whom it was made, how much is in it, what is not, and whether this version can take it back. The newest is first.",
		Codes:       []errcode.Code{CodeFolderGone},
	}, bound(func(ctx context.Context, _ httpwire.NoParts) (Runs, error) {
		all, same, err := c.parts(ctx)
		out := Runs{Runs: make([]Run, len(all)), SameDisk: same}
		for i, p := range all {
			out.Runs[i] = p.Run
			for j := range p.all {
				out.OthersCanChange = out.OthersCanChange || p.all[j].OthersCanChange
				out.OthersCanRead = out.OthersCanRead || p.all[j].OthersCanRead
			}
		}
		return out, err
	}))
	add(true, httpwire.Endpoint{
		Name: "state", Method: http.MethodGet, Path: "/backups/state", Access: c.c.Read, Response: reflect.TypeFor[State](),
		Summary:     "Read how the backups stand",
		Description: "Answers when the last good one was made, whether one is being made, what is wrong, how many of each thing there are now, in which time zone the hour of the nightly one is, and how the last way back went.",
	}, func(name string) httpwire.Binding {
		return httpwire.Bind(name, func(ctx context.Context, _ httpwire.NoParts) (State, error) {
			return c.state(ctx, name == area+".state")
		})
	})
	add(false, httpwire.Endpoint{
		Name: "make", Method: http.MethodPost, Path: "/backups/make", Access: c.c.Make, Status: http.StatusAccepted, Response: reflect.TypeFor[Attempt](),
		Summary:     "Make a backup now",
		Description: "Begins a backup and answers the name of the attempt. Read that attempt until it has ended. An API key makes one in five minutes.",
		Codes:       []errcode.Code{CodeRunning, CodeRecent},
	}, bound(c.make))
	add(false, httpwire.Endpoint{
		Name: "attempts.get", Method: http.MethodGet, Path: "/backups/attempts/{attempt}", Access: c.c.Make,
		Params: reflect.TypeFor[attemptRef](), Response: reflect.TypeFor[Attempt](),
		Summary:     "Read how an attempt went",
		Description: "Answers whether the backup is made, or its settings are back. The app knows the last twenty attempts until it ends. After that the list of the backups says what was made, and the history of the settings what was changed.",
		Codes:       []errcode.Code{CodeUnknown},
	}, bound(c.attempt))
	add(false, httpwire.Endpoint{
		Name: "runs.delete", Method: http.MethodDelete, Path: "/backups/runs/{run}", Access: c.c.Restore, Params: reflect.TypeFor[runRef](),
		Summary:     "Delete a backup",
		Description: "Deletes a backup with all its files, for good.",
		Codes:       []errcode.Code{CodeUnknown, CodeRunning, CodeFolderGone},
	}, bound(c.remove))
	back := []errcode.Code{CodeUnknown, CodeRunning, CodeNotAgreed, CodeNewer, CodeOlder, CodeDamaged, CodeOtherApp, CodeNoAccess, CodeKeyFileGone}
	add(true, httpwire.Endpoint{
		Name: "restore", Method: http.MethodPost, Path: "/backups/restore", Access: c.c.Restore, Status: http.StatusAccepted,
		Request: reflect.TypeFor[Restore](), Response: reflect.TypeFor[Asked](),
		Summary:     "Bring a backup back",
		Description: "Replaces all data of the app with that of the backup. The app starts again for it. What was there before stays among the earlier states. The state of the backups says how it went, under the time that this call answers.",
		Codes:       append([]errcode.Code{httpwire.CodeInvalidBody, CodeFolderGone}, back...),
	}, bound(c.restore))
	add(false, httpwire.Endpoint{
		Name: "settings", Method: http.MethodPost, Path: "/backups/settings", Access: c.c.Restore, Status: http.StatusAccepted,
		Request: reflect.TypeFor[SettingsOf](), Response: reflect.TypeFor[Attempt](),
		Summary:     "Bring back the settings of a backup alone",
		Description: "Begins to bring back the settings of a backup and answers the name of the attempt. Read that attempt until it has ended. The data of today stays, and the app goes on running. What belongs to this installation, such as its address, stays, and the values of the backup are offered. A backup has no secrets, so the attempt names those that a person has to type. It asks for the rights that bringing in a file of settings asks for.",
		Codes:       []errcode.Code{httpwire.CodeInvalidBody, settingsapi.CodeRightMissing, CodeUnknown, CodeRunning, CodeFolderGone, CodeNotAgreed, CodeNewer, CodeDamaged, CodeOtherApp, CodeNoAccess},
	}, bound(c.bringSettings))
	add(false, httpwire.Endpoint{
		Name: "replaced", Method: http.MethodGet, Path: "/backups/replaced", Access: c.c.Read, Response: reflect.TypeFor[Replaced](),
		Summary:     "Read the earlier states of the app",
		Description: "Answers what an update, a restore or a reset has replaced, until when it is kept, and whether this version can go back to it.",
	}, bound(c.replaced))
	add(false, httpwire.Endpoint{
		Name: "back", Method: http.MethodPost, Path: "/backups/back", Access: c.c.Restore, Status: http.StatusAccepted,
		Request: reflect.TypeFor[Back](), Response: reflect.TypeFor[Asked](),
		Summary:     "Go back to an earlier state",
		Description: "Replaces all data of the app with that of an earlier state, as bringing a backup back does.",
		Codes:       back,
	}, bound(c.back))
	add(false, httpwire.Endpoint{
		Name: "withdraw", Method: http.MethodPost, Path: "/backups/withdraw", Access: c.c.Restore,
		Request:     reflect.TypeFor[Withdraw](),
		Summary:     "Take back what waits for the restart",
		Description: "Takes back a wish for a backup or an earlier state that waits because the app has not started again. It names the one it means, and is refused when that one does not wait any more.",
		Codes:       []errcode.Code{CodeUnknown},
	}, bound(c.withdraw))
	add(true, httpwire.Endpoint{
		Name: "folders", Method: http.MethodGet, Path: "/backups/folders", Access: c.c.Settings, Response: reflect.TypeFor[Folders](),
		Summary:     "Read the folders to choose from",
		Description: "Answers the folders that can hold the backups, by name, whether each lies on the disk of the data, and which one is chosen.",
	}, bound(c.folders))
	add(true, httpwire.Endpoint{
		Name: "move", Method: http.MethodPost, Path: "/backups/move", Access: c.c.Settings, Request: reflect.TypeFor[Move](),
		Summary:     "Choose the folder for the backups",
		Description: "Sends the backups to another folder from now on. Those that are there already stay where they are.",
		Codes:       []errcode.Code{CodeRunning, CodeFolderGone, CodeFolderClosed},
	}, bound(c.move))
	if c.c.Changes != "" {
		a.Watch = func(moved func(kind string, persons ...string)) (stop func()) {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.telling++
			id := c.telling
			c.tell[id] = moved
			return func() {
				c.mu.Lock()
				defer c.mu.Unlock()
				delete(c.tell, id)
			}
		}
	}
	return a
}

// bound binds h to a row by the name it gets there.
func bound[P, Q, B, H, R any](h func(context.Context, httpwire.Call[P, Q, B, H]) (R, error)) func(name string) httpwire.Binding {
	return func(name string) httpwire.Binding { return httpwire.Bind(name, h) }
}

func when(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// state leaves the RestartNote out unless noted says that somebody is signed in.
func (c *Calls) state(ctx context.Context, noted bool) (State, error) {
	s := c.c.Backups.State(time.Now())
	out := State{Counts: map[string]Number{}, Conditions: make([]Condition, len(s.Conditions)), TimeZone: settingsapi.ZoneName(c.zone())}
	out.LastGood, out.LastFailed = c.ends(s)
	for i := range s.Conditions {
		out.Conditions[i] = Condition(s.Conditions[i].Code)
	}
	if s.Running != nil {
		out.Running = &s.Running.Since
	} else {
		out.Running = c.bringing()
	}
	var err error
	if out.Change, err = c.change(ctx); err != nil {
		return out, err
	}
	if err = c.today(ctx, out.Counts); err == nil && noted && c.c.RestartNote != nil {
		if out.RestartNote, err = c.c.RestartNote(ctx); c.shut(err) {
			err = nil // no job runs in a file that is not open
		}
	}
	return out, err
}

// shut says whether err comes from a file that nobody can read or that has gone, or is why one of
// them did not open.
func (c *Calls) shut(err error) bool {
	set := c.c.Open()
	return isUnreadable(err) || errors.Is(err, sqlitestore.ErrGone) || set != nil && slices.ContainsFunc(c.c.Store.Files, func(f sqlitestore.File) bool {
		_, why := set.DB(f.Name)
		return why != nil && !errors.Is(why, sqlitestore.ErrClosed) && errors.Is(err, why)
	})
}

// ends are since when every file has a good backup, nil while one has none, and
// when the last try of any has failed.
func (c *Calls) ends(s backup.State) (lastGood, lastFailed *time.Time) {
	var good, failed time.Time
	for i, f := range c.c.Store.Files {
		at := s.Files[f.Name]
		if i == 0 || at.LastGood.Before(good) {
			good = at.LastGood
		}
		if at.LastFailed.After(failed) {
			failed = at.LastFailed
		}
	}
	return when(good), when(failed)
}

func (c *Calls) change(ctx context.Context) (*Change, error) {
	last, ok, err := c.c.Backups.Last(ctx)
	if err != nil || !ok {
		return nil, err
	}
	out := &Change{Asked: last.Asked, Ended: when(last.Ended), By: last.Who, State: Name(last.Back), Refused: Outcome(last.Refused), File: last.File, Wish: Wish(last.Wish)}
	if len(last.Names) == 0 {
		return out, nil
	}
	all, _, err := c.parts(ctx)
	if err != nil {
		return out, ctx.Err() // the folder does not keep anybody from hearing how it went
	}
	for _, p := range all {
		if slices.ContainsFunc(p.Files, func(f File) bool { return f.Name == last.Names[0] }) {
			out.Run = p.Run.Run
		}
	}
	return out, err
}

// today counts what is in the files of now. What cannot be read has no number: whoever has a
// damaged file opens this page to bring a backup back.
func (c *Calls) today(ctx context.Context, counts map[string]Number) error {
	set := c.c.Open()
	if set == nil {
		return sqlitestore.ErrClosed
	}
	for word, t := range c.c.Counts {
		db, err := set.DB(t.File)
		if err != nil && !errors.Is(err, sqlitestore.ErrClosed) {
			continue // it does not open
		}
		var n int64
		if err == nil {
			err = db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
				return tx.QueryRowContext(ctx, `select count(*) from "`+strings.ReplaceAll(t.Table, `"`, `""`)+`"`).Scan(&n)
			})
		}
		switch {
		case err == nil:
			counts[word] = Number(n)
		case !errors.Is(err, sqlitestore.ErrDamaged) && !errors.Is(err, sqlitestore.ErrGone):
			return err
		}
	}
	return nil
}

// alone lets one call at a time delete, choose a folder, or write a wish down or take
// it back: each looks first and then acts on what it has seen.
func (c *Calls) alone() (end func(), err error) {
	if !c.acting.TryLock() {
		return nil, backup.ErrRunning
	}
	return c.acting.Unlock, nil
}

// bringing is since when the settings of a backup are on their way back, or nil.
func (c *Calls) bringing() *time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.busy() {
		return nil
	}
	// A backup that is being made has no Run yet.
	if a := &c.attempts[len(c.attempts)-1]; a.Run != "" {
		return new(a.Began)
	}
	return nil
}

// free refuses while a backup is being made, the settings of one are on their way back, or a
// wish waits for the restart. An attempt to make one that hangs on a silent share does not
// count: the way to another folder stays open.
func (c *Calls) free(ctx context.Context) error {
	if c.bringing() != nil || c.c.Backups.State(time.Now()).Running != nil {
		return backup.ErrRunning
	}
	last, ok, err := c.c.Backups.Last(ctx)
	if err == nil && ok && last.Ended.IsZero() {
		return backup.ErrAsked
	}
	return err
}

// busy and begin need mu.
func (c *Calls) busy() bool {
	n := len(c.attempts)
	return n > 0 && c.attempts[n-1].Ended == nil
}

func (c *Calls) begin(a Attempt) error { //nolint:gocritic // it is kept
	if c.busy() {
		return backup.ErrRunning
	}
	c.attempts = append(c.attempts, a)
	if len(c.attempts) > remembered {
		c.attempts = slices.Delete(c.attempts, 0, 1)
	}
	return nil
}

// end writes down how a went, together with what also changes, and tells the pages.
func (c *Calls) end(a Attempt, also func()) { //nolint:gocritic // it is kept
	a.Ended = new(time.Now())
	c.mu.Lock()
	also()
	for i := range c.attempts {
		if c.attempts[i].Attempt == a.Attempt {
			c.attempts[i] = a
		}
	}
	c.mu.Unlock()
	c.Changed()
}

func (c *Calls) make(ctx context.Context, _ httpwire.NoParts) (Attempt, error) {
	who := c.c.Who(ctx) // before the attempt is written down: it is the app's, and can panic
	if err := c.free(ctx); err != nil {
		return Attempt{}, err
	}
	why, now := backup.ByHand, time.Now()
	a := Attempt{Began: now, Attempt: Name(rand.Text())}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.busy() {
		return Attempt{}, backup.ErrRunning
	}
	if httpwire.PrincipalOf(ctx).Kind() == httpwire.ShapeKey {
		why = backup.ByKey
		if left := keyWaits - now.Sub(c.lastKey); left > 0 {
			return Attempt{}, &httpwire.Error{Code: CodeRecent, Message: "an API key made a backup less than five minutes ago", RetryAfter: left}
		}
		c.lastKey = now
	}
	_ = c.begin(a)                                // it is not busy, see above
	go c.run(httpwire.Detached(ctx), a, why, who) // the end of the store ends it
	return a, nil
}

// A backup that somebody asked for waits an hour for its turn, and looks each second. It is
// not longer than a page would believe that it still runs.
const (
	turnWaits = time.Hour
	turnLooks = time.Second
)

func (c *Calls) run(ctx context.Context, a Attempt, why backup.Reason, who string) {
	made, err := c.c.Backups.Run(ctx, why, who)
	// The call has said yes, so this one waits for the nightly one that has the turn.
	for look, until := time.NewTicker(turnLooks), a.Began.Add(turnWaits); errors.Is(err, backup.ErrRunning) && time.Now().Before(until); {
		<-look.C
		made, err = c.c.Backups.Run(ctx, why, who)
	}
	if errors.Is(err, backup.ErrRunning) {
		c.log().WarnContext(ctx, "backup.no_turn", "waited", turnWaits, "attempt", a.Attempt)
	}
	a.Failed = troubleOf(err)
	if len(made) > 0 {
		a.Run = idOf(&made[0], made[0].Run)
	}
	if len(made) == len(c.c.Store.Files) {
		a.Failed = "" // an old one that could not be removed is told by the state
	}
	c.end(a, func() {
		if len(made) == 0 && why == backup.ByKey {
			c.lastKey = time.Time{} // there is no backup of a moment ago
		}
	})
}

func troubleOf(err error) Trouble {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, backup.ErrRunning):
		return TroubleRunning
	case errors.Is(err, backup.ErrNotKept):
		return TroubleNotKept
	case errors.Is(err, backup.ErrFolderGone), errors.Is(err, sqlitestore.ErrSilent):
		return TroubleFolderGone
	case errors.Is(err, sqlitestore.ErrNoRoom), errors.Is(err, sqlitestore.ErrFull):
		return TroubleNoRoom
	case errors.Is(err, sqlitestore.ErrLost):
		return TroubleLost
	default:
		return TroubleFailed
	}
}

func (c *Calls) attempt(_ context.Context, call httpwire.Call[attemptRef, httpwire.None, httpwire.None, httpwire.None]) (Attempt, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	i := slices.IndexFunc(c.attempts, func(a Attempt) bool { return a.Attempt == call.Params.Attempt })
	if i < 0 {
		return Attempt{}, &httpwire.Error{Code: CodeUnknown, Message: "the app knows no such attempt"}
	}
	return c.attempts[i], nil
}

func (c *Calls) remove(ctx context.Context, call httpwire.Call[runRef, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
	end, busy := c.alone()
	if busy != nil {
		return httpwire.None{}, busy
	}
	defer end()
	if err := c.free(ctx); err != nil {
		return httpwire.None{}, err
	}
	p, err := c.part(ctx, call.Params.Run)
	if err != nil {
		return httpwire.None{}, err
	}
	if err := c.before(ctx, Act{Does: DeedDelete, Run: p.Run.Run}); err != nil {
		return httpwire.None{}, err
	}
	defer c.Changed()
	for _, f := range p.Files {
		if err := c.c.Backups.Remove(ctx, f.Name); err != nil && !errors.Is(err, backup.ErrNotOurs) {
			// Not wrapped, since the codes say that nothing was done. What is left stands in
			// the list, and can be deleted again.
			return httpwire.None{}, fmt.Errorf("backupapi: a part of the backup may be deleted: %v", err) //nolint:errorlint // see above
		}
	}
	return httpwire.None{}, nil
}

func (c *Calls) restore(ctx context.Context, call httpwire.Call[httpwire.None, httpwire.None, Restore, httpwire.None]) (Asked, error) {
	end, err := c.alone()
	if err != nil {
		return Asked{}, err
	}
	defer end()
	if first, is, e := c.asked(ctx, call.Body.Wish); is || e != nil {
		return first, e
	}
	p, err := c.part(ctx, call.Body.Run)
	if err != nil {
		return Asked{}, err
	}
	var choice backup.Choice
	for _, f := range p.Files {
		if len(call.Body.Files) == 0 || slices.Contains(call.Body.Files, Name(f.File)) {
			choice.Names = append(choice.Names, f.Name)
		}
	}
	for i, f := range call.Body.Files {
		if !slices.ContainsFunc(p.Files, func(x File) bool { return Name(x.File) == f }) {
			return Asked{}, &httpwire.Error{
				Code: httpwire.CodeInvalidBody, Message: "the backup has no such file",
				Fields: []errcode.Field{{Path: fmt.Sprintf("files[%d]", i), Code: errcode.FieldUnknown}},
			}
		}
	}
	if e := cmp.Or(p.agreed(call.Body.Agreed), p.overUnreadable(call.Body.Files, call.Body.Agreed)); e != nil {
		return Asked{}, e
	}
	for i := range p.all {
		if no := refusedOf(p.all[i].Fits); no != "" && slices.Contains(choice.Names, p.all[i].Name) {
			return Asked{}, &httpwire.Error{Code: errcode.Code(no), Message: "this backup cannot be brought back"}
		}
	}
	choice.Wish = string(call.Body.Wish)
	return c.ask(ctx, choice, call.Body.Agreed, Act{Does: DeedRestore, Run: p.Run.Run})
}

// asked answers what the first request with this wish did, where the last one had it.
func (c *Calls) asked(ctx context.Context, wish Wish) (Asked, bool, error) {
	if wish == "" {
		return Asked{}, false, nil
	}
	last, _, err := c.c.Backups.Last(ctx)
	return Asked{Asked: last.Asked}, err == nil && last.Wish == string(wish), err
}

func (c *Calls) withdraw(ctx context.Context, call httpwire.Call[httpwire.None, httpwire.None, Withdraw, httpwire.None]) (httpwire.None, error) {
	defer c.Changed()
	end, err := c.alone()
	if err != nil {
		return httpwire.None{}, err
	}
	defer end()
	last, ok, err := c.c.Backups.Last(ctx)
	if err == nil && ok && last.Asked.Equal(call.Body.Asked) && last.Ended.IsZero() {
		if err = c.before(ctx, Act{Does: DeedWithdraw, Asked: last.Asked}); err == nil {
			err = c.c.Backups.Withdraw(ctx)
		}
		if err == nil {
			last, _, err = c.c.Backups.Last(ctx) // its hour can have ended just now
		}
	}
	if err == nil && (!last.Asked.Equal(call.Body.Asked) || last.Refused != backup.RefusedWithdrawn) {
		err = &httpwire.Error{Code: CodeUnknown, Message: "what was asked for then does not wait any more"}
	}
	return httpwire.None{}, err
}

func (c *Calls) back(ctx context.Context, call httpwire.Call[httpwire.None, httpwire.None, Back, httpwire.None]) (Asked, error) {
	end, err := c.alone()
	if err != nil {
		return Asked{}, err
	}
	defer end()
	if first, is, e := c.asked(ctx, call.Body.Wish); is || e != nil {
		return first, e
	}
	return c.ask(ctx, backup.Choice{Back: string(call.Body.State), Wish: string(call.Body.Wish)}, call.Body.Agreed, Act{Does: DeedBack, State: call.Body.State})
}

// ask writes the wish down for the next start, and begins it.
func (c *Calls) ask(ctx context.Context, choice backup.Choice, agreed []Agreement, act Act) (Asked, error) {
	if err := c.free(ctx); err != nil {
		return Asked{}, err
	}
	choice.Who = cmp.Or(c.c.Who(ctx), "setup")
	for _, a := range agreed {
		if file, is := strings.CutPrefix(string(a), todayUnreadable); is {
			choice.WithoutToday = append(choice.WithoutToday, file)
		}
	}
	err := c.before(ctx, act)
	if err == nil {
		err = c.c.Backups.Ask(ctx, choice)
	}
	if err != nil {
		return Asked{}, err
	}
	last, _, err := c.c.Backups.Last(ctx)
	c.c.Restart()
	if err != nil {
		return Asked{}, fmt.Errorf("backupapi: the wish is written down: %v", err) //nolint:errorlint // the codes say that nothing was done
	}
	return Asked{Asked: last.Asked}, nil
}

func (c *Calls) replaced(ctx context.Context, _ httpwire.NoParts) (Replaced, error) {
	all, err := sqlitestore.Earlier(ctx, c.c.Store)
	out := Replaced{States: make([]Past, len(all)), Unread: err != nil}
	for i := range all {
		x := &all[i]
		out.States[i] = Past{At: x.At, Until: x.Until, State: Name(x.Name), By: Replacer(x.By), Files: append([]string{}, x.Files...)}
		switch {
		case x.Fits == nil:
		case errors.Is(x.Fits, sqlitestore.ErrOlder):
			out.States[i].Refused = Refused(CodeOlder)
		case errors.Is(x.Fits, sqlitestore.ErrNewer):
			out.States[i].Refused = Refused(CodeNewer)
		default:
			out.States[i].Refused = Refused(CodeDamaged)
		}
	}
	return out, ctx.Err()
}
