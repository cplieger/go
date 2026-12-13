package measure

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"time"
)

// The events measure logs, listed in docs/how-it-works.md "Log events": a log
// query or an alert may key on them, so a rename is listed in docs/migrating.md.
const (
	eventCollectorProblemFound   = "measure.collector.problem_found"
	eventCollectorProblemCleared = "measure.collector.problem_cleared"
	eventCollectorReadFailed     = "measure.collector.read_failed"
	eventCollectorReadRecovered  = "measure.collector.read_recovered"
	eventMetricRecordDropped     = "measure.metric.record_dropped"
	eventLabelValueSanitized     = "measure.label_value.sanitized"
	eventSeriesThresholdReached  = "measure.series.threshold_reached"
	eventHelpSanitized           = "measure.help.sanitized"
	eventProcessDegraded         = "measure.process.collection_degraded"
	eventProcessRecovered        = "measure.process.collection_recovered"
	eventProcessReadFailed       = "measure.process.read_failed"
	eventExpositionWriteFailed   = "measure.exposition.write_failed"
)

// errorClass is the error_type an event carries for a failed read or write.
// The error comes from outside the package (the operating system, net/http or
// a collector's own read), so neither its text nor the object is logged, only
// this fixed class: rendering a caller's error would also bypass the
// redaction an application's own [slog.LogValuer] error applies.
func errorClass(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "not_exist"
	case errors.Is(err, fs.ErrPermission):
		return "permission"
	case errors.Is(err, os.ErrDeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return "other"
}

// since is how long ago t was, as the end line of a standing state logs it.
func since(t time.Time) time.Duration { return time.Since(t).Round(time.Millisecond) }
