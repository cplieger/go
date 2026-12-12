package measure

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"unicode/utf8"
)

// labelEscaper escapes only the three characters mandated by the Prometheus text format
// for label values: backslash, double-quote, and newline.
var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// DeclarationError is the error a refused declaration carries: an invalid
// metric or label name, a reserved or repeated label name, or an empty,
// invalid or repeated state. Its message is "measure: " and Problem only.
// The refused metric name and the offending value are diagnostics no
// rendering of this error carries, because either may hold caller text: they
// live in unexported fields, so [json.Marshal], a nested slog record, %#v and
// a copy of the struct print neither. Reach them with [DeclarationError.Metric]
// and [DeclarationError.Value] after [errors.As].
type DeclarationError struct {
	cause  error
	metric *string
	value  *string
	// Problem is measure's fixed description of the refusal.
	Problem string
}

func (e *DeclarationError) Error() string { return "measure: " + e.Problem }

// Metric returns the declaring metric's name as passed, or the prefix for a
// refused registry prefix, and "" when the refusal names neither. It is
// caller-supplied text and must not be logged.
func (e *DeclarationError) Metric() string {
	if e.metric == nil {
		return ""
	}
	return *e.metric
}

// Value returns the offending name or state as passed, and "" when the
// refusal names none. It is caller-supplied text and must not be logged.
func (e *DeclarationError) Value() string {
	if e.value == nil {
		return ""
	}
	return *e.value
}

// Unwrap returns the refusal underneath this one, such as the invalid metric
// name behind a refused registry prefix, or nil.
func (e *DeclarationError) Unwrap() error { return e.cause }

// declarationError builds a [DeclarationError]. It is the single producer of
// the boxed operand fields, so no call site repeats the boxing: an empty
// metric or value is left nil, which the accessors read back as "".
func declarationError(metric, value, problem string, cause error) *DeclarationError {
	e := &DeclarationError{Problem: problem, cause: cause}
	if metric != "" {
		e.metric = &metric
	}
	if value != "" {
		e.value = &value
	}
	return e
}

// declarationProblem is the fixed problem a refused declaration carries, for
// a warning that reports one. A refusal measure did not build, which no
// constructor produces, reports no problem rather than its text.
func declarationProblem(err error) string {
	if de, ok := errors.AsType[*DeclarationError](err); ok {
		return de.Problem
	}
	return "unknown"
}

// sanitizeUTF8 returns s, or s with each run of invalid bytes replaced by
// U+FFFD and true. The text format requires valid UTF-8, so the library
// repairs and logs invalid help text, and an invalid value of a label whose
// values are not declared, rather than panicking or refusing it.
func sanitizeUTF8(s string) (string, bool) {
	if utf8.ValidString(s) {
		return s, false
	}
	return strings.ToValidUTF8(s, "\uFFFD"), true
}

// sanitizeHelp returns help sanitized to valid UTF-8 via sanitizeUTF8. Invalid
// help would make a strict parser reject the entire scrape, so it is repaired
// with U+FFFD and a warning reports the repair, naming neither the help nor
// the metric it belongs to: both are declaration text. Constructors hold no
// locks, so warning directly here is safe.
func sanitizeHelp(help string) string {
	san, changed := sanitizeUTF8(help)
	if changed {
		slog.Warn("measure: help text contained invalid UTF-8; sanitized with U+FFFD")
	}
	return san
}

// isValidMetricName checks if a metric name matches [a-zA-Z_:][a-zA-Z0-9_:]*.
func isValidMetricName(name string) bool {
	if name == "" {
		return false
	}
	for i, b := range name {
		if isLetter(b) || b == '_' || b == ':' {
			continue
		}
		if i > 0 && isDigit(b) {
			continue
		}
		return false
	}
	return true
}

// isValidLabelName checks if a label name matches [a-zA-Z_][a-zA-Z0-9_]*.
func isValidLabelName(name string) bool {
	if name == "" {
		return false
	}
	for i, b := range name {
		if isLetter(b) || b == '_' {
			continue
		}
		if i > 0 && isDigit(b) {
			continue
		}
		return false
	}
	return true
}

func isLetter(b rune) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }
func isDigit(b rune) bool  { return b >= '0' && b <= '9' }

// checkMetricName reports an invalid metric name as an error. Constructors
// capture it into the metric value (client_golang's Desc.err shape) rather
// than panicking; registration is where it surfaces.
func checkMetricName(name string) error {
	if !isValidMetricName(name) {
		return declarationError(name, name, "invalid metric name", nil)
	}
	return nil
}

// checkLabelNames returns an owned copy of labels and the first violation as
// an error: an invalid label name, a reserved "__"-prefixed name, or a
// duplicate. Each is a [DeclarationError] whose Metric names the owning
// metric, so a registration failure out of a multi-metric MustRegister block
// identifies which declaration carried the bad label. The clone is returned even on error, so
// later mutation of the caller's original slice cannot alter the metric or
// bypass set-level invariants (uniqueness, the reserved-name and arity
// guards).
func checkLabelNames(metric string, labels []string) ([]string, error) {
	owned := slices.Clone(labels)
	seen := make(map[string]struct{}, len(owned))
	for _, l := range owned {
		if !isValidLabelName(l) {
			return owned, declarationError(metric, l, "invalid label name", nil)
		}
		if strings.HasPrefix(l, "__") {
			return owned, declarationError(metric, l, `label name uses the reserved "__" prefix`, nil)
		}
		if _, ok := seen[l]; ok {
			return owned, declarationError(metric, l, "duplicate label name", nil)
		}
		seen[l] = struct{}{}
	}
	return owned, nil
}

// checkNameAndLabels runs the construction-time validation shared by the
// three labeled metric types: metric name, label names, and the maxLabels
// cap. The first violation wins; the owned label clone is returned either
// way.
func checkNameAndLabels(name string, labels []string) ([]string, error) {
	err := checkMetricName(name)
	owned, lerr := checkLabelNames(name, labels)
	if err == nil {
		err = lerr
	}
	if err == nil && len(owned) > maxLabels {
		// The cap comes from the constant, not a literal: labelKey is a
		// [maxLabels]string array, so raising the cap edits one const and this
		// message follows it.
		err = declarationError(name, "", fmt.Sprintf("metric declares more than %d labels, the most measure supports", maxLabels), nil)
	}
	return owned, err
}
