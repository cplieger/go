# Upgrading

This page lists, newest first, what each breaking release of httpserver/v2 asks you to change. Do the edits of every release between your version and the new one, oldest first. The move from v1 is the README's [Moving from v1](../README.md#moving-from-v1) list.

## Upgrading to v2.0.0-dev.16

The two setting parsers report a refused entry by its position instead of its text. A miswired `ALLOWED_HOSTS` or `TRUSTED_PROXIES` can hold a credential, and the text came back in an error the caller logs or returns. No option, alias or second accessor brings the old values back. A caller that only counts refusals with `len` needs no change. Every other caller makes these edits, in order:

1. Take the second return of `ParseHostList` as a `[]int`. `ParseHostList(entries []string, opts ...HostAllowlistOption) (*HostPolicy, []string)` is now `ParseHostList(entries []string, opts ...HostAllowlistOption) (policy *HostPolicy, invalidIndexes []int)`. Each number is a zero-based index into the `entries` slice you passed, so read the refused entry from your own configuration at that index.
2. Take the second return of `ParseCIDRs` as a `[]int` too. `ParseCIDRs(entries []string) ([]netip.Prefix, []string)` is now `ParseCIDRs(entries []string) (prefixes []netip.Prefix, invalidIndexes []int)`. Every element you pass takes an index, blank or not, so in `a,,b` the entry `b` is index 2.
3. Add one to an index you show a person. Index 2 is the third entry of the setting, which an operator counting their own configuration reads as entry 3.
4. Check every use of that second return by hand, because the compiler catches only some of them. Passing it where a string is wanted stops the build. A `%q` or `%s` verb still compiles, and `go vet` and `go test` report the wrong argument type, `%s` at any language version and `%q` from `go1.26` on. A `%v` or `%d` verb, a `fmt.Println` call and a `slog` attribute report nothing at all. They compile, they pass `go vet`, and they print a number such as `[64 65]` where they printed the entry text.
5. Rewrite any test or log alert that matches the entry text in the host refusal of `ListenOps`. A malformed `ALLOWED_HOSTS` or `OpsConfig.Hosts` entry now reads `httpserver: ALLOWED_HOSTS: no Host can match entry 2: give a bare host name or IP address, with no scheme, path or CIDR prefix`. Several refused entries read `entries 5, 6`. The `httpserver: <setting>: ` prefix is unchanged.
6. Rewrite any test or log alert that matches the token number in the refusal of `NewTokenSet`, which now counts from one. The first configured secret reads `httpserver: token 1: token is empty`. `TokenSetError.Index` and `First` are unchanged, and still hold zero-based indexes into the slice you passed.

Item 4 is the edit that costs time. Six call sites across five of my own services read that second return. Two fail to build, which is the notice you want. Three are caught by the service's own `go vet` or `go test` run. Exactly one compiles and passes vet, because it hands the value to `slog.Error` as an attribute, and an attribute takes any value.

[Client IP, hosts and credentials](trust-checks.md) states which refusals name a position and what an index addresses. The follow-ups left for the next dev tag are in [issue 501](https://github.com/cplieger/go/issues/501), among them the other places that quote a refused configured value.
