# Blocked address ranges

This page lists every address range `IsPublicAddr` refuses, for a developer checking whether a destination will pass. `SafeTransport` uses `IsPublicAddr` unless you pass your own policy with `WithAddressPolicy`. It then also refuses every address of the machine it runs on, and of an IPv6 network of `/48` or smaller that the machine is part of.

At home every device has a public IPv6 address, so the ranges below cannot tell a neighbor from the internet. An app in a container with a network of its own does not see the home network around it, and cannot refuse its public IPv6 addresses: only a firewall keeps the app from those.

## IPv4

The IPv4 list follows RFC 6890, RFC 5737 and RFC 2544.

- RFC 1918 private, loopback, link-local, multicast and unspecified addresses
- `0.0.0.0/8`, this host, and `240.0.0.0/4`, reserved and broadcast
- `100.64.0.0/10`, shared address space for carrier-grade NAT, RFC 6598
- `192.0.0.0/24`, IETF protocol assignments
- `192.0.2.0/24`, `198.51.100.0/24` and `203.0.113.0/24`, the TEST-NET-1, TEST-NET-2 and TEST-NET-3 documentation ranges
- `198.18.0.0/15`, benchmarking
- `192.88.99.0/24`, the deprecated 6to4 relay
- `168.63.129.16`, where a machine on Azure reaches [the services of its host](https://learn.microsoft.com/azure/virtual-network/what-is-ip-address-168-63-129-16)

## IPv6

Only `2000::/3` is public, the one block from which addresses are given out. Everything outside it is refused, whether it has a use, such as loopback, unique local and link-local addresses, or none yet. Well-known NAT64 is the one exception, described below.

Inside `2000::/3` these ranges are refused:

- `2001::/23`, IETF protocol assignments, RFC 2928, which hold the benchmarking range and the old ORCHID identifiers. The blocks that IANA marks as globally reachable pass: `2001:3::/32`, `2001:4:112::/48`, `2001:20::/28` and `2001:30::/28`. `2001:1::1` to `2001:1::3` do not, because the nearest server answers them, often one in your own network.
- `2001:db8::/32`, documentation, RFC 3849
- `3ffe::/16`, the former 6bone, RFC 3701
- `3fff::/20`, documentation, RFC 9637

## IPv4 inside IPv6

Some IPv6 transition addresses carry an IPv4 address inside them. ssrf extracts and checks the embedded address in the 6to4, well-known NAT64 and Teredo forms. A private IPv4 address, or one of the machine itself, cannot pass inside one of them. A NAT64 gateway can also use a prefix of its own network, which looks like any other public address. If yours does, refuse that prefix with `WithAddressPolicy`, or keep the gateway from sending packets to private addresses.

- `2002::/16`, 6to4, RFC 3056
- `64:ff9b::/96`, NAT64 well-known prefix, RFC 6052
- `2001::/32`, Teredo, RFC 4380, where both the client and the server IPv4 addresses are checked

The local-use NAT64 prefix `64:ff9b:1::/48` and the deprecated IPv4-compatible form `::/96` lie outside `2000::/3` and are refused whole. An IPv4-mapped IPv6 address such as `::ffff:127.0.0.1` is unwrapped to its IPv4 address before any check. An address with a zone, such as `2606:4700:4700::1111%eth0`, is refused, because a public address needs none.
