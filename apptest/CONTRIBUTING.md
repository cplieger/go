# Contributing to apptest

The [shared rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) for commits, releases, synced files and checks apply here.

## Rules

- Each import-rule case lives in the planted modules under `importrules/testdata`, whose module files are named `go.mod.planted`. A file named `go.mod` there would make the directory a module of its own, which the module zip leaves out, so the self-test would fail wherever apptest is tested from the module cache. The test copies each tree and renames the file.
- A LogQL shape a shipped rule file uses gets a planted case in `alertrules/logql_test.go` before the reader accepts it. An expression the reader does not understand must fail the check, never pass.
- A change to a check, or to `Loki` and `Tenant`, updates `docs/import-rules.md` or `docs/alert-rules.md` in the same change. A change to the answer file format, the replay or the answer check updates `docs/fixtures.md` in the same change.
- Test fixtures hold no real credential, so every key, token and id in `fixtures` tests is synthetic.
- The answers under `alertrules/testdata/loki` are recorded from the Loki version production runs, and each `source` says when. An answer built in a test says so in its `source`.

## Checks

A change to `Loki` or `Tenant`, or a new Loki version, runs `alertrules/loki_integration_test.go` against that version. It needs Docker. From the `apptest` directory:

```sh
(
  set -e
  id=$(docker run --rm -d -p 127.0.0.1:3100:3100 \
    -v "$PWD/alertrules/testdata/loki/config.yaml:/etc/loki/config.yaml:ro" \
    grafana/loki:3.7.11 -config.file=/etc/loki/config.yaml)
  trap 'docker stop "$id" >/dev/null || echo "could not stop container $id" >&2' EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  ready=no
  for i in $(seq 60); do
    code=$(curl -s --noproxy '*' --max-time 2 -o /dev/null -w '%{http_code}' http://127.0.0.1:3100/ready || true)
    if [ "$code" = 200 ]; then ready=yes; break; fi
    sleep 1
  done
  [ "$ready" = yes ] || { echo "Loki did not get ready in 60 tries" >&2; exit 1; }
  APPTEST_LOKI_URL=http://127.0.0.1:3100 go test -count=1 -tags integration -run TestLokiIntegration ./alertrules
)
```

The subshell stops only the container it started, also on an interrupt, and its exit status is the test's: a failed stop is reported and leaves that status as it is. The readiness check goes past any proxy and takes only a 200. CI does not run it. To record an answer again, push the entries its file's `request` names to a new tenant of that Loki, send the request at the time it names, and keep the status, the `Content-Type` and the body.

## One module

apptest is one module holding `alertrules`, `fixtures` and `importrules`. Go links only the packages a test imports, and all three are test-only, so no consumer needs to be without any one.

A consumer importing only `fixtures` compiles its 992 lines and the standard library. `GOWORK=off go list -deps ./fixtures` lists no other package outside the standard library, so `alertrules`, `importrules` and their dependencies outside the standard library are never built for it.

A split would keep no code out of that build. The module graph still records each requirement's `go.mod`. A part gets its own module only once a consumer must be without it, and that starts as an issue.

These repos take apptest, read from each repository's default branch in December 2026:

- cert-converter, docker-fclones-scheduler, docker-nut-upsd, docker-renovate-scheduler, knell, manade, pg-autodump, plex-exporter, plex-language-sync and subflux take `alertrules`.
- subflux and toolbelt take `importrules`, and subflux takes `alertrules` with it.
- arrapi, forgeapi, jellyapi and plexapi take `fixtures` in place of their own answer format, replay and check.
- subflux may take `fixtures` for its provider answers.

Re-read the list before a change a consumer could notice.
