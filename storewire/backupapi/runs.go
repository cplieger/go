package backupapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"

	"github.com/cplieger/go/httpwire"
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
	ours := c.identities()
	for _, p := range all {
		c.compare(p, ours)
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

func named(b backup.Backup) bool { return b.File != "" }

// identities are the names of the files that are open now, by which their backups
// are told from those of another store.
func (c *Calls) identities() map[string]string {
	all := map[string]string{}
	if set := c.c.Open(); set != nil {
		for _, f := range c.c.Store.Files {
			if db, err := set.DB(f.Name); err == nil {
				all[f.Name] = db.Identity()
			}
		}
	}
	return all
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
	default:
		return ""
	}
}

// agreed refuses while a person has not agreed to what p asks.
func (p *part) agreed(to []Agreement) error {
	if slices.Contains(p.Asks, otherStore) && !slices.Contains(to, otherStore) {
		return &httpwire.Error{Code: CodeNotAgreed, Reason: string(otherStore), Message: "this backup is of another server, or of a store that is gone"}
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
