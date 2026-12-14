package callgate

import (
	"reflect"
	"testing"
	"time"
)

// TestSameStateSeesEachField: publish hears a change in any field the gate
// sets, so the observer misses none.
func TestSameStateSeesEachField(t *testing.T) {
	base := State{Health: HealthDisabled, Code: StateCredentialDisabled, Reason: "the credential was refused: answered 401", Disable: DisableRefused, Status: 401}
	edits := map[string]func(*State){
		"until":   func(s *State) { s.Until = time.Unix(1, 0) },
		"health":  func(s *State) { s.Health = HealthDegraded },
		"code":    func(s *State) { s.Code = StateCredentialWait },
		"reason":  func(s *State) { s.Reason = "rate limited" },
		"group":   func(s *State) { s.Group = "arr" },
		"pools":   func(s *State) { s.Pools = []PoolState{{Name: "search"}} },
		"rest":    func(s *State) { s.rest.Health = HealthDegraded },
		"disable": func(s *State) { s.Disable = DisableRepeated },
		"status":  func(s *State) { s.Status = 403 },
	}
	for name, edit := range edits {
		s := base
		edit(&s)
		if sameState(&base, &s) {
			t.Errorf("a State differing in %s reads the same", name)
		}
	}
	if n := reflect.TypeFor[State]().NumField(); n != len(edits) {
		t.Errorf("State has %d fields and this test edits %d: add the new field here and to sameState", n, len(edits))
	}
	if same := base; !sameState(&base, &same) {
		t.Error("a State does not read the same as its copy")
	}
}
