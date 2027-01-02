# Alert rules

This page describes every check `alertrules.CheckPromQL` and `alertrules.CheckLogQL` make, and running a LogQL rule on Loki, for a developer adopting them or reading a failure. Each finding is one test error. A rule file, registry or condition read the checks cannot use stops the test; a missing `promql_test.yaml` is a finding. [Alert rule failures](alert-rule-failures.md) describes what a failure names and what it never shows.

## The rule files

Both checks read a rule file of the ruler's shape: `groups`, each with a `name` and `rules`, each rule with `alert` or `record`, `expr`, and optionally `for`, `keep_firing_for`, `labels` and `annotations`. An unknown key, a rule with no `expr` or with both `alert` and `record`, a group with no name, or a file with no alerting rule stops the test. `alertrules.Load` returns the alerting rules in file order, for an app's own rule tests.

## PromQL

`CheckPromQL(t, dir, app)` reads `dir/promql.yaml` and `dir/promql_test.yaml`. It calls `app.Build` once, with a read that records each answer `app.Read` gives, and gathers the registry once. PromQL is parsed with [metricsql](https://github.com/VictoriaMetrics/metricsql). An expression metricsql accepts and Prometheus refuses still fails `promtool check rules` in CI, which stays the syntax authority.

1. **Every series a rule reads is on the page.** The page is each declaration not kept for chartdata only, a histogram under its `_bucket`, `_sum` and `_count` names, the Go and process families the registry adds, and `up`. The process families measure reads from `/proc` count as served on any OS, since they are served on Linux.
2. **Every label a selector matches is one its family declares**, or `job`, `instance`, `le` on a `_bucket` series or `quantile` on a summary. A selector that names no metric by `=`, such as `{__name__=~"..."}`, is refused, because its family cannot be known.
   - **A label with declared values names only those values.** A family declares a label's list with measure's `WithValues`. The check reads that declaration, so it holds even for a family the Gather served no series of. Every matcher in every `or` group is checked. `job` and `instance` are skipped, because the scrape sets them and renames the app's own to `exported_job` and `exported_instance`. The condition family has its own check, the fourth below.
     - `=` and `!=` must name a declared value, so `result!="skiped"` is refused.
     - `=~` and `!~` must be a plain list of literals, such as `result=~"ok|failed"`, and each literal must be declared. An empty alternative names the value `""`.
     - In one of its `or` groups, the matchers on each declared label must together admit a declared value. So `result="ok",result="failed"`, and a `!~` of every declared value, are refused as matching no value the family declares.
     - A plain list is decided by Go's `regexp/syntax` parse of the pattern, made as Prometheus makes it. The parse may hold only literals, character classes, empty matches, concatenations and alternations. In a concatenation only the last part may be other than a literal, as the parser factors a list. The strings the pattern matches may together hold no more bytes than the pattern, since a list writes each in full. So a long prefix factored out of its alternatives can be refused, and the finding writes out the declared values the pattern matches.
     - A class must match at least one character. Case folding is refused, apart from the one-letter fold the parser writes for a list such as `B|b`.
     - So `fail.*`, `(ok|failed)`, `(?i)ok`, `o{1}k`, `^ok` and `[of][ka]` are refused. The finding names the declared values the pattern matches, as the list to write, for example `result=~"failed|fatal"`. A pattern Prometheus cannot parse matches none of them. A form the parse reads as a list, such as `(?:ok|failed)`, counts as that list.
   - **Every selector matches a series the page served**, on its labels without declared values, outside the condition family. In one of its `or` groups that admits a declared value, those matchers must all match one served series, with Prometheus semantics. A pattern matches the whole value, `.` matches a newline, and a label a series lacks reads as `""`. A pattern is matched whole, never split, so `code=~"500|429"` passes when only 500 was served. `job` and `instance` are skipped, because the scrape adds them.
     - An `le` or `quantile` value is matched as Prometheus 3 stores it, which rewrites a whole number on ingestion ([migration guide](https://prometheus.io/docs/prometheus/latest/migration/)). A bound of 1 is `le="1.0"`, so `le="1"` is refused, and a bound of a million is `le="1e+06"`.
     - A family the Gather served no series of is not checked here. Examples are an unseeded HTTP request counter and a family served only while data is fresh. Declare a fixed list with `WithValues`, or seed a bounded label set at 0, to have its values checked.
     - A `!=` or `!~` on a label without declared values passes while another served value remains, so a renamed value is not caught.
   - **A rule that reads no series is refused**, such as `vector(1) > 0`. `absent(up{job="app"})` reads `up` and passes.
3. **Every label a rule works with is there, at the place where it is read.** A label comes from a family, from the scrape (`job`, `instance`), or from `label_replace`, `label_join`, `count_values` or a `=` matcher inside `absent`. Aggregations and matches drop labels on the way up, by the rules of PromQL.
   - **`by` and `without`** name labels that the operand has.
   - **`on`** names labels that both sides have. Take `app_down unless on (job, instance, id) app_muted`, where `app_muted` alone declares an `id`. So the two never match, and the alert is never held back. Where that `id` is always empty, the match works without it, so leave it out. For `or` one side with the label is enough. `ignoring` names labels that at least one side has. `group_left` and `group_right` take labels that the other side has.
   - **`$labels.name` and `index $labels "name"`** in an annotation or a label of the rule name labels that the result has. Otherwise the alert comes with an empty place in its text. A label that the text asks for first is left alone, as in `{{ with $labels.cluster }} in {{ . }}{{ end }}`, since some scrapes add labels of their own. `.Labels.name` is not looked at.
   - **`label_replace` and `label_join`** read labels that are there. A `label_replace` that takes no group such as `$1` into its text is left alone, since that is the way to fill an empty label.
4. **The condition family.** The prefix comes from the registry's `<prefix>_build_info` declaration. With `Codes` set, `<prefix>_condition` must be a gauge on `code` and `id`; with `Codes` nil it must not exist. Each selector on it needs a `code` matcher that is `=` a literal or `=~` an alternation of literals (`a|b`), naming codes in `Codes`; a `!=` or `!~` code matcher, or none, is refused. An `id` matcher is allowed only beside codes that have a subject. From the selector up, the expression may pass only through `max`, `min`, `max_over_time`, `min_over_time` and `last_over_time` before it meets `== 1`, `> 0` or `!= 0` against a number, with no `bool`. Every code is served at 0 while inactive, so an unfiltered operand is present while its condition is not: on the right of `unless` it silences the alert for good, and as a result it fires on 0. `sum` and `count` are refused too, because they count active instances instead of saying one is active.
5. **Every code is decided.** Each code in `Codes` is selected by a rule, or is a `NoRule` key with a reason. A `NoRule` key must be a listed code that no rule selects.
6. **The family is the condition read, at scrape time.** `Codes.Validate` passes, the read was called during the Gather, each condition it returned passes `Codes.Check`, and `<prefix>_condition` holds exactly `Codes.Series` of that answer, every pair and every value. The answer is the one of the call that finished last during the Gather. A read that fails, is not called, or has no call finish during the Gather stops the test, because the check needs a good read to compare with.
7. **Every alert has a firing promtool case.** `promql_test.yaml` names each alert in an `alert_rule_test` with a non-empty `exp_alerts`. For a rule that selects condition codes outside the right of an `unless`, each such code is the `code` label of one of that alert's `exp_alerts`, and the rule must keep `code` in its result, or its alert cannot say which code fired. `promtool test rules` runs the cases in CI.
   - **An input series has the labels of its family.** One that lacks a declared label and has another in its place is refused, because a test whose series still has the old name of a label passes in `promtool` while the rule is broken. A label more alone is fine, since a scrape can add labels of its own, and so is a label less, which reads as `""`. Where a series needs both, write the declared label as empty, such as `zone=""`. The `id` of the condition family may be left out, since a code without a subject has none. A series of a family the page does not serve is left alone. Of the file only the names and labels of the input series, `exp_alerts` and `exp_labels` are read.
8. **The app's ERROR lines ring.** When the page serves `<prefix>_errors_logged_total`, the counter of measure's `NewErrorsLogged`, one rule has the expression that `alertrules.ErrorsLogged(prefix, quiet...)` returns. So a line at ERROR rings without a rule of its own, whoever writes it. A line that should not is a key of `QuietErrors` with its reason, and stands in the rule by its name. Print the expression once with `fmt.Println(alertrules.ErrorsLogged("myapp"))` and copy it into the file. Give the rule no `for`, or 5 minutes at most, since one line keeps the expression true for 15. One case is left: an app that logs a line and ends before the next scrape takes the count with it. An app that does so again and again is a container that restarts again and again. That looks the same for every app, so yours ships no rule for it: point to `ContainerRestarting` in the [guide on monitoring](https://github.com/cplieger/docs/blob/main/docs/monitoring.md#container-rules).
9. **Released names.** Every alert in the file maps to `""` in `Released`. Any other key maps to an alert in the file, its successor, or to `removed:` followed by a space and a reason.

An app that cannot hand over its registry, such as one whose shared server keeps it to itself, calls `CheckCodes(t, dir, family, codes, noRule)`. It makes what the checks 4 and 5 ask of the rules: every code has a rule or a reason, no rule names a code that is gone, and each alert keeps the `code` that says which one fired. `family` is the full name, such as `myapp_condition`. It reads the alerts that name the family themselves, and not one over a series that a recording rule makes of it. Whether the page serves the family, and whether each alert has a case that fires, stays open then.

## LogQL

`CheckLogQL(t, dir, app)` reads `dir/logql.yaml` and checks each pipeline of each rule against `app.Lines`. A pipeline is one log query: a stream selector, line filters, at most one parser stage, label filters, `label_format` and `unwrap`. Every pipeline is checked on its own, on either side of a binary operator, and nothing is evaluated.

- **Parser stages.** A state rule, a `last_over_time` over an `unwrap`, names its parser's keys (`| logfmt failed`, `| json failed="failed"`) or groups `by` on the range aggregation (`last_over_time(... | logfmt | unwrap x [10m]) by (pool)`), because otherwise a bare stage makes every key a label and each line its own series. Grouping only on an outer aggregation, or `without` on the range, does not cut those labels and is refused. A label filter after named keys is refused in every query, because Loki misreads that pipeline once the query aggregates ([grafana/loki#11334](https://github.com/grafana/loki/issues/11334)); filter the line with `|=` before the parser instead.
- **A list of keys that holds all the query reads.** `| logfmt code, id, standing | unwrap standing [15m]) by (code, id)` gives nothing on Loki 3.7.11, and a count with such a list gives empty labels. Loki sets each named label to `""` first and counts it as read, so it stops at the first key that a line has. This is refused for two keys or more. Write `| logfmt` without names, and Loki still reads only what the query names. `json` with names is fine.
- **Levels.** A `level` filter is upper case, as slog renders levels.
- **Codes.** A `code` filter names codes in `Codes`.
- **Selection.** Every pipeline selects at least one line: the line passes each line filter, then, parsed by the parser stage, each label filter. `|=` and `!=` test for a substring, `|~` and `!~` for a match of Go's regular expressions, which Loki also uses. A filter with `or` alternatives passes a positive filter when one alternative matches and a negative filter when none does. In a label filter, a string comparison reads an absent label as `""`. A numeric comparison drops a line without the label and, as Loki does, keeps a line whose value is not a number and sets `__error__`, so a later `| __error__=""` drops it. A pipeline that selects no line means the code no longer writes the line, or the test did not run the path that writes it.
- **Fields.** Every grouping label (inside or around the range aggregation), `label_format` template input and unwrapped field comes from the stream selector, a `label_format` stage before it, or the parser stage. With named keys a parser label must be one of them. A grouping label or template input from the parser or a `label_format` stage must be a key of at least one selected line, a template input or rename source as its stage begins; the unwrapped field must be a key of every selected line with a value that parses as a number, so a bool, or a duration rendered as text, is refused. A label filter's own field need not be a key, since it selects.
- **Texts.** `$labels.name` and `index $labels "name"` in an annotation or a label of the rule name labels that the aggregations of the query keep. Without an aggregation each key of a line can be a label of the result, so nothing is checked here.
- **Names.** `Released` as for PromQL. With `Alternative`, the alert names equal `promql.yaml`'s except the `Unpaired` keys, each mapped to the alert that covers it on the other side.

`Matches(t, path, alert, line)` reports whether a pipeline of the alert selects the line, for a quantifier `CheckLogQL` does not state.

### The LogQL the reader accepts

The stream selector; the line filters `|=`, `!=`, `|~` and `!~` with `or` alternatives; `json` and `logfmt`, bare or with named keys; label filters joined by `and`, `,` or `or`, with parentheses; `label_format` with templates or renames; `unwrap` of a field; the range aggregations with `by` or `without`; the outer aggregations; and, between metric queries, parentheses, arithmetic, comparisons with or without `bool`, and `and`, `or` and `unless`. A `label_format` template may call `lower`, `upper`, `trim`, `contains`, `hasPrefix`, `hasSuffix`, `replace` and `regexReplaceAll`. Anything else, such as `regexp`, `pattern`, `line_format` or `on` on a binary operator, fails the alert with the position the reader stopped at, so nothing passes unread.

## Running a LogQL rule on Loki

`CheckLogQL` checks that a pipeline selects the lines the app writes, and evaluates nothing. To test what a rule's expression gives over time, run it on a real Loki. `Loki{URL: ...}.Push(t, streams...)` sends timed lines to a tenant of their own and returns a `Tenant`. `Tenant.Query(t, expr, at)` returns the instant vector the expression gives at `at`, in Loki's order, as one evaluation of Loki's ruler.

### The Loki to run

Start the Loki version production runs with `alertrules/testdata/loki/config.yaml`, and give the test its URL, usually through an environment variable and a build tag that keeps the test out of plain `go test`. The URL must reach Loki itself, with the `X-Scope-OrgID` header intact, not a gateway that maps tenants.

The config differs from a long-running Loki in four settings, so that a test can push old entries and read them back:

- `auth_enabled: true` gives each `Push` a tenant of its own. `Push` checks that a query with no tenant gets Loki's 401, which catches a Loki in single-tenant mode.
- `reject_old_samples: false` lets an entry be older than a week.
- `query_ingesters_within: 0` lets a query read the ingester whatever time it asks for.
- `ingester.max_chunk_age: 8760h` keeps a long stream readable. At the default of 2h, Loki 3.7.11 read back both entries of a stream spanning 2h00m50s, but only the newer one of a stream spanning 2h59m50s. At 8760h, streams spanning 3h, 25h and 40 days read back whole. `Push` refuses entries spanning more than a year, and its read-back count catches an entry a query does not see.

Loki still refuses an entry more than 10 minutes after its own clock (`creation_grace_period`), and its usual line and rate limits apply.

### What Push checks

Before it sends anything, `Push` refuses what Loki would refuse or change:

- a stream with no label or no entry;
- a label name a selector cannot name: a letter or underscore, then letters, digits and underscores;
- an empty label value, which Loki stores as no label;
- text that is not valid UTF-8, or a time before 1970 or past 2262;
- two entries of one stream with the same time and line, which Loki keeps once;
- streams of which some set `service_name` and some do not, since Loki may add it and make them one stream;
- entries spanning more than a year.

Streams with the same labels are one stream, and each stream's entries are sent in time order, in one push. The caller's streams are left as they are.

After the push, `Push` counts each stream's entries over one window that holds every entry, at the newest entry's time. It fails unless the count equals the entries pushed to the streams that stream's labels select. A test that queries an older time also needs that time inside `query_ingesters_within`. A `Push` with no stream makes the 401 check alone and returns an empty tenant.

### What the caller owns

- `Query` is one evaluation at `at`. A rule's `for`, `keep_firing_for`, labels and annotations belong to the ruler: step `at` through the times that matter, such as before and after a `for`.
- Loki adds `service_name` to a stream that has none, from a label such as `container`, or as `unknown_service`, as production does. It shows in a sample's labels unless the expression groups it away.
- Give entries distinct times where their order matters, as in a state rule's last line.
- An `Entry` is a line and a time, with no structured metadata.
- `Query` takes a metric query, as a rule does. A log query fails. So does a query that leaves a pipeline error unfiltered, as the rule's evaluation fails in Loki.

### Failures

A failure about one stream or entry names it by its position in `Push`'s arguments. A failure never quotes a label, a line, the URL or Loki's text, because Loki's refusals quote the tenant's labels and lines.

- A parse error shows at most its line and column, since the rest of Loki's message can quote any word of the query.
- A pipeline error names its kind, such as `LabelFilterErr`, and only one of Loki's own kinds, since a line can set `__error__` to any text.
- A failed request names its class, such as a timeout, or an answer that broke off.

Requests go straight to the URL, past any proxy the environment names, and a redirect fails the request. The URL takes a path prefix and no user, query or fragment. Each request has a minute, a whole `Push` has two, and an answer over 16 MiB fails the test.
