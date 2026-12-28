package sqlitestore

import "testing"

func TestPlainSQL(t *testing.T) {
	for in, want := range map[string]string{
		"CREATE TABLE a(\n\tx int, -- a word\n\ty text)":    "CREATE TABLE a( x int, y text)",
		"CREATE TABLE a(x int /* two\nlines */ , y text)":   "CREATE TABLE a(x int , y text)",
		"CREATE TABLE a(x text default '  --  /* ')":        "CREATE TABLE a(x text default '  --  /* ')",
		"CREATE TABLE a(x text default 'it''s  here' , y)":  "CREATE TABLE a(x text default 'it''s  here' , y)",
		"CREATE TABLE \"a  b\"([c  d] int, `e  f` int)":     "CREATE TABLE \"a  b\"([c  d] int, `e  f` int)",
		"CREATE TABLE a(x int) -- without its end":          "CREATE TABLE a(x int)",
		"CREATE TABLE a(x int) /* the same":                 "CREATE TABLE a(x int)",
		"CREATE TABLE a(x text default 'without its end  )": "CREATE TABLE a(x text default 'without its end  )",
	} {
		if got := plainSQL(in); got != want {
			t.Errorf("plainSQL(%q) = %q, want %q", in, got, want)
		}
	}
}
