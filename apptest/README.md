# apptest

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/apptest.svg)](https://pkg.go.dev/github.com/cplieger/go/apptest) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=apptest%2Fgo.mod)](https://github.com/cplieger/go/blob/main/apptest/go.mod)

apptest checks your Go app or library from its own tests. It holds package imports to your rules, checks shipped alert rules against the metrics and logs the app writes, and runs a LogQL rule on a Loki your test starts. For a client of an upstream service, it replays recorded answers and checks them for credentials.

Only test code imports it, so none of its dependencies reach your binary. It is licensed under Apache-2.0.

## Why use it

It is built for Go apps that ship Prometheus and Loki alert rules or guard package boundaries, and for Go clients tested against recorded upstream answers.

- `importrules` parses every source file's imports whatever its build tags, so a file for another OS cannot hide a direct import. An importer pattern that matches nothing fails.
- `alertrules.CheckPromQL` builds your registry as your app does and checks the series, labels and declared label values a rule reads, `job` and `instance` aside, condition codes included.
- `alertrules.CheckLogQL` runs each LogQL pipeline over the log lines your handler renders, so a renamed message, field or level fails the test.
- `alertrules.Loki` pushes timed lines to a Loki tenant of their own and returns what a rule's expression gives at a given time, so a state rule is tested on Loki's own evaluation.
- `fixtures` keeps each recorded answer in one file with its headers, source and date, whatever its body bytes. It replays each answer's recorded status, headers and body through Go's HTTP server, which controls the framing and connection headers, and refuses a committed credential your policy describes.
- The import and alert rule checks report each finding as one test error naming the rule, every finding and not only the first. `Push` and `Query` stop the test at their first failure.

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
		importrules.OnlyImports("./internal/store", "github.com/cplieger/bolttable/...", "github.com/cplieger/go/core/slogx"),
		importrules.OnlyFrom("go.etcd.io/bbolt/...", "github.com/cplieger/bolttable/...").InDependencies(),
		importrules.NeverReach("./internal/store", pureCore...).Production(),
		importrules.NeverReach("github.com/cplieger/go/scheduler", "./..."),
	}, importrules.WithTags("noui"), importrules.WithGOOS("darwin"))
}
```

A violation reads like this:

```text
importrules: internal/server imports internal/healthmark (rules[0] OnlyFrom: only the root starts and stops the health owner)
importrules: internal/store imports a package outside the module (rules[1] OnlyImports)
importrules: internal/align reaches internal/store through internal/view (rules[3] NeverReach, production)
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
	h, _, _ := slogx.NewHandler(slogx.Options{Output: &buf})
	runCycle(t, slog.New(h)) // the paths whose lines the rules read
	alertrules.CheckLogQL(t, "alerts", alertrules.LogQL{
		Lines:    strings.Split(strings.TrimSpace(buf.String()), "\n"),
		Released: map[string]string{"AppScanStalled": "", "AppScanFailed": ""},
	})
}
```

For a quantifier `CheckLogQL` does not state, such as "every exit line matches", use `alertrules.Matches` in your own test, and read a rule file with `alertrules.Load`.

### LogQL rules on Loki

Start the Loki version production runs with the settings in [alert rules](docs/alert-rules.md#running-a-logql-rule-on-loki). Push the lines a scenario writes, and query the rule's expression at the times that matter.

```go
//go:build integration

func TestOnBatteryRule(t *testing.T) {
	var expr string
	n := 0
	for _, r := range alertrules.Load(t, "alerts/logql.yaml") {
		if r.Group == "nut-upsd-state" && r.Alert == "NutUpsdOnBattery" {
			expr, n = r.Expr, n+1
		}
	}
	if n != 1 {
		t.Fatalf("%d NutUpsdOnBattery alerts, want one", n)
	}
	now := time.Now().Truncate(time.Second)
	loki := alertrules.Loki{URL: os.Getenv("APPTEST_LOKI_URL")}
	tn := loki.Push(t, alertrules.Stream{
		Labels: map[string]string{"container": "nut-upsd"},
		Entries: []alertrules.Entry{
			{Time: now.Add(-2 * time.Minute), Line: `level=info msg="UPS event" event=ONBATT ups=ups@localhost`},
			{Time: now.Add(-30 * time.Second), Line: `level=info msg="UPS event" event=ONLINE ups=ups@localhost`},
		},
	})
	raised := []alertrules.Sample{{Labels: map[string]string{"container": "nut-upsd"}, Value: 1}}
	if got := tn.Query(t, expr, now.Add(-time.Minute)); !reflect.DeepEqual(got, raised) {
		t.Errorf("on battery: got %v, want %v", got, raised)
	}
	if got := tn.Query(t, expr, now); len(got) != 0 {
		t.Errorf("back online: got %v, want none", got)
	}
}
```

`Query` gives one evaluation of the expression. The rule's `for` is the ruler's: check it by querying the times its evaluation interval reaches.

A failure of `Push` or `Query` never quotes a label, a line, the URL or Loki's text. Requests go straight to the URL, past any proxy, and an answer over 16 MiB fails the test.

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
- `alertrules.CheckCodes` checks the condition codes of a PromQL rule file alone, for an app that cannot hand over its registry.
- `alertrules.CheckLogQL` checks a LogQL rule file against a `LogQL` value.
- `alertrules.Matches` reports whether an alert's pipeline selects a line, and `alertrules.Load` returns a rule file's alerting rules.
- `alertrules.Loki.Push` sends `Stream` values of `Entry` lines to a new Loki tenant and returns it as a `Tenant`, whose `Query` returns an instant vector of `Sample` values.
- `fixtures.Answer` is one recorded answer, and `fixtures.Decode`, `fixtures.Encode` and `fixtures.Load` read and write its file form.
- `fixtures.NewReplay` and `fixtures.ReplayAll` return a `Replay`, an `http.Handler` whose `Server`, `Requests` and `Misses` serve answers and keep each `Request`.
- `fixtures.Check` and `fixtures.Scan` hold every answer under a root to a `Policy` of markers, `Shape` values, fields and allowed headers, reporting each `Finding`.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/apptest).

## Unsupported by design

apptest checks imports, not calls or syntax trees. It does not evaluate alert rules itself: `promtool test rules` runs the PromQL cases in CI, and `Loki.Push` and `Tenant.Query` run a LogQL expression on a Loki the test starts. It does not record or scrub upstream answers, which belong to the client that records them. The [non-goals](docs/non-goals.md) page lists what it leaves out and why.

## Documentation

- [Import rules](docs/import-rules.md) describes each rule, the builds `Check` lists and what it reports.
- [Alert rules](docs/alert-rules.md) describes every check `CheckPromQL` and `CheckLogQL` make, the LogQL the reader accepts, and running a rule on Loki.
- [Alert rule failures](docs/alert-rule-failures.md) describes what an alert rule failure names and what it never shows.
- [Recorded answers](docs/fixtures.md) describes the answer file format, the replay server and every rule a `Policy` holds an answer to.
- [Non-goals](docs/non-goals.md) lists what apptest leaves out on purpose.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
