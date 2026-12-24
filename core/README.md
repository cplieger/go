# core

Building blocks for Go services that need nothing but Go's own library. An app compiles only the packages it imports.

```sh
go get github.com/cplieger/go/core@latest
```

| Package | For |
| --- | --- |
| [filesafe](filesafe) | files that survive a crash, a full disk and a second process; locks; private folders |
| [sealed](sealed) | the few stored values nobody may read who has only the data |
| [masked](masked) | a secret that never shows in a log |
| [envx](envx) | settings from the environment, all mistakes said at once |
| [slogx](slogx) | the log, set up once |
| [textsafe](textsafe) | text from somebody else, fit to show and to log |
| [core/link](link) | addresses from somebody else: may this link be shown? |
| [jsonx](jsonx), [xmlx](xmlx) | JSON and XML from another program, with a limit |
| [keylock](keylock) | a lock for each of many things |
| [keyenc](keyenc) | several values in one key that cannot be mixed up |
| [systembin](systembin) | programs of the image, not of a folder somebody can write to |

Linux only. A limit on the bytes of a body: `io.LimitReader(resp.Body, most+1)`, and an error if one byte more than `most` came.
