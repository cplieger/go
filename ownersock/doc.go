// Package ownersock is the listener and client of an admin socket: HTTP over
// a unix socket that only processes of the server's own user can reach.
//
// [Listen] binds the socket at 0600 in a directory only root and the server's
// user can modify, and its Accept closes every connection whose peer uid, read
// with SO_PEERCRED, is not the server's, before any byte. Set [ConnContext] as
// the http.Server's ConnContext, and [Peer] reports whether a request arrived
// on such a connection; no header or cookie can set that mark. [Client] dials
// the socket, checks the server's uid before it writes a byte, and reports a
// failure as an [*Error] with a stable code and a hint a command-line tool can
// print. [Dial] gives a client of any other protocol the same check: it
// returns the connection only once the server runs as the uid the caller
// names. No message or hint names the socket path. The module builds for
// Linux only. The README gives the directory, lock and stale-socket rules.
package ownersock
