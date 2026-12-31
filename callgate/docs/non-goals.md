# Unsupported by design

This page lists what callgate leaves out on purpose, with the reason and what to use instead, for anyone checking whether it covers their case.

| Left out | Why | Instead |
| --- | --- | --- |
| A retry loop | A gate that retried could send a write twice, and a retry below the gate sends again into a limit the gate has not learned yet | The gate's hold is the retry policy: a client under a gate runs with [httpclient](https://github.com/cplieger/go/tree/main/httpclient)'s retry off, and the next call after the hold sends again |
| A status table | Which status means which `Kind` differs by upstream: a subtitle site answers 403 for a refused key, GitHub for a missing permission | The app's `Classify` maps its client's errors |
| A budget reserve | Deferring reads at a reserve needs the pool a request draws on before it is sent, which only the upstream's client knows | The client defers and the classifier answers `Deferred` |
| A counter shared across gates | Each gate holds its own service, and GitHub's concurrency and points limits arrive as secondary limits, which hold the connection | One gate per service, or a `Set` group for one App's gates |
| Persisted holds and cooldowns | A hold or a cooldown lasts minutes, and after a restart the upstream's next answer sets it again | Only a disabled credential is stored, through `DisableStore` |
| Metrics of its own, and a log line for each call | The app owns its series and labels | `Config.Observer` reports every call and state change. The gate logs a credential that goes off, and its own failures |
| An HTTP revalidation cache | `Cache` keeps a value for a fixed time, for upstreams with no validators | [httpcache](https://github.com/cplieger/go/tree/main/httpcache) serves `304 Not Modified` answers |
| A clock interface | Tests run under `testing/synctest`, whose fake clock drives `time.Now` and every timer | `synctest.Test` in the app's own tests |
