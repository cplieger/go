package main

import (
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func rels(tags ...string) []release {
	out := make([]release, len(tags))
	for i, tag := range tags {
		out[i] = release{Tag: tag, Published: now.AddDate(0, 0, -10*(i+1))}
	}
	return out
}

func TestLag(t *testing.T) {
	list := rels("v8.32.0", "v8.31.0", "v8.30.1")
	for _, tc := range []struct {
		name, pinned, ci, want string
	}{
		{"level", "v8.32.0", "v8.32.0", "gitleaks pins: secretscan v8.32.0; newest release v8.32.0 (secretscan matches it); cplieger/ci v8.32.0 (secretscan matches it)"},
		{"one behind is plain", "v8.31.0", "v8.32.0", "gitleaks pins: secretscan v8.31.0; newest release v8.32.0 (secretscan is 1 release behind, for 10 days); cplieger/ci v8.32.0 (secretscan is 1 release behind, for 10 days)"},
		{"two behind warns", "v8.30.1", "v8.31.0", "WARNING: gitleaks pins: secretscan v8.30.1; newest release v8.32.0 (secretscan is 2 releases behind, for 20 days); cplieger/ci v8.31.0 (secretscan is 1 release behind, for 20 days)"},
		{"ahead of ci", "v8.32.0", "v8.30.1", "gitleaks pins: secretscan v8.32.0; newest release v8.32.0 (secretscan matches it); cplieger/ci v8.30.1 (secretscan is 2 releases ahead)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := lag(list, tc.pinned, tc.ci, now)
			if err != nil || got != tc.want {
				t.Errorf("lag = %q, %v\nwant %q", got, err, tc.want)
			}
		})
	}
	t.Run("unknown pin", func(t *testing.T) {
		if _, err := lag(list, "v1.0.0", "v8.32.0", now); err == nil {
			t.Error("lag accepted a pin that is not a release")
		}
	})
}

func TestTitle(t *testing.T) {
	if got := title("v8.30.1", "v8.31.0", []string{"new-rule"}); !strings.HasPrefix(got, "feat(secretscan): ") {
		t.Errorf("title with a new rule %q, want feat", got)
	}
	if got := title("v8.30.1", "v8.31.0", nil); !strings.HasPrefix(got, "fix(secretscan): ") {
		t.Errorf("title with no new rule %q, want fix", got)
	}
}

func TestParseCIPin(t *testing.T) {
	const yaml = "            # renovate: datasource=github-releases depName=gitleaks/gitleaks\n            VERSION=v8.30.1\n"
	if got, err := parseCIPin([]byte(yaml)); err != nil || got != "v8.30.1" {
		t.Errorf("parseCIPin = %q, %v", got, err)
	}
	if _, err := parseCIPin([]byte("VERSION=v8.30.1\n")); err == nil {
		t.Error("parseCIPin read a VERSION with no Renovate comment")
	}
}

func TestChecksum(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	sums := []byte(strings.Repeat("cd", 32) + "  gitleaks_8.30.1_darwin_x64.tar.gz\n" + sum + "  gitleaks_8.30.1_linux_x64.tar.gz\n")
	if got, err := checksum(sums, "gitleaks_8.30.1_linux_x64.tar.gz"); err != nil || got != sum {
		t.Errorf("checksum = %q, %v", got, err)
	}
	if _, err := checksum(sums, "gitleaks_8.30.1_linux_arm64.tar.gz"); err == nil {
		t.Error("checksum found a file the listing does not name")
	}
}

func TestChangedAnswers(t *testing.T) {
	got, err := changedAnswers([]byte(`{"a":"x","b":"","c":"y"}`), []byte(`{"a":"x","b":"z","c":"","d":"w"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []answer{{"b", "", "z"}, {"c", "y", ""}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("changedAnswers = %v, want %v", got, want)
	}
}
