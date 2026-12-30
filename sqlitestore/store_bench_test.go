package sqlitestore_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/sqlitestore"
)

func BenchmarkSmall(b *testing.B) {
	s, err := sqlitestore.Create(b.Context(), sqlitestore.Config{Dir: filepath.Join(b.TempDir(), "live"), Version: "1", Files: []sqlitestore.File{file("app", people...)}})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = s.Close(context.Background()) })
	d, err := s.DB("app")
	if err != nil {
		b.Fatal(err)
	}
	n := 0
	b.Run("save", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			n++
			if err := d.Save(b.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
				if _, err := tx.ExecContext(ctx, "insert into people(mail) values(?) on conflict(mail) do update set mail = excluded.mail", n); err != nil {
					return err
				}
				_, err := tx.ExecContext(ctx, "insert into marks(who) select id from people where mail = ? order by id limit 1", n)
				return err
			}); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("read", func(b *testing.B) {
		if err := d.Save(b.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			if _, err := tx.ExecContext(ctx, "insert into people(id, mail) values(1, 'a') on conflict do nothing"); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, "insert into marks(who) values(1)")
			return err
		}); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		for b.Loop() {
			if err := d.Read(b.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
				var mail string
				return tx.QueryRowContext(ctx, "select p.mail from people p join marks m on m.who = p.id where p.id = ? order by m.id desc limit 1", 1).Scan(&mail)
			}); err != nil {
				b.Fatal(err)
			}
		}
	})
}
