package sqlitestore_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
)

// wisher has the backups of the tests' store beside its folder.
func wisher(dir string, s *sqlitestore.Set) (*backup.Backups, error) {
	return backup.New(backup.Config{
		Store:  version(dir, 1),
		Open:   func() *sqlitestore.Set { return s },
		App:    "app",
		Dir:    filepath.Join(filepath.Dir(dir), "sqlite-backup"),
		Logger: version(dir, 1).Logger,
	})
}

// wish asks for the backups that are there, carries it out as a start does, and says
// what the app would show its people afterwards.
func wish(ctx context.Context, dir string, say func(what string, n int), again func() (*sqlitestore.Set, error)) error {
	b, err := wisher(dir, nil)
	if err != nil {
		return err
	}
	all, err := os.ReadDir(filepath.Join(filepath.Dir(dir), "sqlite-backup"))
	if err != nil {
		return err
	}
	c := backup.Choice{Who: "Alice"}
	for _, e := range all {
		c.Names = append(c.Names, e.Name())
	}
	err = b.Ask(ctx, c)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ask:", err)
		err = b.Ask(ctx, c)
	}
	if err != nil {
		return err
	}
	say("asked", 0)
	if err := b.CarryOut(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "carry out:", err)
	}
	s, err := again()
	if err != nil {
		return err
	}
	if b, err = wisher(dir, s); err != nil {
		return err
	}
	switch last, _, err := b.Last(ctx); {
	case err != nil:
		fmt.Fprintln(os.Stderr, "last:", err)
	case last.Refused != "":
		say("refused", 0)
	case !last.Ended.IsZero():
		say("back", 0)
	}
	if err := s.Close(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "close:", err)
	}
	return nil
}

// wished makes a store with n+3 saves and backups of the first n.
func wished(t *testing.T) (dir string, n int) {
	t.Helper()
	dir, n = grown(t)
	s := open(t, version(dir, 1))
	b, err := wisher(dir, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Run(t.Context(), backup.ByHand, ""); err != nil {
		t.Fatal(err)
	}
	for i := n + 1; i <= n+3; i++ {
		if err := saveN(s, i); err != nil {
			t.Fatal(err)
		}
	}
	closed(t, s)
	return dir, n
}

// granted starts the app after the cut. What the store holds and what Last says of it
// have to agree, with each other and with what the app had shown before.
func granted(r *recording, at, n int, dir string) error {
	ctx := context.Background()
	b, err := wisher(dir, nil)
	if err == nil {
		err = b.CarryOut(ctx)
	}
	if err != nil {
		return fmt.Errorf("the next start: %w", err)
	}
	s, err := sqlitestore.Open(ctx, version(dir, 1))
	if err != nil {
		return err
	}
	defer s.Close(ctx)
	if b, err = wisher(dir, s); err != nil {
		return err
	}
	last, asked, e1 := b.Last(ctx)
	accounts, e2 := content(s, "accounts")
	app, e3 := content(s, "app")
	if err := errors.Join(e1, e2, e3); err != nil {
		return err
	}
	back := accounts == model("accounts", n) && app == model("app", n)
	switch {
	case !back && (accounts != model("accounts", n+3) || app != model("app", n+3)):
		return fmt.Errorf("the files hold %.200s and %.200s", accounts, app)
	case !asked && (back || r.told("asked", at) > 0):
		return errors.New("nobody knows of the wish")
	case asked && (last.Ended.IsZero() || back != (last.Refused == "")):
		return fmt.Errorf("brought back: %v, and Last() = %+v", back, last)
	case r.told("back", at) > 0 && !back, r.told("refused", at) > 0 && back:
		return fmt.Errorf("brought back: %v, and the app had said otherwise", back)
	}
	return nil
}

func TestPowerCut_wish(t *testing.T) {
	ofThisPart(t)
	dir, n := wished(t)
	r, err := record(t, "wish", dir, n)
	if err != nil {
		t.Fatal(err)
	}
	if r.told("back", r.last) == 0 {
		t.Error("the wish was not carried out")
	}
	check := func(at int, dir string) error { return granted(r, at, n, dir) }
	judge(t, r, check)
	noticed(t, r, "folder", check)
}
