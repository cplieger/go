package health_test

import (
	"testing"

	"github.com/cplieger/go/health/v2"
)

func TestKeyFileMissing(t *testing.T) {
	t.Parallel()
	code := health.KeyFileMissing()
	if code.Subject != "" || code.Urgent || code.Seen || len(code.Facts) != 1 || code.Facts[0].Optional || code.Facts[0].Reading {
		t.Errorf("KeyFileMissing() = %+v, want a code without instances and one fact that is always there", code)
	}
	codes := health.Codes{code, health.KeyFileMissing()} // a library's list and an app's
	if err := codes.Validate(); err != nil {
		t.Errorf("Validate: %v", err)
	}
	c := health.Condition{Code: "key_file_missing", Level: health.LevelProblem, Since: since}
	if err := codes.Check(c); err == nil {
		t.Error("Check takes a condition that does not say where the file has to be")
	}
	c.Facts.SetText("path", "/data/key/secret.key")
	if err := codes.Check(c); err != nil {
		t.Errorf("Check: %v", err)
	}
	code.Facts[0].Name = "changed"
	if got := health.KeyFileMissing().Facts[0].Name; got != "path" {
		t.Errorf("after a change of one answer the next has the fact %q", got)
	}
}
