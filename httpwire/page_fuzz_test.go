package httpwire_test

import (
	"net/http"
	"testing"
)

// FuzzCursor_onlyASealedCursorOpens: whatever text a client sends as the
// cursor, only the one the API sealed opens and the empty one reads the first
// page; every other answers cursor_invalid, from the handler's OpenCursor, or
// before the handler for one over 1,416 bytes. Each fuzz process draws its own key, so a seed
// sealed in another process is one more text that must not open.
func FuzzCursor_onlyASealedCursorOpens(f *testing.F) {
	s := newPageStore(f, 10)
	s.api = s.build(f)
	sealed := pageOf(f, s.get("/api/items?limit=3", sessionA)).NextCursor
	f.Add(sealed)
	f.Add(sealed[:len(sealed)-1])
	f.Add(sealed + "A")
	f.Add("A" + sealed[1:])
	f.Add("")
	f.Add("AAAA")
	f.Add("not base64")
	f.Add(string(make([]byte, 1417)))
	f.Fuzz(func(t *testing.T, cursor string) {
		n := s.ran()
		rec := s.get(withCursor("/api/items", cursor, "limit", "3"), sessionA)
		switch cursor {
		case sealed, "":
			if rec.Code != http.StatusOK {
				t.Fatalf("a cursor the API sealed answered %d %q", rec.Code, rec.Body.String())
			}
		default:
			runs := 1
			if len(cursor) > 1416 {
				runs = 0
			}
			if env := envelopeOf(t, rec); rec.Code != http.StatusBadRequest || env.Code != "cursor_invalid" || s.ran() != n+runs {
				t.Fatalf("cursor %q answered %d %q after %d runs, want cursor_invalid after %d", cursor, rec.Code, env.Code, s.ran()-n, runs)
			}
		}
	})
}
