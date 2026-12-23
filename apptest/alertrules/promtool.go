package alertrules

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/cplieger/go/apptest/internal/ioclass"
	"go.yaml.in/yaml/v4"
)

// promtoolFile is the part of a promtool test file the checks read: each
// case's alert and its expected alerts' labels, never the input series.
type promtoolFile struct {
	Tests []struct {
		AlertRuleTest []struct {
			Alertname string `yaml:"alertname"`
			ExpAlerts []struct {
				ExpLabels map[string]string `yaml:"exp_labels"`
			} `yaml:"exp_alerts"`
		} `yaml:"alert_rule_test"`
	} `yaml:"tests"`
}

// promtoolName is the promtool file's role, which names it in a failure.
const promtoolName = "promql_test.yaml"

// loadPromtool returns each alert's expected alerts' labels, over every
// case of the file. A missing file's error is fs.ErrNotExist.
func loadPromtool(path string) (map[string][]map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", promtoolName, ioclass.Of(err))
	}
	var f promtoolFile
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, decodeError(promtoolName, "promtool's test file shape", err)
	}
	out := map[string][]map[string]string{}
	for _, tc := range f.Tests {
		for _, a := range tc.AlertRuleTest {
			for _, e := range a.ExpAlerts {
				labels := e.ExpLabels
				if labels == nil {
					labels = map[string]string{}
				}
				out[a.Alertname] = append(out[a.Alertname], labels)
			}
		}
	}
	return out, nil
}

func isNotExist(err error) bool {
	return errors.Is(err, fs.ErrNotExist)
}
