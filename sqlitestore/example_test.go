package sqlitestore_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/cplieger/go/sqlitestore"
)

func Example() {
	tmp, err := os.MkdirTemp("", "")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(tmp)
	ctx := context.Background()
	c := sqlitestore.Config{
		Dir:     filepath.Join(tmp, "sqlite-live"),
		Version: "1.0.0",
		Files: []sqlitestore.File{{
			Name: "notes",
			Parts: []sqlitestore.Part{{Name: "app", Steps: []sqlitestore.Step{
				{SQL: `create table notes(id integer primary key autoincrement, body text not null) strict`},
			}}},
		}},
	}
	set, err := sqlitestore.Open(ctx, c)
	if errors.Is(err, sqlitestore.ErrMissing) { // an app asks more than this before it calls it a first start
		set, err = sqlitestore.Create(ctx, c)
	}
	if err != nil {
		panic(err)
	}
	defer set.Close(ctx)
	notes, err := set.DB("notes")
	if err != nil {
		panic(err)
	}

	err = notes.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "insert into notes(body) values(?)", "buy milk")
		return err
	})
	if err != nil {
		panic(err)
	}

	err = notes.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		return sqlitestore.Each(ctx, tx, func(r *sql.Rows) error {
			var id int
			var body string
			err := r.Scan(&id, &body)
			fmt.Println(id, body)
			return err
		}, "select id, body from notes order by id limit 50")
	})
	if err != nil {
		panic(err)
	}
	// Output: 1 buy milk
}
