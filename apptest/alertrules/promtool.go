package alertrules

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/cplieger/go/apptest/internal/ioclass"
	"go.yaml.in/yaml/v4"
)

// promtoolFile is the part of a promtool test file the checks read: the names
// and labels of its input series, never their values, and each case's alert
// with its expected alerts' labels.
type promtoolFile struct {
	Tests []struct {
		InputSeries []struct {
			Series yaml.Node `yaml:"series"`
		} `yaml:"input_series"`
		AlertRuleTest []struct {
			Alertname string `yaml:"alertname"`
			ExpAlerts []struct {
				ExpLabels map[string]string `yaml:"exp_labels"`
			} `yaml:"exp_alerts"`
		} `yaml:"alert_rule_test"`
	} `yaml:"tests"`
}

// promtoolCases is what a promtool test file holds, over every case of it:
// each alert's expected alerts' labels, and the input series.
type promtoolCases struct {
	alerts map[string][]map[string]string
	series []inputSeries
}

// inputSeries is the name and the labels of one input series, as written.
type inputSeries struct {
	text string
	line lineNo
}

// loadPromtool reads the promtool test file at path. A missing file's error
// matches fs.ErrNotExist by errors.Is.
func loadPromtool(path string) (*promtoolCases, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", promtoolRole.name, ioclass.Of(err))
	}
	var f promtoolFile
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, decodeError(promtoolRole, err)
	}
	out := &promtoolCases{alerts: map[string][]map[string]string{}}
	for _, tc := range f.Tests {
		for i := range tc.InputSeries {
			n := &tc.InputSeries[i].Series
			out.series = append(out.series, inputSeries{text: resolve(n).Value, line: lineNo(n.Line)})
		}
		for _, a := range tc.AlertRuleTest {
			for _, e := range a.ExpAlerts {
				labels := e.ExpLabels
				if labels == nil {
					labels = map[string]string{}
				}
				out.alerts[a.Alertname] = append(out.alerts[a.Alertname], labels)
			}
		}
	}
	return out, nil
}

func isNotExist(err error) bool {
	return errors.Is(err, fs.ErrNotExist)
}
