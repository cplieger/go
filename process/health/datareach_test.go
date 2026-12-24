package health_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/process/health"
)

var (
	pathKinds = []string{"folder", "directory", "lock", "data", "export"}
	grants    = []string{"group", "other", "acl_user", "acl_group", "acl_everyone", "unproven"}
)

func reachCondition(id, pathKind, grant string) health.Condition {
	c := health.Condition{Code: "data_reach_wide", ID: id, Level: health.LevelWarning, Since: since}
	c.Facts.SetText("path_kind", health.Text(pathKind))
	c.Facts.SetText("grant", health.Text(grant))
	return c
}

func TestDataReachWideFields(t *testing.T) {
	t.Parallel()
	c := health.DataReachWide()
	if c.Name != "data_reach_wide" || c.Subject != "path" || c.Level != health.LevelWarning || c.Urgent || c.Seen || c.Meaning == "" {
		t.Errorf("DataReachWide() = {Name %q, Subject %q, Level %q, Urgent %t, Seen %t, Meaning %q}, want data_reach_wide, path, warning, false, false and a meaning",
			c.Name, c.Subject, c.Level, c.Urgent, c.Seen, c.Meaning)
	}
	want := []struct {
		name   string
		values []string
	}{{"path_kind", pathKinds}, {"grant", grants}}
	if len(c.Facts) != len(want) {
		t.Fatalf("DataReachWide() has %d facts, want %d", len(c.Facts), len(want))
	}
	for i, w := range want {
		f := c.Facts[i]
		if f.Name != w.name || f.Kind != health.FactText || !slices.Equal(f.Values, w.values) || f.Optional || f.Reading || f.Meaning == "" {
			t.Errorf("facts[%d] = %+v, want required text fact %q with values %v, not a reading, with a meaning", i, f, w.name, w.values)
		}
	}
	if err := (health.Codes{c}).Validate(); err != nil {
		t.Errorf("Validate() = %v, want nil", err)
	}
}

func TestDataReachWideIsFreshEachCall(t *testing.T) {
	t.Parallel()
	got := health.DataReachWide()
	got.Name = "changed"
	got.Facts[0].Values[0] = "changed"
	got.Facts[1].Values[0] = "changed"
	got.Facts[1].Name = "changed"
	next := health.DataReachWide()
	if next.Name != "data_reach_wide" || next.Facts[1].Name != "grant" ||
		!slices.Equal(next.Facts[0].Values, pathKinds) || !slices.Equal(next.Facts[1].Values, grants) {
		t.Errorf("DataReachWide() after changing an earlier answer = %+v, want the code unchanged", next)
	}
}

func TestDataReachWideAcceptsEveryPathKindAndGrant(t *testing.T) {
	t.Parallel()
	codes := health.Codes{health.DataReachWide()}
	for _, kind := range pathKinds {
		for _, grant := range grants {
			t.Run(kind+" "+grant, func(t *testing.T) {
				t.Parallel()
				if err := codes.Check(reachCondition("data_dir:folder", kind, grant)); err != nil {
					t.Errorf("Check() = %v, want nil", err)
				}
			})
		}
	}
	for _, tc := range []struct{ name, kind, grant, fact string }{
		{"path kind outside its values", "socket", "group", "path_kind"},
		{"grant outside its values", "folder", "everyone", "grant"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := codes.Check(reachCondition("data_dir:folder", tc.kind, tc.grant))
			if err == nil || !strings.Contains(err.Error(), `fact "`+tc.fact+`" is not a valid text`) {
				t.Errorf("Check() = %v, want fact %q refused", err, tc.fact)
			}
		})
	}
}

func TestValidateAdmitsAnEqualRepeat(t *testing.T) {
	t.Parallel()
	library := health.Codes{
		{Name: "store_full", Level: health.LevelProblem, Meaning: "m"},
		health.DataReachWide(),
	}
	codes := append(slices.Clone(library), health.DataReachWide(), health.Code{Name: "export_failed", Level: health.LevelWarning, Meaning: "m"})
	if err := codes.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
	t.Run("names read it once", func(t *testing.T) {
		t.Parallel()
		want := []string{"store_full", "data_reach_wide", "export_failed"}
		if got := codes.Names(); !slices.Equal(got, want) {
			t.Errorf("Names() = %v, want %v", got, want)
		}
	})
	t.Run("series read it once", func(t *testing.T) {
		t.Parallel()
		active := []health.Condition{reachCondition("store:main:lock", "lock", "other")}
		got := codes.Series(active, map[string][]string{"path": {"data_dir:folder"}})
		want := []health.Series{
			{Code: "data_reach_wide", ID: "data_dir:folder"},
			{Code: "data_reach_wide", ID: "store:main:lock", Active: true},
			{Code: "export_failed"},
			{Code: "store_full"},
		}
		if !slices.Equal(got, want) {
			t.Errorf("Series() = %v, want %v", got, want)
		}
	})
}

