# apptest

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/apptest.svg)](https://pkg.go.dev/github.com/cplieger/go/apptest) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=apptest%2Fgo.mod)](https://github.com/cplieger/go/blob/main/apptest/go.mod)

apptest checks your Go app or library from its own tests: that its packages import only what your import rules allow, that the alert rules it ships still read the metrics, condition codes and log lines the app writes, and that the upstream answers your client's tests replay hold no credential.

Only test code imports it, so none of its dependencies reach your binary. It is licensed under Apache-2.0.

## Why use it

apptest is built for Go apps that ship Prometheus and Loki alert rules or keep package boundaries that the compiler does not hold, and for Go clients that test against answers recorded from their upstream.

- `importrules` reads `go list -deps` for each build you name and parses the imports of every source file whatever its build tags, so a file for another OS or behind a tag cannot hide an import. A rule whose package was renamed fails instead of passing forever.
- `alertrules.CheckPromQL` builds your registry as your app does and checks every series, label and grouping label a rule reads against what the page serves. A value on a label your code declares with `WithValues` is checked against that list. Each other selector must match a series your test served. Both checks skip `job` and `instance`, which the scrape sets, and the condition family has its own. It holds condition rules to your `health.Codes` list and checks that the condition family serves your condition read at scrape time.
- `alertrules.CheckLogQL` runs each LogQL pipeline over the log lines your own handler renders, so a renamed message, field or level fails the test that wrote the line.
- `fixtures` gives recorded upstream answers one file format whose body is any bytes, with the response headers and the source and date each answer was read. Its replay server writes each answer's status, headers and body exactly, and `fixtures.Check` refuses a committed answer holding a credential name or shape your policy lists.
- Each finding is one test error naming the rule, and every finding is reported, not only the first.

## Install

```sh
go get github.com/cplieger/go/apptest@latest
```

## Usage

### Import rules

A pattern starting `./` is a path in your module, `.` is its root package and anything else is an import path. A pattern ending `/...` matches that path and everything beneath it.

```go
func TestImportRules(t *testing.T) {
	pureCore := []string{"./internal/align", "./internal/match"}
	importrules.Check(t, []importrules.Rule{
		importrules.OnlyFrom("./internal/healthmark", ".").Because("only the root starts and stops the health owner"),
		importrules.OnlyImports("./internal/store", "github.com/cplieger/bolttable/...", "github.com/cplieger/go/slogx"),
		importrules.OnlyFrom("go.etcd.io/bbolt/...", "github.com/cplieger/bolttable/...").InDependencies(),
		importrules.NeverReach("./internal/store", pureCore...).Production(),
		importrules.NeverReach("github.com/cplieger/go/scheduler", "./..."),
	}, importrules.WithTags("noui"), importrules.WithGOOS("darwin"))
}
```

A violation reads like this:

```text
internal/server imports internal/healthmark (OnlyFrom .: only the root starts and stops the health owner)
internal/store imports golang.org/x/sync/errgroup (OnlyImports)
internal/align reaches internal/store through internal/view (NeverReach, production)
```

### PromQL rules

`CheckPromQL` reads `promql.yaml` and `promql_test.yaml` in the directory you give it. `Build` returns the registry your composition root builds, with the condition read it receives wired into your condition collector.

```go
func TestAlertRules(t *testing.T) {
	alertrules.CheckPromQL(t, "../../alerts", alertrules.PromQL{
		Build: func(t testing.TB, read alertrules.ConditionRead) *measure.Registry {
			return obs.New(obs.Options{Conditions: read}).Registry()
		},
		Codes:    status.Codes,
		Read:     conditionsOver(t, fixtureStore(t)),
		Released: map[string]string{"AppDown": "", "AppStoreFull": "", "AppDiskFull": "removed: the store sizes itself"},
		NoRule:   map[string]string{"token_missing": "the setup state before a token is entered"},
	})
}
```

An app with no condition codes leaves `Codes`, `Read` and `NoRule` unset, and its `Build` receives a nil read.

### LogQL rules

`CheckLogQL` reads `logql.yaml`. Give it the lines your tests wrote, rendered by the handler your app uses.

```go
func TestLogQLRules(t *testing.T) {
	var buf bytes.Buffer
	h, _ := slogx.NewHandler(slogx.Options{Output: &buf})
	runCycle(t, slog.New(h)) // the paths whose lines the rules read
	alertrules.CheckLogQL(t, "alerts", alertrules.LogQL{
		Lines:    strings.Split(strings.TrimSpace(buf.String()), "\n"),
		Released: map[string]string{"AppScanStalled": "", "AppScanFailed": ""},
	})
}
```

For a quantifier `CheckLogQL` does not state, such as "every exit line matches", use `alertrules.Matches` in your own test, and read a rule file with `alertrules.Load`.

### Recorded answers

`Load` reads one answer file, `NewReplay` serves answers by route and `Check` holds every committed answer to your upstream's policy.

```go
func TestSystemInfo(t *testing.T) {
	p := fixtures.NewReplay(t, map[string]fixtures.Answer{
		"GET /System/Info": fixtures.Load(t, os.DirFS("testdata/answers"), "system-info.json"),
	})
	client := example.New(p.Server(t).URL, masked.NewSecret("test-key"))
	// call the client, then read p.Requests()
}

func TestRecordedAnswers(t *testing.T) {
	fixtures.Check(t, os.DirFS("testdata/answers"), fixtures.Policy{
		Markers: []string{"x-example-token", "api_key"},
		Fields:  map[string]*regexp.Regexp{"ServerName": regexp.MustCompile(`^server-test$`)},
		Headers: []string{"Content-Type", "Server"},
	})
}
```

A finding reads like this:

```text
fixtures: system-info.json: body byte 812: field ServerName is not its placeholder
fixtures: session.json: request: marker api_key
```

## API

- `importrules.Check` runs `OnlyFrom`, `NotFrom`, `OnlyImports` and `NeverReach` rules, each refined by `Production`, `InDependencies` and `Because`, over the builds `WithTags` and `WithGOOS` add to the default Linux build.
- `alertrules.CheckPromQL` checks a PromQL rule file and its promtool cases against a `PromQL` value.
- `alertrules.CheckLogQL` checks a LogQL rule file against a `LogQL` value.
- `alertrules.Matches` reports whether an alert's pipeline selects a line, and `alertrules.Load` returns a rule file's alerting rules.
- `fixtures.Answer` is one recorded answer; `fixtures.Decode`, `fixtures.Encode` and `fixtures.Load` read and write its file form.
- `fixtures.NewReplay` and `fixtures.ReplayAll` return a `Replay`, an `http.Handler` whose `Server`, `Requests` and `Misses` serve answers and keep each `Request`.
- `fixtures.Check` and `fixtures.Scan` hold every answer under a root to a `Policy` of markers, `Shape` values, fields and allowed headers, reporting each `Finding`.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/apptest).

## Unsupported by design

apptest checks imports, not calls or syntax trees, it does not evaluate alert rules, and it does not record or scrub upstream answers: `promtool test rules` runs the PromQL cases in CI, and LogQL has no offline rule runner. The [non-goals](docs/non-goals.md) page lists what it leaves out and why.

## Documentation

- [Import rules](docs/import-rules.md) describes each rule, the builds `Check` lists and what it reports.
- [Alert rules](docs/alert-rules.md) describes every check `CheckPromQL` and `CheckLogQL` make, and the LogQL the reader accepts.
- [Recorded answers](docs/fixtures.md) describes the answer file format, the replay server and every rule a `Policy` holds an answer to.
- [Non-goals](docs/non-goals.md) lists what apptest leaves out on purpose.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
