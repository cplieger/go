# core

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core.svg)](https://pkg.go.dev/github.com/cplieger/go/core) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=core%2Fgo.mod)](https://github.com/cplieger/go/blob/main/core/go.mod)

core is one Go module with the small building blocks an app needs again and again: safe files, hidden secrets, text from strangers, settings and logs. It supports Linux only.

Each part is a package of its own and can be used alone. All of them use only the standard library and each other, make no network calls and start nothing. They are licensed under Apache-2.0.

## Install

```sh
go get github.com/cplieger/go/core@latest
```

Your program holds only the packages you import.

## Packages

### What comes from outside

| Package | What it does |
| --- | --- |
| [`textsafe`](textsafe) | Keeps untrusted text from forging your log lines or steering a terminal, and takes your keys out of a text |
| [`urlform`](urlform) | Tells which host a browser opens for an untrusted URL |
| [`jsonx`](jsonx) | Decodes a stranger's JSON within limits, and integers in every form an API sends them |
| [`xmlx`](xmlx) | Caps what an untrusted XML document can cost |
| [`pathinside`](pathinside) | Checks that an untrusted path stays inside its root |
| [`secretscan`](secretscan) | Tells whether a text someone is about to send holds a credential |
| [`ratelimit`](ratelimit) | A token bucket for one loop, such as the one that reads a WebSocket |

### What an app holds

| Package | What it does |
| --- | --- |
| [`envx`](envx) | Reads settings from environment variables and Docker secrets |
| [`masked`](masked) | Holds a password or a key so that nothing prints it |
| [`sealed`](sealed) | Keeps the app's key file, and seals cookies and stored secrets under it |
| [`filesafe`](filesafe) | Writes a file whole or not at all, and tells who can read a folder |
| [`keylock`](keylock) | Gives one lock for each key |
| [`memlimit`](memlimit) | Tells Go how much memory the app's container has |
| [`slogx`](slogx) | Sets up `log/slog` the same way in every app |
| [`lifecycle`](lifecycle) | Runs the parts of an app side by side, and stops them in one order |
| [`errcode`](errcode) | Holds the words for what went wrong that a program can read |
| [`systembin`](systembin) | Runs a program of the image, never one from a writable folder |

## Upgrading

[Upgrading](docs/migrating.md) says how to come from the single modules. Each package lists its own changes in `docs/migrating.md`. To see all of them between two versions, run `git diff core/<your version>..core/<new version> -- 'core/**/migrating.md'` in a clone of cplieger/go.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply. What belongs in core is small, useful to any app, and uses nothing but the standard library and core itself. A test holds that.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE). Third-party attributions are in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