func TestValidateRefusesAnUnequalRepeat(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		mut  func(*health.Code)
	}{
		{"a fact dropped", func(c *health.Code) { c.Facts = c.Facts[:1] }},
		{"a fact renamed", func(c *health.Code) { c.Facts[1].Name = "grant_kind" }},
		{"a fact optional", func(c *health.Code) { c.Facts[1].Optional = true }},
		{"a fact a reading", func(c *health.Code) { c.Facts[1].Reading = true }},
		{"a fact's meaning", func(c *health.Code) { c.Facts[1].Meaning = "m" }},
		{"a value dropped", func(c *health.Code) { c.Facts[1].Values = c.Facts[1].Values[:5] }},
		{"a value changed", func(c *health.Code) { c.Facts[0].Values[4] = "exports" }},
		{"the level", func(c *health.Code) { c.Level = health.LevelProblem }},
		{"the subject", func(c *health.Code) { c.Subject = "folder" }},
		{"urgent", func(c *health.Code) { c.Urgent = true }},
		{"seen", func(c *health.Code) { c.Seen = true }},
		{"the meaning", func(c *health.Code) { c.Meaning = "m" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			other := health.DataReachWide()
			tc.mut(&other)
			codes := health.Codes{health.DataReachWide(), other}
			err := codes.Validate()
			want := `health: codes[1] "data_reach_wide": name repeats an earlier code, codes[0], with different fields`
			if err == nil || err.Error() != want {
				t.Errorf("Validate() = %v, want %q", err, want)
			}
		})
	}
}

func TestCheckReachIDGrammar(t *testing.T) {
	t.Parallel()
	codes := health.Codes{health.DataReachWide()}
	for _, id := range []string{
		"a", "0", strings.Repeat("a", 128), "data_dir:folder", "store:main:lock",
		"a.b", "a_b", "a-b", "a:b", "z9.-_:",
	} {
		t.Run("accepts "+id, func(t *testing.T) {
			t.Parallel()
			if err := codes.Check(reachCondition(id, "folder", "group")); err != nil {
				t.Errorf("Check() = %v, want nil", err)
			}
		})
	}
	t.Run("refuses 0 bytes", func(t *testing.T) {
		t.Parallel()
		err := codes.Check(reachCondition("", "folder", "group"))
		if err == nil || !strings.Contains(err.Error(), "id must be set exactly when the code has a subject") {
			t.Errorf("Check() = %v, want the missing id refused", err)
		}
	})
	for _, tc := range []struct{ name, id string }{
		{"129 bytes", strings.Repeat("b", 129)},
		{"a slash", "data_dir/folder"},
		{"an uppercase letter", "Data_dir:folder"},
		{"a non-ASCII byte", "data_dir:f\xc3\xb6lder"},
		{"a space", "data dir:folder"},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			t.Parallel()
			err := codes.Check(reachCondition(tc.id, "folder", "group"))
			want := `health: condition "data_reach_wide": id is not 1 to 128 bytes of a-z, 0-9, '.', '_', ':' or '-'`
			if err == nil || err.Error() != want {
				t.Fatalf("Check() = %v, want %q", err, want)
			}
			if strings.Contains(err.Error(), tc.id) {
				t.Errorf("Check() = %q, carries the id", err)
			}
		})
	}
	t.Run("binds every code with a subject", func(t *testing.T) {
		t.Parallel()
		c := connectionFailing()
		c.ID = "Owner/Repo"
		err := testCodes.Check(c)
		want := `health: condition "connection_failing": id is not 1 to 128 bytes of a-z, 0-9, '.', '_', ':' or '-'`
		if err == nil || err.Error() != want {
			t.Errorf("Check() of another code's id = %v, want %q", err, want)
		}
	})
}
