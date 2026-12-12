package toast

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
)

var clientRule = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func FuzzReport(f *testing.F) {
	for _, s := range []string{"page-1", "", "a b", "é", strings.Repeat("a", 64), strings.Repeat("a", 65), "a\nb", "x\x00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, client string) {
		s, _ := presenceService()
		err := s.Report(t.Context(), Principal{Account: "alice"}, client, true, true)
		valid := len(client) >= 1 && len(client) <= 64 && clientRule.MatchString(client)
		if valid != (err == nil) {
			t.Fatalf("Report(%q) = %v, want accepted %v", client, err, valid)
		}
		if err == nil {
			return
		}
		fs, ok := errors.AsType[errcode.FieldErrors](err)
		if !ok || len(fs) != 1 || fs[0].Path != "client" || !fs[0].Valid() {
			t.Fatalf("Report(%q) = %v, want one valid client field", client, err)
		}
		if len(client) >= 4 && strings.Contains(err.Error(), client) {
			t.Fatalf("the error %q echoes the client", err)
		}
	})
}
