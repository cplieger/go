package toast

import (
	"encoding/base64"
	"testing"

	"github.com/cplieger/go/core/sealed"
)

func TestTopic(t *testing.T) {
	under := func(key byte) *Service { return &Service{cfg: Config{Sealer: sealed.New([32]byte{key})}} }
	topic := func(t *testing.T, s *Service, subject, sub string) string {
		t.Helper()
		got, err := s.topic(subject, sub)
		if err != nil {
			t.Fatalf("topic: %v", err)
		}
		return got
	}
	one := under(1)
	base := topic(t, one, "entry:12:finding:3f9a", "sub-1")
	t.Run("32 base64url characters, the same for the same subject and subscription", func(t *testing.T) {
		raw, err := base64.RawURLEncoding.DecodeString(base)
		if len(base) != 32 || err != nil || len(raw) != 24 {
			t.Errorf("Topic %q (%v)", base, err)
		}
		if again := topic(t, one, "entry:12:finding:3f9a", "sub-1"); again != base {
			t.Errorf("Topic again = %q, want %q", again, base)
		}
	})
	t.Run("one subject gives different Topics for two subscriptions", func(t *testing.T) {
		if other := topic(t, one, "entry:12:finding:3f9a", "sub-2"); other == base {
			t.Error("two subscriptions share a Topic")
		}
	})
	t.Run("one subject gives different Topics under two install keys", func(t *testing.T) {
		if other := topic(t, under(2), "entry:12:finding:3f9a", "sub-1"); other == base {
			t.Error("two install keys give one Topic")
		}
	})
	t.Run("the subject's length keeps a subject and a subscription id apart", func(t *testing.T) {
		if topic(t, one, "ab", "c") == topic(t, one, "a", "bc") {
			t.Error("the subject and subscription id run together")
		}
	})
}
