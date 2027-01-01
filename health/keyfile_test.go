package health_test

import (
	"testing"

	"github.com/cplieger/go/health/v2"
)

func TestKeyFileCodes(t *testing.T) {
	t.Parallel()
	for name, code := range map[string]func() health.Code{
		"key_file_missing":  health.KeyFileMissing,
		"key_file_foreign":  health.KeyFileForeign,
		"key_file_gone":     health.KeyFileGone,
		"key_file_older":    health.KeyFileOlder,
		"key_file_unusable": health.KeyFileUnusable,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := code()
			more := map[string]func(*health.Facts){ // the fact beside the path
				"key_file_older":    func(f *health.Facts) { f.SetInstant("needed_key_at", since) },
				"key_file_unusable": func(f *health.Facts) { f.SetText("reason", "wrong_owner") },
			}[name]
			urgent, facts := more != nil || name == "key_file_gone", 1
			if more != nil {
				facts = 2
			}
			if got.Subject != "" || got.Urgent != urgent || got.Seen || len(got.Facts) != facts || got.Facts[0].Optional || got.Facts[0].Reading {
				t.Errorf("%+v, want a code without instances, urgent: %v, and %d facts that are always there", got, urgent, facts)
			}
			codes := health.Codes{got, code()} // a library's list and an app's
			if err := codes.Validate(); err != nil {
				t.Errorf("Validate: %v", err)
			}
			c := health.Condition{Code: name, Level: health.LevelProblem, Since: since}
			if err := codes.Check(c); err == nil {
				t.Error("Check takes a condition that does not say where the file is")
			}
			c.Facts.SetText("path", "/data/key/secret.key")
			if more != nil {
				if err := codes.Check(c); err == nil {
					t.Error("Check takes a condition without its second fact")
				}
				more(&c.Facts)
			}
			if err := codes.Check(c); err != nil {
				t.Errorf("Check: %v", err)
			}
			got.Facts[0].Name = "changed"
			if next := code().Facts[0].Name; next != "path" {
				t.Errorf("after a change of one answer the next has the fact %q", next)
			}
		})
	}
}
