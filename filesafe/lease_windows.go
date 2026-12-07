package filesafe

import (
	"errors"
	"fmt"
)

func takeLease(leaseTarget, bool) (*Lease, error) {
	return nil, fmt.Errorf("%w: lease: %w", ErrModeUnsupported, errors.ErrUnsupported)
}
