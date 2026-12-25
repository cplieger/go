# process

What a running Go service needs around its work.

```sh
go get github.com/cplieger/go/process@latest
```

| Package | For |
| --- | --- |
| [job](job) | background jobs: by hand or by time, progress, cancel, history, never two in one lane |
| [problem](problem) | what is wrong right now, since when, and what helps |
| [command](command) | the app's own calls as commands on the server |
| [health](health) | "does the app work?", for Docker |
| [measure](measure) | numbers for Prometheus |
| [ownersock](ownersock) | the socket under `command`, which only the app's own user can use |

[parts](../parts) brings jobs and problems into an app's API.
