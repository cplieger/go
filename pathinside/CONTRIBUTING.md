# Contributing to pathinside

The [shared rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) for commits, releases, synced files and checks apply here.

## Checks

CI runs the tests on Linux and on Windows. On Linux a backslash is an ordinary filename byte and `Root.Contains` is case-sensitive. Windows also runs `pathinside_windows_test.go`. No CI runner covers Plan 9, so the Plan 9 rules are tested on every platform through the helpers in `pathinside_internal_test.go`, which take the platform's answer as a parameter.
