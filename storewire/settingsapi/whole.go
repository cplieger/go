package settingsapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire"
)

// Sections is what the list of the sections answers.
type Sections struct {
	Sections []SectionState `json:"sections"`
	// Missing is what the app cannot work without and is not set now: groups of sections
	// and tables, of which one each is enough. A section that somebody has saved is in it
	// again while something of it is not valid or a secret has to be typed again. It names
	// sections that the caller may not read, too.
	Missing [][]string `json:"missing"`
	// Confirmed is false until somebody has said that the settings are right: the app has data
	// from before them, or a restore, the way back to an earlier state, a file or a new version has changed what it goes by.
	// Waits are the effects it leaves alone until then. The set of the sign-in leaves both out.
	Confirmed *bool    `json:"confirmed,omitempty"`
	Waits     []Effect `json:"waits,omitzero"`
	// Tag is what a yes is about: all values that an effect rests on. Send it with
	// settings.confirm, and read the values after this list. It is left out where the caller
	// may not read each section.
	Tag string `json:"tag,omitempty"`
}

// SectionState is a section without its values.
type SectionState struct {
	// Saved is left out while nobody has saved the section.
	Saved *Saved `json:"saved,omitempty"`
	Name  string `json:"name"`
	Title string `json:"title"`
	// Invalid says that this version no longer takes something of what is stored.
	Invalid bool `json:"invalid"`
	// SecretMissing says that a person has to type a secret again.
	SecretMissing bool `json:"secret_missing"`
	// Offered says that a backup or a file has other values, which wait for a
	// person.
	Offered bool `json:"offered"`
	// Effects are what the app does by this section that nobody can take back, such as deleting
	// what is older than a number of days. It does none of it before somebody has confirmed
	// the settings.
	Effects []SectionEffect `json:"effects"`
	// Deletes is how much goes by the values of now as soon as somebody confirms them. It is
	// there while that waits, and empty where nothing goes. It is left out where the app
	// does not count, or where the effect names no field.
	Deletes []SectionLoss `json:"deletes,omitzero"`
}

func stateOf[T any](name, title string, st settings.Stored[T]) SectionState { //nolint:gocritic // the store gives it by value
	out := SectionState{Name: name, Title: title, Saved: savedOf(st.At, st.Who), Invalid: len(st.Invalid) > 0, Offered: st.Offered != nil}
	for _, state := range st.Secrets {
		out.SecretMissing = out.SecretMissing || state == settings.Again
	}
	return out
}

// Change is a line of the history. It never has a value.
type Change struct {
	At      time.Time `json:"at"`
	ID      string    `json:"id"`
	By      string    `json:"by"`
	Section string    `json:"section"`
	// Fields are the paths of what was changed, inside the section. A secret that
	// goes on with another address than it was given for ends with "(kept)".
	Fields []string `json:"fields"`
}

// ChangesQuery pages through the history.
type ChangesQuery struct {
	httpwire.Page
}

// Imported is what came of a file, or in a check what would.
type Imported struct {
	// Changed are the fields that are new, by the section that was taken in.
	Changed map[string][]string `json:"changed"`
	// Unknown counts, by section, the fields this version does not know. The empty
	// name has the sections and tables it does not know.
	Unknown map[string]Count `json:"unknown"`
	// Sections were taken in.
	Sections []string `json:"sections"`
	// Kept belong to this installation and stay as they were. The values of the
	// file are offered where the caller has the right of the section, but for a key where a
	// person has to save some of it.
	Kept []string `json:"kept"`
	// Absent are sections that the file does not hold, since nobody had saved them
	// where it was written, or whoever wrote it may not read them there. They stay as
	// they are.
	Absent []string `json:"absent"`
	// SecretsMissing are the secrets that a person has to type, such as
	// mail.password.
	SecretsMissing []string `json:"secrets_missing"`
}

// Count counts what a file has too much.
type Count int

// Range is that of the integers JSON holds exactly.
func (Count) Range() (lo, hi int64) { return 0, 1<<53 - 1 }

// largest is a little more than the store takes of a file, so that it is the
// store that says so.
const largest = 16<<20 + 1<<10

const mediaJSON = "application/json"

// history is how many lines the store keeps.
const history = 1000

