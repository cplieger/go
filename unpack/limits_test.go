package unpack

import (
	"errors"
	"strings"
	"testing"
)

var generous = Limits{MaxBytes: 1 << 20, MaxEntries: 100, MaxEntryBytes: 1 << 20, MaxDict: 1 << 20}

func TestLimits_Validate(t *testing.T) {
	t.Parallel()
	if err := generous.validate(); err != nil {
		t.Fatalf("validate(generous) = %v, want nil", err)
	}
	cases := map[string]func(*Limits){
		"MaxBytes":      func(l *Limits) { l.MaxBytes = 0 },
		"MaxEntries":    func(l *Limits) { l.MaxEntries = -1 },
		"MaxEntryBytes": func(l *Limits) { l.MaxEntryBytes = 0 },
		"MaxDict":       func(l *Limits) { l.MaxDict = 0 },
	}
	for field, zero := range cases {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			l := generous
			zero(&l)
			err := l.validate()
			if err == nil || !strings.Contains(err.Error(), "Limits."+field+" must be positive") {
				t.Errorf("validate = %v, want %s refused", err, field)
			}
			if _, ok := errors.AsType[*LimitError](err); ok {
				t.Errorf("validate = %T, want a plain error, not a limit hit", err)
			}
		})
	}
}

func TestLimitError(t *testing.T) {
	t.Parallel()
	err := error(&LimitError{Limit: MaxEntries, At: 7})
	if got := err.Error(); got != "unpack: input exceeds max_entries" {
		t.Errorf("Error() = %q, want the field and no value", got)
	}
}
