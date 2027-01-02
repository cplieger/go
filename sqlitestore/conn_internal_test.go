package sqlitestore

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"
)

// SQLite reads the folder for its temporary files without a lock. A store that opens while another
// one sorts, and a backup by night, must not change it.
func TestTempDir_isSetOnce(t *testing.T) {
	make := func() (*Set, string) {
		t.Helper()
		part := Part{Name: "app", Steps: []Step{{SQL: "create table notes(body text not null) strict"}}}
		s, err := Create(t.Context(), Config{Dir: filepath.Join(t.TempDir(), "live"), Version: "1", Logger: slog.New(slog.DiscardHandler), Files: []File{{Name: "app", Parts: []Part{part}}}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close(context.WithoutCancel(t.Context())) })
		var dir string
		if err := s.dbs["app"].w.QueryRowContext(t.Context(), "pragma temp_store_directory").Scan(&dir); err != nil {
			t.Fatal(err)
		}
		return s, dir
	}
	first, before := make()
	if filepath.Base(before) != "live" {
		t.Errorf("SQLite puts its temporary files into %q, want the folder of the live files", before)
	}
	if err := first.dbs["app"].Backup(t.Context(), filepath.Join(t.TempDir(), "b.db")); err != nil {
		t.Fatal(err)
	}
	if _, after := make(); after != before {
		t.Errorf("after a backup and another store it is %q, and it was %q", after, before)
	}
}
