// Package copies brings the copies of an app's data into its API: what copies
// there are and how the last ones went, checking one, restoring one, taking
// that back. Making one is a job, so its call is jobs.Start with the
// permission Make.
package copies

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/copies"
	"github.com/cplieger/go/api"
)

// The permissions. A copy holds every secret in readable form, so whoever
// makes one or brings one back needs a grave one. Put them into the app's list.
var (
	Read    = api.Permission{Name: "copies.read", About: "See the copies of the data and check them."}
	Make    = api.Permission{Name: "copies.make", About: "Make a copy of all data, readable secrets included.", Grave: true, Fresh: true}
	Restore = api.Permission{Name: "copies.restore", About: "Replace the data by a copy.", Grave: true, Fresh: true}
)

// The refusals of the calls.
var (
	NoCopy      = api.Code{Name: "no_such_copy", Status: http.StatusNotFound, About: "No complete copy has this name."}
	Damaged     = api.Code{Name: "copy_damaged", Status: http.StatusConflict, About: "The copy is not what it was when it was made. Take another one."}
	TooNew      = api.Code{Name: "copy_too_new", Status: http.StatusConflict, About: "A newer version of the app made this copy. Install that version first."}
	OtherKey    = api.Code{Name: "copy_other_key", Status: http.StatusConflict, About: "This copy was sealed with another key file. Bring that key file along, or take a copy this installation made."}
	NoSpace     = api.Code{Name: "no_space", Status: http.StatusInsufficientStorage, About: "The disk has not enough free space for this."}
	CopyWaits   = api.Code{Name: "copy_waits", Status: http.StatusConflict, About: "A copy is being laid ready, or lies ready and the app is about to start with it. Wait for the start, or take that copy back first."}
	NothingLies = api.Code{Name: "nothing_to_take_back", Status: http.StatusConflict, About: "No copy lies ready."}
)

// Refusals are what With answers for a copy that cannot be read.
var Refusals = []api.Code{NoCopy, Damaged, TooNew, OtherKey, NoSpace}

// Config is what the calls need.
type Config struct {
	Set *copies.Set
	// DB is one of the Set's stores that a restore replaces.
	DB *bolttable.DB
	// Restart ends the app, so that its container starts it again. It is
	// called a moment after the answer to a restore.
	Restart func()
	Log     *slog.Logger // nil is slog.Default()

	waits *atomic.Bool // a copy lies ready or is on its way there
}

// LastRestore is how the last restore ended, or the one that waits for the
// app's start.
type LastRestore struct {
	State bolttable.RestoreState `json:"state"`
	// The copy it takes or took.
	Copy   string     `json:"copy"`
	Placed time.Time  `json:"placed"`
	Ended  *time.Time `json:"ended,omitempty"`
}

// CopyList is every complete copy, the newest first, and how the last tries
// went.
type CopyList struct {
	Items []copies.Copy `json:"items"`
	// When making a copy failed last, left out when the last one worked. The
	// app's log says why.
	Failed *time.Time `json:"failed,omitempty"`
	// Left out when there was none.
	LastRestore *LastRestore `json:"last_restore,omitempty"`
}

// CopyPlaced says what happens after a restore was asked for.
type CopyPlaced struct {
	Copy copies.Copy `json:"copy"`
	// The app ends now and starts again with the copy. If nobody starts it by
	// this time, the copy is left where it is and the data stays as it was.
	Until time.Time `json:"until"`
}

type one struct {
	Name string `path:"name" max:"40"`
}

const (
	reading = 15 * time.Minute // so long a large copy may take to read
	waits   = 15 * time.Minute // so long a copy laid ready is taken (bolttable)
)

// Calls gives the calls every app with copies has.
func Calls(c Config) []api.Call {
	if c.Log == nil {
		c.Log = slog.Default()
	}
	c.Restart, c.waits = sync.OnceFunc(c.Restart), new(atomic.Bool)
	return []api.Call{
		{
			Name: "copies.list", Method: http.MethodGet, Path: "/api/copies", Needs: Read.Name,
			About:  "Lists the copies of the data, whether the last one failed, and how the last restore ended.",
			Handle: api.Do(c.list),
		},
		{
			Name: "copies.check", Method: http.MethodPost, Path: "/api/copies/{name}/check", Needs: Read.Name, Hold: reading, Codes: []api.Code{NoCopy, Damaged, TooNew, OtherKey},
			About:  "Reads a copy whole and says what is in it.",
			Handle: api.Do(c.check),
		},
		{
			Name: "copies.restore", Method: http.MethodPost, Path: "/api/copies/{name}/restore", Needs: Restore.Name, Hold: reading, Codes: append([]api.Code{CopyWaits}, Refusals...),
			About:  "Checks a copy, lays it ready and restarts the app, which then goes on with the copy's data. What was saved since is lost; the replaced file is kept. Accounts do not come back with it, that is a command on the server.",
			Handle: api.Do(c.restore),
		},
		{
			Name: "copies.take_back", Method: http.MethodDelete, Path: "/api/copies/waiting", Needs: Restore.Name, Codes: []api.Code{NothingLies},
			About:  "Takes back a copy that lies ready, when the app did not restart.",
			Handle: api.Do(c.takeBack),
		},
	}
}

