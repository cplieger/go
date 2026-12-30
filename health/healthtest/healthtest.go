// Package healthtest holds what an app's tests hold against its condition
// codes.
package healthtest

import (
	"testing"

	"github.com/cplieger/go/health/v2"
)

// CheckDetail fails t for each code of codes that detail has no sentence for,
// so that a code a library adds cannot reach the log without one. Hand it the
// function of health.ConditionLogOptions.Detail; nil has a sentence for none.
func CheckDetail(t testing.TB, codes health.Codes, detail func(code string) string) {
	t.Helper()
	for _, name := range codes.Names() {
		if detail == nil || detail(name) == "" {
			t.Errorf("the condition %s has no sentence for the log", name)
		}
	}
}
