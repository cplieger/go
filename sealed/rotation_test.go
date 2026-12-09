package sealed

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// recordIDs returns two key IDs for record tests, built at run time so the
// source holds no key-shaped literal.
func recordIDs() (oldID, newID string) { return strings.Repeat("0a", 16), strings.Repeat("b1", 16) }

// recordText joins lines into a record's text, each line ended by LF.
func recordText(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

// TestRecordFormat checks the rotation record against docs/format.md's
// grammar: the version line, old, then new, rotated and ttl together, the
// state, then one hook line per hook in name order, refusing every other
// text with errRecordFormat.
func TestRecordFormat(t *testing.T) {
	oldID, newID := recordIDs()
	golden := recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 946684800",
		"ttl 86400", "state resealed", "hook accounts.users", "hook product.settings")
	t.Run("golden", func(t *testing.T) {
		r := record{oldID: oldID, newID: newID, rotated: 946684800, ttl: 86400, state: stateResealed, hooks: []string{"product.settings", "accounts.users"}}
		if got := string(encodeRecord(&r)); got != golden {
			t.Errorf("encodeRecord =\n%s\nwant\n%s", got, golden)
		}
		got, err := parseRecord([]byte(golden))
		if err != nil {
			t.Fatalf("parseRecord: %v", err)
		}
		if got.oldID != oldID || got.newID != newID || got.rotated != 946684800 || got.ttl != 86400 || got.state != stateResealed {
			t.Errorf("parseRecord = %+v; want old %s, new %s, rotated 946684800, ttl 86400, resealed", got, oldID, newID)
		}
		if want := []string{"accounts.users", "product.settings"}; !slices.Equal(got.hooks, want) {
			t.Errorf("hooks = %q, want %q", got.hooks, want)
		}
	})
	t.Run("states", func(t *testing.T) {
		cases := map[string]struct {
			text  string
			state recordState
		}{
			"rotating before rotate": {recordText("sealed rotation 1", "old "+oldID, "state rotating"), stateRotating},
			"rotating after rotate":  {recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 0", "ttl 0", "state rotating"), stateRotating},
			"retired":                {recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl 7", "state retired", "hook a"), stateRetired},
			"done":                   {recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl 9223372036", "state done", "hook a"), stateDone},
		}
		for name, c := range cases {
			t.Run(name, func(t *testing.T) {
				r, err := parseRecord([]byte(c.text))
				if err != nil {
					t.Fatalf("parseRecord: %v", err)
				}
				if r.state != c.state {
					t.Errorf("state = %d, want %d", r.state, c.state)
				}
				if got := string(encodeRecord(&r)); got != c.text {
					t.Errorf("encodeRecord = %q, want %q", got, c.text)
				}
			})
		}
	})
	t.Run("holder name bounds", func(t *testing.T) {
		longest := strings.Repeat("n", 128) + "." + strings.Repeat("t", 128)
		text := recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl 0", "state resealed", "hook -./_09az", "hook "+longest)
		if _, err := parseRecord([]byte(text)); err != nil {
			t.Errorf("parseRecord of a 257-byte name and every alphabet class = %v, want nil", err)
		}
		hooks := make([]string, maxHooks)
		for i := range hooks {
			hooks[i] = fmt.Sprintf("h%04d", i)
		}
		many := record{oldID: oldID, newID: newID, rotated: 7, state: stateResealed, hooks: hooks}
		if _, err := parseRecord(encodeRecord(&many)); err != nil {
			t.Errorf("parseRecord of 4,096 hooks = %v, want nil", err)
		}
		many.hooks = append(many.hooks, "z")
		if _, err := parseRecord(encodeRecord(&many)); !errors.Is(err, errRecordFormat) {
			t.Errorf("parseRecord of 4,097 hooks = %v, want errRecordFormat", err)
		}
	})
	head := []string{"sealed rotation 1", "old " + oldID, "new " + newID, "rotated 7", "ttl 0"}
	resealed := func(lines ...string) string { return recordText(append(slices.Clone(head), lines...)...) }
	undecodable := map[string]string{
		"empty":                 "",
		"only a line feed":      "\n",
		"another version":       recordText("sealed rotation 2", "old "+oldID, "state rotating"),
		"no final line feed":    strings.TrimSuffix(recordText("sealed rotation 1", "old "+oldID, "state rotating"), "\n"),
		"CRLF":                  strings.ReplaceAll(recordText("sealed rotation 1", "old "+oldID, "state rotating"), "\n", "\r\n"),
		"blank line":            recordText("sealed rotation 1", "old "+oldID, "", "state rotating"),
		"no old line":           recordText("sealed rotation 1", "state rotating"),
		"uppercase id":          recordText("sealed rotation 1", "old "+strings.ToUpper(oldID), "state rotating"),
		"short id":              recordText("sealed rotation 1", "old "+oldID[1:], "state rotating"),
		"new equal to old":      recordText("sealed rotation 1", "old "+oldID, "new "+oldID, "rotated 7", "ttl 0", "state rotating"),
		"new without rotated":   recordText("sealed rotation 1", "old "+oldID, "new "+newID, "state rotating"),
		"rotated without new":   recordText("sealed rotation 1", "old "+oldID, "rotated 7", "state rotating"),
		"negative rotated":      recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated -1", "ttl 0", "state rotating"),
		"leading zero":          recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 07", "ttl 0", "state rotating"),
		"plus sign":             recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated +7", "ttl 0", "state rotating"),
		"rotated past int64":    recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 9223372036854775808", "ttl 0", "state rotating"),
		"new with no ttl line":  recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "state resealed", "hook a"),
		"rotating with no ttl":  recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "state rotating"),
		"ttl without new":       recordText("sealed rotation 1", "old "+oldID, "ttl 0", "state rotating"),
		"ttl before rotated":    recordText("sealed rotation 1", "old "+oldID, "new "+newID, "ttl 0", "rotated 7", "state rotating"),
		"negative ttl":          recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl -1", "state resealed", "hook a"),
		"ttl leading zero":      recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl 01", "state resealed", "hook a"),
		"ttl plus sign":         recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl +1", "state resealed", "hook a"),
		"empty ttl":             recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl ", "state resealed", "hook a"),
		"ttl past a Duration":   recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl 9223372037", "state resealed", "hook a"),
		"no state":              recordText("sealed rotation 1", "old "+oldID),
		"unknown state":         recordText("sealed rotation 1", "old "+oldID, "state paused"),
		"empty state":           recordText("sealed rotation 1", "old "+oldID, "state "),
		"rotating with a hook":  recordText("sealed rotation 1", "old "+oldID, "state rotating", "hook a"),
		"resealed with no hook": resealed("state resealed"),
		"resealed with no new":  recordText("sealed rotation 1", "old "+oldID, "state resealed", "hook a"),
		"hooks out of order":    resealed("state resealed", "hook b", "hook a"),
		"duplicate hook":        resealed("state resealed", "hook a", "hook a"),
		"empty hook name":       resealed("state resealed", "hook "),
		"uppercase hook name":   resealed("state resealed", "hook A"),
		"space in hook name":    resealed("state resealed", "hook a b"),
		"258-byte hook name":    resealed("state resealed", "hook "+strings.Repeat("a", 258)),
		"lines out of order":    recordText("sealed rotation 1", "state rotating", "old "+oldID),
		"unknown line":          resealed("state resealed", "hook a", "extra x"),
		"two spaces":            recordText("sealed rotation 1", "old  "+oldID, "state rotating"),
	}
	for name, text := range undecodable {
		t.Run(name, func(t *testing.T) {
			if r, err := parseRecord([]byte(text)); !errors.Is(err, errRecordFormat) {
				t.Errorf("parseRecord = %+v, %v; want errRecordFormat", r, err)
			}
		})
	}
}
