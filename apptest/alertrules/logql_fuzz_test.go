package alertrules

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// FuzzParseLogfmt_slogRoundTrip renders a value through slog's text
// handler and requires the logfmt reader to give it back.
func FuzzParseLogfmt_slogRoundTrip(f *testing.F) {
	for _, seed := range []string{"", "plain", "two words", `a "quoted" b`, "k=v", "tab\there", "line\nbreak", "\xff", "=", `\`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, v string) {
		var buf bytes.Buffer
		slog.New(slog.NewTextHandler(&buf, nil)).Info("m", "k", v)
		got, ok := parseLogfmt(strings.TrimSuffix(buf.String(), "\n"))["k"]
		if !ok || got != v {
			t.Errorf("parseLogfmt(%q)[k] = %q, %v; want %q", buf.String(), got, ok, v)
		}
	})
}

// FuzzParseLogQL_errorsNotPanics requires the reader to refuse what it
// cannot read with an error, never a panic.
func FuzzParseLogQL_errorsNotPanics(f *testing.F) {
	for _, seed := range []string{
		"sum by (pool) (count_over_time({container=\"m\"} |= `a` or `b` | logfmt [24h])) > 0",
		"last_over_time({c=\"x\"} | logfmt a, b | label_format x=`{{ .a }}` | unwrap x [1h]) by (c) == 1",
		"(a + b) > 0", "{", "sum(", "| or", "count_over_time({a=\"b\"} | x > 1 or (y=\"\" and z=~\"q\") [1m])",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		e, err := parseLogQL(s)
		if err == nil && e == nil {
			t.Errorf("parseLogQL(%q) returned neither an expression nor an error", s)
		}
	})
}
