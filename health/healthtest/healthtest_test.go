package healthtest_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/health/v2/healthtest"
)

// told keeps what a check says in place of failing.
type told struct {
	testing.TB
	said []string
}

func (*told) Helper()                          {}
func (t *told) Errorf(format string, a ...any) { t.said = append(t.said, fmt.Sprintf(format, a...)) }

func TestCheckDetail(t *testing.T) {
	codes := health.Codes{{Name: "store_full"}, {Name: "export_failed"}, {Name: "store_full"}}
	some := map[string]string{"store_full": "The store takes nothing more."}
	got := &told{TB: t}
	healthtest.CheckDetail(got, codes, func(code string) string { return some[code] })
	if want := []string{"the condition export_failed has no sentence for the log"}; !slices.Equal(got.said, want) {
		t.Errorf("said %q, want %q", got.said, want)
	}
	got.said = nil
	healthtest.CheckDetail(got, codes, nil)
	if len(got.said) != 2 {
		t.Errorf("without a function said %q, want each code once", got.said)
	}
	some["export_failed"] = "The newest export failed."
	healthtest.CheckDetail(t, codes, func(code string) string { return some[code] })
}
