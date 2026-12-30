package sealed

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// The end is the one Seal wrote, to the second, for a Sealer and an Opener alike, and
// nothing comes with a refusal.
func TestOpenExpiring(t *testing.T) {
	const purpose = Purpose("test/expiring")
	synctest.Test(t, func(t *testing.T) {
		s := NewEphemeral()
		value, err := s.Seal(purpose, []byte("payload"), 90*time.Second+time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		want := time.Now().Add(90 * time.Second)
		type opener interface {
			OpenExpiring(purpose Purpose, value string) (payload []byte, end time.Time, current bool, err error)
		}
		for name, o := range map[string]opener{"Sealer": s, "Opener": &Opener{s: s}} {
			payload, end, current, err := o.OpenExpiring(purpose, value)
			if string(payload) != "payload" || !end.Equal(want) || !current || err != nil {
				t.Errorf("%s: %q until %v, current %v (%v), want the payload until %v under the current key", name, payload, end, current, err, want)
			}
			if payload, end, current, err := o.OpenExpiring("test/other", value); payload != nil || !end.IsZero() || current || !errors.Is(err, ErrInvalid) {
				t.Errorf("%s, another purpose: %q, %v, %v (%v), want ErrInvalid alone", name, payload, end, current, err)
			}
		}
		time.Sleep(time.Until(want))
		if payload, end, current, err := s.OpenExpiring(purpose, value); payload != nil || !end.IsZero() || current || !errors.Is(err, ErrExpired) {
			t.Errorf("at its end: %q, %v, %v (%v), want ErrExpired alone", payload, end, current, err)
		}
	})
	if _, _, _, err := (*Opener)(nil).OpenExpiring(purpose, "x"); !errors.Is(err, ErrNoKey) {
		t.Errorf("a nil Opener answers %v, want ErrNoKey", err)
	}
}
