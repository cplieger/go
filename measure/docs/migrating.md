# Upgrading

This page lists, newest first, what each release of measure asks you to change. A release not listed here needs no change on your side.

## Upgrading to v2.2.0-dev.1

These changes ship first in `measure/v2.2.0-dev.1`, the next dev tag above the highest stable tag, `measure/v2.1.0`.

1. Every refused declaration returns the new type `*measure.DeclarationError`, carrying the exported field `Problem` and the accessors `Metric()` and `Value()`. That is every refusal `docs/declarations.md` lists plus an invalid metric or label name, a reserved prefix, a duplicate label, an empty, invalid or duplicate state, an invalid registry prefix, a bad histogram bucket bound, the reserved `le` label, more than 8 labels, a family-name collision, a desc declared twice or owned elsewhere, and `GatherOf` on an unregistered declaration. Its message is `measure: <problem>` and names neither the metric nor the value, and neither does any default rendering of the error, because both operands sit in unexported fields. Reach them with `errors.As` and then the accessors. `MustRegister` panics with the same value. Update a test that matches the old message text.
2. The label-sanitisation warning carries `label_index`, the repaired value's position in the declared label list, in place of `metric` and `value`, which held the metric's name and the repaired value. No warning carries a metric name, a label name or a help string: all three are declaration text.
3. The help-sanitisation warning carries no attribute.
4. The `Emitter.Keep` warning carries `cause`, the cause's class, in place of `error`, which held the cause itself. The class is `deadline`, `canceled`, `other` or `none`, and the cause's text is never logged.
5. The dropped-record warning carries `problem`, the refusal's fixed text, in place of `metric` and `error`.
6. The cardinality warning carries `series` alone.
7. A collector problem is logged with `family_index`, the family's position in the collector's declaration order, in place of `family`. A problem no declared family owns, a sample emitted for a desc the collector does not declare, carries no position. The error `Gather` and `GatherOf` return reports a family the same way: `measure: collector family 2: 3 sample(s) dropped for <problem>`, by position in the descs you passed to `NewCollector` and no longer by registered name, with `an undeclared family` in place of a position for a problem no declared family owns. Update a test that matches a quoted family name.
8. No warning truncates a value any more: the 256-byte cap on a repaired label value or help string in a warning is gone, because no warning carries either. measure still requires nothing outside the standard library.
