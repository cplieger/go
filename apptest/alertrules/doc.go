// Package alertrules checks an app's shipped alert rules from its own
// tests. [CheckPromQL] holds alerts/promql.yaml and its promtool file to
// the app's registry, its condition codes and its condition read;
// [CheckLogQL] holds alerts/logql.yaml to the log lines the app's handler
// renders. [Load] and [Matches] give an app's own rule tests the same
// rule-file reader and line selection, and [Loki.Push] and [Tenant.Query]
// run a LogQL expression on a Loki the test starts, over lines it pushes.
package alertrules