// whole are the calls over all sections of the set.
func (s *Set) whole() part {
	row, path := s.Name+".", "/"+s.Name+"/"
	owners := []*httpwire.Owner{Owner(), storewire.Owner()}
	inFile := both([]errcode.Code{httpwire.CodeInvalidBody, CodeRightMissing, CodeNewerFile, CodeOldFile, CodeRuleFile, settings.FieldOpenSecret}, s.Codes)
	fromApp := both(owners, s.Owners)
	var actions []string
	var warns []errcode.Code
	for _, p := range s.sections {
		if !p.local {
			warns = both(warns, p.warns)
		}
		if !p.local && p.action != "" {
			actions = both(actions, []string{p.action})
		}
		inFile, fromApp = both(inFile, p.codes), both(fromApp, p.owners)
	}
	out := part{
		endpoints: []httpwire.Endpoint{
			{
				Name: row + "sections", Method: http.MethodGet, Path: path + "sections", Access: s.Read, Adapter: adapterName, Owners: owners,
				Summary:     "List the sections of the settings",
				Description: "Answers each section that the caller may read, without its values: whether anybody has saved it, whether something of it is no longer valid, and whether a secret has to be typed again. It says as well what the app cannot work without and is not set now, and whether somebody has confirmed the settings: until then the app deletes, trusts and shares nothing by them.",
				Response:    reflect.TypeFor[Sections](),
			},
			{
				Name: row + "changes", Method: http.MethodGet, Path: path + "changes", Access: s.Read, Adapter: adapterName, Owners: owners, List: true,
				Summary:     "Page through the history of the settings",
				Description: "Answers who changed which fields and when, newest first. It never has a value. It holds the last 1,000 changes, and only those of sections that the caller may read.",
				Query:       reflect.TypeFor[ChangesQuery](), Response: reflect.TypeFor[httpwire.List[Change]](),
			},
			{
				Name: row + "export", Method: http.MethodGet, Path: path + "export", Access: s.Read, Adapter: adapterName, Owners: owners, Kind: httpwire.Raw, ContentTypes: []string{mediaJSON},
				Summary:     "Take the settings away as a file",
				Description: "Answers one JSON file with every section, and the tables of the app that belong to its settings. No secret is in it, only which ones there were. It asks for the right of each section, and leaves out one that belongs to this installation when the caller may not read it.",
				Codes:       []errcode.Code{CodeRightMissing}, Reasons: rightReasons,
			},
			{
				Name: row + "import", Method: http.MethodPost, Path: path + "import", Access: s.Save, Adapter: adapterName, Owners: fromApp, RequestTypes: []string{mediaJSON}, MaxBody: largest,
				Summary:     "Bring a file of settings in",
				Description: "Takes a file that this app has written, all of it or nothing, in place of what is there. What belongs to this installation, such as its address, stays, and the values of the file are offered where the caller may save all of them. A field that is refused is named by its section, such as mail.port. It asks for the right of every other section, and for what a deletion asks for when a value of it deletes something. What the app deletes, trusts, shares or starts by a value that the file has changed waits until somebody confirms the settings. With the tag of " + row + "import.check it is refused for another file, and when anything has been saved since that check.",
				Query:       reflect.TypeFor[ImportQuery](), Response: reflect.TypeFor[Imported](), Codes: inFile, PersonActions: actions, Reasons: rightReasons,
			},
		},
		bindings: []httpwire.Binding{
			httpwire.Bind(row+"sections", s.list),
			httpwire.Bind(row+"changes", s.changes),
			httpwire.BindProducer(row+"export", s.export),
			httpwire.Bind(row+"import", s.take),
			httpwire.Bind(row+"import.check", s.checkFile),
		},
	}
	bringsIn := &out.endpoints[len(out.endpoints)-1]
	out.endpoints = append(out.endpoints, checkRow(row, path, bringsIn, warns))
	if s.confirmable() {
		access, rights, actions := s.confirmer()
		s.confirms = rights
		out.endpoints = append(out.endpoints, httpwire.Endpoint{
			Name: row + "confirm", Method: http.MethodPost, Path: path + "confirm", Access: access, Adapter: adapterName, Owners: fromApp, IfMatch: true,
			Summary:     "Say that the settings are right",
			Description: "The app may go by its settings from now on. Where its data is older than its settings, and after a restore, the way back to an earlier state, a file or a new version has changed what it goes by, it deletes, trusts, shares and starts nothing by them until somebody has looked at them. Whoever says it needs what a save of every section needs, since a start value can delete as well. If-Match has the tag of the list of the sections. Read that list first and the values after it, and show them, also after stale_version: then nobody says yes to a value they have not seen. Once more changes nothing.",
			Codes:       both(s.Codes, []errcode.Code{CodeRightMissing}), PersonActions: actions, Reasons: rightReasons,
		})
		out.bindings = append(out.bindings, httpwire.Bind(row+"confirm", s.confirm))
	}
	return out
}

