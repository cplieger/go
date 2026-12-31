package sqlitestore

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/core/sealed"
)

// The machine stopped after the first of two files had noted the key, and starts with
// another key.
func TestCheckKey_notedInOneFileAlone(t *testing.T) {
	ours, theirs := sealed.New([32]byte{1}), sealed.New([32]byte{2})
	file := func(name string) File {
		return File{Name: name, Parts: []Part{{Name: name, Steps: []Step{{SQL: "create table doors(id text primary key, code text) strict; insert into doors values('front', 'sealed')"}}, Secret: []string{"doors.code"}, Sealed: []string{"doors.code"}}}}
	}
	s, err := Create(t.Context(), Config{Dir: filepath.Join(t.TempDir(), "live"), Version: "1", Files: []File{file("app"), file("people")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	if k, err := s.CheckKey(t.Context(), ours); err != nil || k != (Key{Sealed: 2}) {
		t.Fatalf("CheckKey() = %+v, %v", k, err)
	}
	d, err := s.DB("people")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.saveOwn(t.Context(), func(c *conn) error { return c.do(t.Context(), "drop table sqlitestore_keys") }); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		k       *sealed.Sealer
		foreign bool
	}{{theirs, true}, {ours, false}, {theirs, true}} {
		if k, err := s.CheckKey(t.Context(), tt.k); err != nil || k.Foreign != tt.foreign {
			t.Errorf("CheckKey() = %+v, %v, want foreign: %t", k, err, tt.foreign)
		}
	}
}
