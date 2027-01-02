# Alert rule failures

This page describes what an `alertrules` failure names and what it never shows, for a developer reading one. A failure holds fixed text, numbers, positions and the names the registry gives. It never quotes a rule file, a path, a label value a series was served with, or an error the app's code returns. So it never shows an alert name, a selector, a matcher's value or an id, apart from the LogQL findings named below.

## Files, groups and rules

- A file is named by its role, such as `promql.yaml`, `logql.yaml` or `promql_test.yaml`. `Load` and `Matches` call theirs "the rule file". No failure names a path.
- A rule is named as `rule 3 (line 42) of promql.yaml`. The number counts the file's rules in file order, recording rules included. An empty entry is skipped, as the ruler skips it.
- The line is where the rule's entry starts. A rule that an alias brings in, itself or with its group, is named by the alias's line. A group is named the same way, as `group 2 (line 9) of promql.yaml`. Under a mapping with a merge key (`<<`), a group or rule is named by its number alone.
- A file the decoder cannot read as YAML "is not YAML". A rule file that reads as YAML but holds an unknown key, a repeated key or a value of the wrong type "does not fit" the ruler's file shape. `promql_test.yaml` is decoded only for the fields the check reads, so another key is not a failure there.
- Either gives the line and column where the decoder stopped, or the class alone when the decoder gives no position. A byte that is not of the file's encoding is named by its offset, counting from 0 at the file's first byte, as in `promql.yaml is not YAML at byte 29`.
- A read error gives only its class, such as `file does not exist`.

## PromQL findings

A `CheckPromQL` finding counts what it is about. It names:

- a selector by its number in the expression, in the order written
- a matcher by its number in its selector, in the order written across `or` groups, the metric name aside
- a code by its index in `Codes`, such as `PromQL.Codes[2]`, the first index where a code repeats
- a `NoRule`, `QuietErrors` or `Released` key by its number in name order, among all the keys
- a series by its number in `Codes.Series` of the read
- a served sample by its number in its family, which Gather orders by label values
- a condition by its number in the read's answer
- an input series of `promql_test.yaml` by its line
- a failing read by the number of its call during the Gather, counted as calls start

A served value that differs is given as the value `Codes.Series` expects, never as the value served. Several undeclared values in one matcher are one finding with their count. So are several unlisted codes in one matcher, and several labels of one rule that are not there, counted apart for the grouping, the match of two sides, `label_replace` with `label_join`, and the texts. Such a finding gives the rule and the kind of place, never the label. A code matcher that is a pattern is one finding.

A finding does show the family, label and declared value names the registry gives. A finding about a family cannot be acted on without them, and the app serves them on its page. A pattern's finding writes the declared values it matches as the list to write. The lower-cased name of a function, aggregation or operator a selector reaches is shown too. metricsql refuses any name outside its own set.

metricsql's parse error, health's `Validate` and `Check` errors and the read's error are not shown. Call them in a test of your own to read them. A Gather that drops samples is one finding, and the check goes on.

## LogQL findings

`CheckLogQL` names a rule, a file and a `Released` key as above. Its pipeline findings name the alert and the pipeline's position. A finding about a text names the alert and the label that the text reads. With `Alternative` or `Unpaired` set, the pairing findings name the alerts they compare and the `Unpaired` values. `Matches` names a rule by its position. A LogQL parse failure gives the offset and the token the reader stopped at.