// confirmable leaves out the set of the sign-in: the app's own settings are confirmed.
func (s *Set) confirmable() bool { return s.Name == ownSet }

func (s *Set) waits(ctx context.Context, q sqlitestore.Queryer, out *Sections) (err error) {
	if !s.confirmable() {
		return nil
	}
	if out.Waits, err = waiting(ctx, q); err != nil {
		return err
	}
	out.Confirmed = new(len(out.Waits) == 0)
	if slices.Contains(out.Waits, Deletes) {
		err = s.count(ctx, q, out.Sections)
	}
	if err != nil || s.hasAll(ctx, s.readAll) != nil {
		return err
	}
	now, err := s.bases(ctx, q)
	if err == nil {
		out.Tag, err = s.tag(ctx, q, now)
	}
	return err
}

func (s *Set) list(ctx context.Context, _ httpwire.NoParts) (Sections, error) {
	out := Sections{Sections: []SectionState{}}
	err := s.read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		set := map[string]bool{}
		for _, p := range s.sections {
			may, needed := s.mayRead(ctx, p), slices.Contains(slices.Concat(s.Needs...), p.name)
			if !may && !needed {
				continue
			}
			state, e := p.state(ctx, tx)
			if e != nil {
				return e
			}
			set[p.name] = state.Saved != nil && !state.Invalid && !state.SecretMissing
			if may {
				out.Sections = append(out.Sections, state)
			}
		}
		if out.Missing, err = s.missing(ctx, tx, set); err == nil {
			err = s.waits(ctx, tx, &out)
		}
		return err
	})
	return out, err
}

// count says in each section of the list how much goes by it after a yes.
func (s *Set) count(ctx context.Context, q sqlitestore.Queryer, sections []SectionState) (err error) {
	for _, p := range s.sections {
		if i := slices.IndexFunc(sections, func(o SectionState) bool { return o.Name == p.name }); i >= 0 {
			if sections[i].Deletes, err = p.losses(ctx, q); err != nil {
				return err
			}
		}
	}
	return nil
}

// missing are the groups of Needs of which nothing is set.
func (s *Set) missing(ctx context.Context, tx *sqlitestore.Tx, sections map[string]bool) ([][]string, error) {
	groups := [][]string{}
	for _, group := range s.Needs {
		is, err := s.oneIsSet(ctx, tx, group, sections)
		if err != nil {
			return groups, err
		}
		if !is {
			groups = append(groups, group)
		}
	}
	return groups, nil
}

// oneIsSet reports whether one of group is set: a section by sections, a table by its
// IsSet or with its first row, and another name by Has.
func (s *Set) oneIsSet(ctx context.Context, tx *sqlitestore.Tx, group []string, sections map[string]bool) (is bool, err error) {
	for _, n := range group {
		switch t, has := s.table(n), s.Has[n]; {
		case has != nil:
			is, err = has(ctx, tx)
		case t == nil:
			is = sections[n]
		case t.IsSet != nil:
			is, err = t.IsSet(ctx, tx)
		default:
			err = tx.QueryRowContext(ctx, `select exists(select 1 from "`+strings.ReplaceAll(n, `"`, `""`)+`")`).Scan(&is)
		}
		if is || err != nil {
			return is, err
		}
	}
	return false, nil
}

