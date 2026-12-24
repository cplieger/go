package scheduler

import "fmt"

// fault names the operation that failed. The cause keeps its own text, a
// file's full path included: whoever mounted a folder wrongly needs exactly
// that in the log.
func fault(op string, err error) error {
	return fmt.Errorf("scheduler: %s: %w", op, err)
}