func (c *Config) list(context.Context, struct{}) (CopyList, error) {
	all, err := c.Set.List()
	if err != nil {
		return CopyList{}, err
	}
	out := CopyList{Items: all}
	if f := c.Set.Failed(); f != nil {
		out.Failed = &f.At
	}
	last, err := c.DB.LastRestore()
	if last != nil {
		out.LastRestore = &LastRestore{State: last.State, Copy: filepath.Base(filepath.Dir(last.From)), Placed: last.Placed}
		if !last.Ended.IsZero() {
			out.LastRestore.Ended = &last.Ended
		}
	}
	return out, err
}

func (c *Config) check(ctx context.Context, in one) (copies.Copy, error) {
	if err := c.known(in.Name); err != nil {
		return copies.Copy{}, err
	}
	got, err := c.Set.Check(ctx, in.Name)
	return got, c.refusal(ctx, in.Name, err)
}

func (c *Config) restore(ctx context.Context, in one) (CopyPlaced, error) {
	if err := c.known(in.Name); err != nil {
		return CopyPlaced{}, err
	}
	// A second one would put its copy in the place of the first one's, whose
	// caller has heard that it is accepted, or take it away when it fails.
	if !c.waits.CompareAndSwap(false, true) {
		return CopyPlaced{}, api.Refuse(CopyWaits, "")
	}
	got, err := c.Set.Place(ctx, in.Name)
	if err != nil {
		c.waits.Store(false)
		return CopyPlaced{}, c.refusal(ctx, in.Name, err)
	}
	time.AfterFunc(time.Second, c.Restart) // after the answer
	return CopyPlaced{Copy: got, Until: time.Now().Add(waits).UTC()}, nil
}

func (c *Config) takeBack(context.Context, struct{}) (api.None, error) {
	was, err := c.Set.TakeBack()
	if err == nil && was {
		c.waits.Store(false)
	}
	if err == nil && !was {
		return api.None{}, api.Refuse(NothingLies, "")
	}
	return api.None{}, err
}

// With checks the file of c.DB in the copy name and gives it to f; what is
// wrong with the other files of the copy does not matter here. An error comes
// back as the calls here refuse it, see Refusals.
func (c *Config) With(ctx context.Context, name string, f func(file string) error) error {
	at := slices.IndexFunc(c.Set.Stores, func(s copies.Store) bool { return s.DB == c.DB })
	if at < 0 {
		return errors.New("copies: Config.DB is none of the stores of Config.Set")
	}
	if err := c.known(name); err != nil {
		return err
	}
	file := c.Set.Stores[at].Name
	_, err := c.Set.Check(ctx, name, file)
	if err == nil {
		err = f(filepath.Join(c.Set.Path(name), file))
	}
	return c.refusal(ctx, name, err)
}

// known refuses a name no complete copy has.
func (c *Config) known(name string) error {
	all, err := c.Set.List()
	if err == nil && !slices.ContainsFunc(all, func(k copies.Copy) bool { return k.Name == name }) {
		return api.Refuse(NoCopy, "")
	}
	return err
}

// refusal says what a caller hears of err. Anything else is the app's own.
func (c *Config) refusal(ctx context.Context, name string, err error) error {
	var code api.Code
	var file *fs.PathError
	switch {
	case err == nil || ctx.Err() != nil:
		return err
	case errors.Is(err, bolttable.ErrNoSpace):
		code = NoSpace
	case errors.Is(err, bolttable.ErrWrongKey):
		code = OtherKey
	case errors.Is(err, bolttable.ErrNewerBuild):
		code = TooNew
	case errors.Is(err, bolttable.ErrCorrupt), errors.Is(err, bolttable.ErrInvalidFile), errors.Is(err, bolttable.ErrUpgradeBlocked), errors.As(err, &file):
		code = Damaged
	default:
		return err
	}
	cmp.Or(c.Log, slog.Default()).WarnContext(ctx, "a copy is refused", "copy", name, "code", code.Name, "error", err)
	return api.Refuse(code, "")
}
