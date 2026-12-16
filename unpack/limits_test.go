package unpack

import "testing"

func TestLimitError(t *testing.T) {
	t.Parallel()
	err := error(&LimitError{Limit: MaxBytes, At: 7})
	if got := err.Error(); got != "unpack: input exceeds max_bytes" {
		t.Errorf("Error() = %q, want the field and no value", got)
	}
}
