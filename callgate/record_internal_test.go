package callgate

import (
	"context"
	"testing"

	"github.com/cplieger/go/masked"
)

type noRecords struct{}

func (noRecords) Disables(context.Context, string) ([]Record, error)  { return nil, nil }
func (noRecords) PutDisable(context.Context, string, Record) error    { return nil }
func (noRecords) DeleteDisable(context.Context, string, string) error { return nil }
func (noRecords) Hash(context.Context, masked.Secret) (string, error) { return "", nil }
func (noRecords) Verify(context.Context, string, masked.Secret) (bool, error) {
	return false, nil
}

// TestUncheckedCredentialNeverAdmitted: a credential whose record check has
// not passed, at Bind or since its memory was evicted, is checked again
// before it is sent, so a disabled key never runs on lost memory.
func TestUncheckedCredentialNeverAdmitted(t *testing.T) {
	dests, _ := ParseDestinations([]string{"http://svc.test/"})
	g, err := New(Config{Service: "svc", Destinations: dests, Classify: func(error) Answer { return Answer{Kind: OK} }, Disables: &noRecords{}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	b := g.Bind(ended, masked.NewSecret("key-a"))
	_, wait, _, err := b.admitOnce(t.Context(), Person, false, nil)
	if wait == nil || err != nil {
		t.Errorf("admitOnce of an unchecked credential = wait %v, err %v; want a wait to check its record", wait, err)
	}
}
