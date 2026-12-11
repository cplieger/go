# Alert rules

This page describes every check `alertrules.CheckPromQL` and `alertrules.CheckLogQL` make, for a developer adopting them or reading a failure. Each finding is one test error naming the alert; a file or registry the checks cannot read stops the test.

## The rule files

Both checks read a rule file of the ruler's shape: `groups`, each with a `name` and `rules`, each rule with `alert` or `record`, `expr`, and optionally `for`, `keep_firing_for`, `labels` and `annotations`. An unknown key, a rule with no `expr` or with both `alert` and `record`, a group with no name, or a file with no alerting rule stops the test. `alertrules.Load` returns the alerting rules in file order, for an app's own rule tests.

## PromQL

`CheckPromQL(t, dir, app)` reads `dir/promql.yaml` and `dir/promql_test.yaml`. It calls `app.Build` once, with a read that records each answer `app.Read` gives, and gathers the registry once. PromQL is parsed with [metricsql](https://github.com/VictoriaMetrics/metricsql). An expression metricsql accepts and Prometheus refuses still fails `promtool check rules` in CI, which stays the syntax authority.

1. **Every series a rule reads is on the page.** The page is each declaration not kept for chartdata only, a histogram under its `_bucket`, `_sum` and `_count` names, the Go and process families the registry adds, and `up`. The process families measure reads from `/proc` count as served on any OS, since they are served on Linux.
2. **Every label a selector matches is one its family declares**, or `job`, `instance`, `le` on a `_bucket` series or `quantile` on a summary. A selector that names no metric by `=`, such as `{__name__=~"..."}`, is refused, because its family cannot be known.
3. **Every grouping label** (`by`, `without`, `on`, `ignoring`, `group_left`, `group_right`) is a label of a family the rule reads, `job`, `instance`, or a label `label_replace`, `label_join` or `count_values` defines in the rule.
4. **The condition family.** The prefix comes from the registry's `<prefix>_build_info` declaration. With `Codes` set, `<prefix>_condition` must be a gauge on `code` and `id`; with `Codes` nil it must not exist. Each selector on it needs a `code` matcher that is `=` a literal or `=~` an alternation of literals (`a|b`), naming codes in `Codes`; a `!=` or `!~` code matcher, or none, is refused. An `id` matcher is allowed only beside codes that have a subject. From the selector up, the expression may pass only through `max`, `min`, `max_over_time`, `min_over_time` and `last_over_time` before it meets `== 1`, `> 0` or `!= 0` against a number, with no `bool`. Every code is served at 0 while inactive, so an unfiltered operand is present while its condition is not: on the right of `unless` it silences the alert for good, and as a result it fires on 0. `sum` and `count` are refused too, because they count active instances instead of saying one is active.
5. **Every code is decided.** Each code in `Codes` is selected by a rule, or is a `NoRule` key with a reason. A `NoRule` key must be a listed code that no rule selects.
6. **The family is the condition read, at scrape time.** `Codes.Validate` passes, the read was called during the Gather, each condition it returned passes `Codes.Check`, and `<prefix>_condition` holds exactly `Codes.Series` of that answer, every pair and every value. A read that fails or is not called during the Gather stops the test, because the check needs a good read to compare with.
7. **Every alert has a firing promtool case.** `promql_test.yaml` names each alert in an `alert_rule_test` with a non-empty `exp_alerts`. For a rule that selects condition codes outside the right of an `unless`, each such code is the `code` label of one of that alert's `exp_alerts`, and the rule must keep `code` in its result, or its alert cannot say which code fired. Only `exp_alerts` and `exp_labels` are read; `promtool test rules` runs the cases in CI.
8. **Released names.** Every alert in the file maps to `""` in `Released`. Any other key maps to an alert in the file, its successor, or to `removed:` followed by a space and a reason.

## LogQL

`CheckLogQL(t, dir, app)` reads `dir/logql.yaml` and checks each pipeline of each rule against `app.Lines`. A pipeline is one log query: a stream selector, line filters, at most one parser stage, label filters, `label_format` and `unwrap`. Every pipeline is checked on its own, on either side of a binary operator, and nothing is evaluated.

- **Parser stages.** A state rule, a `last_over_time` over an `unwrap`, names its parser's keys (`| logfmt failed`, `| json failed="failed"`), because a bare stage makes every key a label and each line its own series. A label filter after named keys is refused in every query, because Loki misreads that pipeline once the query aggregates ([grafana/loki#11334](https://github.com/grafana/loki/issues/11334)); filter the line with `|=` before the parser instead.
- **Levels.** A `level` filter is upper case, as slog renders levels.
- **Codes.** A `code` filter names codes in `Codes`.
- **Selection.** Every pipeline selects at least one line: the line passes each line filter, then, parsed by the parser stage, each label filter. `|=` and `!=` test for a substring, `|~` and `!~` for a match of Go's regular expressions, which Loki also uses. A filter with `or` alternatives passes a positive filter when one alternative matches and a negative filter when none does. In a label filter an absent label reads as `""`, and a numeric comparison drops a value that is not a number. A pipeline that selects no line means the code no longer writes the line, or the test did not run the path that writes it.
- **Fields.** Every grouping label (inside or around the range aggregation), `label_format` template input and unwrapped field comes from the stream selector, a `label_format` stage before it, or the parser stage. With named keys it must be one of them. A grouping label or template input from the parser must be a key of at least one selected line; the unwrapped field must be a key of every selected line with a value that parses as a number, so a bool, or a duration rendered as text, is refused. A label filter's own field need not be a key, since it selects.
- **Names.** `Released` as for PromQL. With `Alternative`, the alert names equal `promql.yaml`'s except the `Unpaired` keys, each mapped to the alert that covers it on the other side.

`Matches(t, path, alert, line)` reports whether a pipeline of the alert selects the line, for a quantifier `CheckLogQL` does not state.

### The LogQL the reader accepts

The stream selector; the line filters `|=`, `!=`, `|~` and `!~` with `or` alternatives; `json` and `logfmt`, bare or with named keys; label filters joined by `and`, `,` or `or`, with parentheses; `label_format` with templates or renames; `unwrap` of a field; the range aggregations with `by` or `without`; the outer aggregations; and, between metric queries, parentheses, arithmetic, comparisons with or without `bool`, and `and`, `or` and `unless`. A `label_format` template may call `lower`, `upper`, `trim`, `contains`, `hasPrefix`, `hasSuffix`, `replace` and `regexReplaceAll`. Anything else, such as `regexp`, `pattern`, `line_format` or `on` on a binary operator, fails the alert with the position the reader stopped at, so nothing passes unread.
