package backupapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
)

// part is a run with the backups it is made of.
type part struct {
	all []backup.Backup
	Run
}

// parts are the backups by their runs, the newest first.
func (c *Calls) parts(ctx context.Context) (all []*part, sameDisk bool, err error) {
	folder, err := c.list(ctx)
	if err != nil {
		return nil, false, err
	}
	by := map[Name]*part{}
	for i := range folder.Backups {
		b := &folder.Backups[i]
		id := idOf(b, b.Run)
		p := by[id]
		if b.Run == "" || p != nil && slices.ContainsFunc(p.all, func(o backup.Backup) bool { return o.File == b.File }) {
			// It cannot be read, or somebody has copied a file of the run.
			id = idOf(b, b.Name)
			p = nil
		}
		if p == nil {
			p = partOf(id, b)
			by[id], all = p, append(all, p)
		}
		c.add(p, b)
	}
	ours, closed := c.identities()
	for _, p := range all {
		c.compare(p, ours)
		for _, f := range closed {
			if slices.ContainsFunc(p.all, func(b backup.Backup) bool { return b.File == f }) {
				p.Asks = append(p.Asks, Agreement(todayUnreadable+f))
			}
		}
	}
	return all, folder.SameDisk, nil
}

// compare says what sets p apart from the app's own files.
func (c *Calls) compare(p *part, ours map[string]string) {
	// A file that is not open, such as a damaged one, says nothing about its backups. Where
	// that holds for all of them nobody can tell.
	known := func(b backup.Backup) bool { return ours[b.File] != "" }
	other := func(b backup.Backup) bool { return known(b) && b.Store != ours[b.File] }
	if slices.ContainsFunc(p.all, other) || !slices.ContainsFunc(p.all, known) && slices.ContainsFunc(p.all, named) {
		p.Asks = append(p.Asks, otherStore)
	}
	for _, f := range c.c.Store.Files {
		if p.Why != unread && !slices.ContainsFunc(p.all, func(b backup.Backup) bool { return b.File == f.Name }) {
			p.Missing = append(p.Missing, f.Name)
		}
	}
}

// unreadable are the errors after which a restore asks before it takes the place of a file. A
// file that lacks rights is whole, and no yes helps there.
var unreadable = []error{
	sqlitestore.ErrDamaged, sqlitestore.ErrNewer, sqlitestore.ErrEdited, sqlitestore.ErrCopied, sqlitestore.ErrLogMissing, sqlitestore.ErrLogAlone,
}

func isUnreadable(err error) bool {
	return slices.ContainsFunc(unreadable, func(e error) bool { return errors.Is(err, e) })
}

func named(b backup.Backup) bool { return b.File != "" }

// identities are the names of the files that are open now, by which their backups
// are told from those of another store. closed are those that are there and unreadable: what
// only they have is lost when a backup takes their place.
func (c *Calls) identities() (open map[string]string, closed []string) {
	open = map[string]string{}
	set := c.c.Open()
	if set == nil {
		return open, nil
	}
	for _, f := range c.c.Store.Files {
		switch db, err := set.DB(f.Name); {
		case err == nil:
			open[f.Name] = db.Identity()
		case isUnreadable(err):
			closed = append(closed, f.Name)
		}
	}
	return open, closed
}

// idOf names a run by its time and its word, the same in each list.
func idOf(b *backup.Backup, word string) Name {
	sum := sha256.Sum256([]byte(word))
	return Name(b.Made.UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(sum[:6]))
}

func partOf(id Name, b *backup.Backup) *part {
	p := &part{Run: Run{
		Run: id, Made: b.Made, UnchangedSince: b.Since, Why: Why(b.Why), By: b.Who, Version: b.Version,
		Counts: map[string]Number{}, Files: []File{}, Without: []string{}, Missing: []string{}, Asks: []Agreement{},
	}}
	if b.Why == "" {
		p.Why = unread
	}
	return p
}

func (c *Calls) add(p *part, b *backup.Backup) {
	p.all = append(p.all, *b)
	p.Files = append(p.Files, File{File: b.File, Name: b.Name, Bytes: Number(b.Bytes)})
	if b.Since.After(p.UnchangedSince) {
		p.UnchangedSince = b.Since
	}
	for _, w := range b.Without {
		if !slices.Contains(p.Without, w) {
			p.Without = append(p.Without, w)
		}
	}
	for word, t := range c.c.Counts {
		if n, ok := b.Rows[t.Table]; ok && t.File == b.File {
			p.Counts[word] = Number(n)
		}
	}
	if p.Refused == "" {
		p.Refused = refusedOf(b.Fits)
	}
}

func refusedOf(f backup.Fit) Refused {
	switch f {
	case backup.StoreNewer:
		return Refused(CodeNewer)
	case backup.StoreDamaged:
		return Refused(CodeDamaged)
	case backup.StoreOtherApp:
		return Refused(CodeOtherApp)
	case backup.StoreNoAccess:
		return Refused(CodeNoAccess)
	case "":
		return ""
	default: // a reason of a later store, which cannot be taken either
		return Refused(CodeDamaged)
	}
}

// taken refuses when the list says that one of the files of these names cannot come back.
func (p *part) taken(names []string) error {
	for i := range p.all {
		if no := refusedOf(p.all[i].Fits); no != "" && slices.Contains(names, p.all[i].Name) {
			return &httpwire.Error{Code: errcode.Code(no), Message: "this backup cannot be brought back"}
		}
	}
	return nil
}

// agreed refuses while a person has not agreed to what p asks.
func (p *part) agreed(to []Agreement) error {
	if slices.Contains(p.Asks, otherStore) && !slices.Contains(to, otherStore) {
		return &httpwire.Error{Code: CodeNotAgreed, Reason: string(otherStore), Message: "this backup is of another server, or of a store that is gone"}
	}
	return nil
}

// overUnreadable refuses while a person has not agreed that a file of today that nobody can
// read goes, for those of files that a restore takes.
func (p *part) overUnreadable(files []Name, to []Agreement) error {
	for _, a := range p.Asks {
		file, is := strings.CutPrefix(string(a), todayUnreadable)
		if is && (len(files) == 0 || slices.Contains(files, Name(file))) && !slices.Contains(to, a) {
			return &httpwire.Error{Code: CodeNotAgreed, Reason: "today_unreadable", Message: "today's file " + strconv.Quote(file) + " cannot be read, so what only it has is lost"}
		}
	}
	return nil
}

func (c *Calls) part(ctx context.Context, id Name) (*part, error) {
	all, _, err := c.parts(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(all, func(p *part) bool { return p.Run.Run == id })
	if i < 0 {
		return nil, backup.ErrNotOurs
	}
	return all[i], nil
}