// changes pages through the history in memory: the store keeps a thousand lines
// at most, and the total counts only what the caller may see.
func (s *Set) changes(ctx context.Context, c httpwire.Call[httpwire.None, ChangesQuery, httpwire.None, httpwire.None]) (out httpwire.List[Change], err error) {
	pos, back, err := c.OpenCursor(nil)
	if err != nil {
		return out, err
	}
	var all []settings.ChangeRow
	err = s.read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		all, err = s.Settings.Changes(ctx, tx, 0, history)
		return err
	})
	if err != nil {
		return out, err
	}
	all = slices.DeleteFunc(all, func(r settings.ChangeRow) bool {
		// Nobody knows any more what right a section asked for that is gone.
		p := s.section(r.Section)
		return p == nil || !s.mayRead(ctx, p)
	})
	start, err := pageStart(all, pos, back, c.Limit)
	if err != nil {
		return out, err
	}
	end := min(start+c.Limit, len(all))
	out = httpwire.List[Change]{Items: make([]Change, 0, end-start), Offset: int64(start), Total: int64(len(all))}
	for _, r := range all[start:end] {
		out.Items = append(out.Items, Change{ID: strconv.FormatInt(r.ID, 10), At: r.At, By: r.Who, Section: r.Section, Fields: r.Fields})
	}
	if end < len(all) && end > start {
		if out.NextCursor, err = c.SealNext([]byte(out.Items[len(out.Items)-1].ID)); err != nil {
			return out, err
		}
	}
	switch {
	case start > 0 && end > start:
		out.PrevCursor, err = c.SealPrev([]byte(out.Items[0].ID))
	case start > 0: // the history has let all older lines go in the meantime
		out.PrevCursor, err = c.SealPrev([]byte("0"))
	}
	return out, err
}

// pageStart is where a page of all, newest first, begins. pos is the last line
// of the page before it, or with back the first one of the page after it.
func pageStart(all []settings.ChangeRow, pos []byte, back bool, limit int) (int, error) {
	if pos == nil {
		return 0, nil
	}
	id, err := strconv.ParseInt(string(pos), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("settingsapi: a cursor of its own does not read: %w", err)
	}
	at, there := slices.BinarySearchFunc(all, id, func(r settings.ChangeRow, id int64) int { return cmp.Compare(id, r.ID) })
	switch {
	case back:
		return max(at-limit, 0), nil
	case there:
		return at + 1, nil
	default: // the history has let the line go in the meantime
		return at, nil
	}
}

func (s *Set) export(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
	ctx := r.Context()
	if err := s.hasAll(ctx, s.readFile); err != nil {
		return err
	}
	db, err := s.File()
	if err != nil {
		return err
	}
	b, err := s.without(ctx, s.mayRead).Export(ctx, db, s.gives())
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", mediaJSON)
	w.Header().Set("Content-Disposition", `attachment; filename="`+s.Name+`.json"`)
	_, err = w.Write(b) //nolint:gosec,nolintlint // JSON, and sent as such
	return err
}

// gives are the tables of a file, as [settings.Settings.Export] takes them.
func (s *Set) gives() map[string]settings.GiveRows {
	all := make(map[string]settings.GiveRows, len(s.Tables))
	for _, t := range s.Tables {
		all[t.Name] = t.Give
	}
	return all
}

func (s *Set) tableNames() []string {
	names := make([]string, len(s.Tables))
	for i, t := range s.Tables {
		names[i] = t.Name
	}
	return names
}

func (s *Set) take(ctx context.Context, c httpwire.Call[httpwire.None, ImportQuery, httpwire.None, httpwire.None]) (out Imported, err error) {
	if e := s.hasAll(ctx, s.saveFile); e != nil {
		return out, e
	}
	b, err := io.ReadAll(c.Upload)
	if err != nil {
		return out, err
	}
	if out, err = s.bringIn(ctx, b, c.Query.Tag, httpwire.RequirePerson); err == nil {
		err = s.land(ctx)
	}
	return out, err
}

// bringIn saves the file sent, where nothing has changed since the check of it with tag. The app does not
// go by it before land. ask is for what a file deletes.
func (s *Set) bringIn(ctx context.Context, sent []byte, tag FileTag, ask askPerson) (Imported, error) {
	out := nothingYet()
	b, err := s.ofToday(ctx, sent)
	if err != nil {
		return out, err
	}
	var rep settings.Report
	mine := s.without(ctx, s.maySave) // May is the app's, and can read the store
	lacks := make([]error, len(s.sections))
	for i, p := range s.sections {
		if !p.local {
			lacks[i] = p.lacks(ctx, ask) // the guard is the app's too
		}
	}
	err = s.write(ctx, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		if err = s.unchanged(ctx, tx, sent, tag); err == nil {
			rep, err = s.takeFile(ctx, tx, mine, b, lacks)
		}
		return err
	})
	if err != nil {
		return out, err
	}
	return s.cameOf(&rep), nil
}

