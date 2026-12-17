# Non-goals

This page lists what apptest leaves out on purpose and why, for a developer deciding whether it fits or planning a change. These are design decisions, so open an issue to argue for one before sending a pull request.

| Left out | Reason |
| --- | --- |
| Call rules ("only the store calls `Update`") | A call a package must not make is held by a type the package cannot reach: keep the handle unexported in its owning package, or hand a holder a read-only type. Checking calls would need type-checking against export data to hold what a package or type boundary already holds |
| Rules over syntax trees (a raw `http.Client`, a forbidden word) | Each such scan is specific to one app's boundary and stays in that app's tests |
| A register of owners or single writers | Who owns which table is documentation in the app's repository, and the compiler holds a private handle |
| File-grain import rules | Go imports by package, so a rule names packages. Code that only one file may call belongs in a package of its own |
| Evaluating alert rules in process | `promtool test rules` runs PromQL cases in CI. A LogQL evaluator would have to match Loki's own, which comes only with the whole Loki module, so `Loki.Push` and `Tenant.Query` run the expression on a Loki the test starts |
| Starting Loki, or modelling the ruler | The test or its CI starts the Loki version production runs and passes its URL. `Query` is one evaluation, and a rule's `for`, labels and annotations stay with the caller, who steps the evaluation time |
| A LogQL parser beyond the subset the rule files use | Loki's parser comes only with the whole Loki module. An expression outside the subset fails the check, so nothing passes unread |
| A binary runner that starts the app | apptest checks rule files and imports from the app's own tests; starting the built binary belongs to an outside-in test harness |
| Recording live answers and scrubbing them | What a recorder scrubs and writes in its place belongs to one upstream. The client that records owns that pipeline and writes `fixtures.Answer` files |
| Fakes of an upstream's routing (path templates, GraphQL operations) | Each fake follows its own upstream and stays with its client, serving `fixtures.Answer` values |
| Looking inside compressed or archived bodies | A recorder scrubs a body before it compresses it. Unpacking every archive format would make the check depend on each one |
