package storewire_test

import (
	"context"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/storewire"
)

func ExampleKeep() {
	type added struct {
		Number int `json:"number"`
	}
	// add belongs to the app, and a Keyed call and a job both use it.
	add := func(ctx context.Context, db *sqlitestore.DB, text string) (added, error) {
		var a added
		err := db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
			row := tx.QueryRowContext(ctx, "insert into notes(body) values(?) returning number", text)
			if err := row.Scan(&a.Number); err != nil {
				return err
			}
			return storewire.Keep(ctx, tx, a, nil)
		})
		return a, err
	}
	_ = add
}