func nothingYet() Imported {
	return Imported{Changed: map[string][]string{}, Unknown: map[string]Count{}, Sections: []string{}, Kept: []string{}, Absent: []string{}, SecretsMissing: []string{}}
}

// cameOf is what the store says of a file, as a page gets it.
func (s *Set) cameOf(rep *settings.Report) Imported {
	out := nothingYet()
	out.Sections, out.Kept, out.SecretsMissing = append(out.Sections, rep.Sections...), append(out.Kept, rep.Kept...), append(out.SecretsMissing, rep.Again...)
	maps.Copy(out.Changed, rep.Changed)
	for _, p := range s.sections {
		if !slices.Contains(rep.Sections, p.name) && !slices.Contains(rep.Kept, p.name) {
			out.Absent = append(out.Absent, p.name)
		}
	}
	for name, n := range rep.Unknown {
		out.Unknown[name] = Count(n)
	}
	return out
}

// ofToday is the file b as this version of the app writes it.
func (s *Set) ofToday(ctx context.Context, b []byte) ([]byte, error) {
	db, err := s.File()
	if err != nil {
		return nil, err
	}
	b, err = s.Settings.Update(ctx, db, b, s.gives())
	switch {
	case !errors.Is(err, settings.ErrOtherForm):
		return b, err
	case errors.Is(err, sqlitestore.ErrNewer):
		return nil, &httpwire.Error{Code: CodeNewerFile, Message: "a newer version of this app has written the file"}
	case errors.Is(err, sqlitestore.ErrEdited):
		return nil, &httpwire.Error{Code: CodeOldFile, Message: "this version of the app can no longer read a file from the version that has written it"}
	case errors.Is(err, sqlitestore.ErrRule):
		says := "something in the file breaks a rule of this app's tables"
		if rule, _ := sqlitestore.Conflict(err); rule != "" {
			says += fmt.Sprintf(": %.100q", rule)
		}
		return nil, &httpwire.Error{Code: CodeRuleFile, Message: says}
	}
	return nil, err
}

// before are the sections as they are now.
func (s *Set) before(ctx context.Context, q sqlitestore.Queryer) (all []any, err error) {
	all = make([]any, len(s.sections))
	for i, p := range s.sections {
		if all[i], err = p.before(ctx, q); err != nil {
			return nil, err
		}
	}
	return all, nil
}

// fromFile puts the file b into the store, which holds it to its own rules.
func (s *Set) fromFile(ctx context.Context, tx *sqlitestore.Tx, mine *settings.Settings, b []byte) (settings.Report, error) {
	rows := map[string]settings.TakeRows{}
	for _, t := range s.Tables {
		rows[t.Name] = t.Take
	}
	rep, err := mine.Import(ctx, tx, s.Who(ctx), b, rows)
	if bad, is := errors.AsType[errcode.FieldErrors](err); is {
		err = &httpwire.Error{Code: httpwire.CodeInvalidBody, Message: "the file holds values that this app does not take", Fields: bad}
	}
	return rep, err
}

// takeFile brings the file b in, and holds each section it takes to its Rule.
func (s *Set) takeFile(ctx context.Context, tx *sqlitestore.Tx, mine *settings.Settings, b []byte, lacks []error) (rep settings.Report, err error) {
	before, err := s.before(ctx, tx)
	if err != nil {
		return rep, err
	}
	was, err := s.bases(ctx, tx)
	if err != nil {
		return rep, err
	}
	rep, err = s.fromFile(ctx, tx, mine, b)
	taken := func(p *sectionPart) bool { return err == nil && slices.Contains(rep.Sections, p.name) }
	for i, p := range s.sections {
		if taken(p) {
			err = p.imported(ctx, tx, before[i], lacks[i])
		}
	}
	if err == nil { // before the app's own Saved, which can already go by the new values
		err = s.changedBy(ctx, tx, was)
	}
	for _, p := range s.sections {
		if taken(p) {
			if err = p.landed(ctx, tx, rep.Changed[p.name]); err == nil {
				err = s.noted(ctx, tx, p.name, rep.Changed[p.name])
			}
		}
	}
	return rep, err
}
