package slogx

import (
	"log/slog"
	"strconv"
	"strings"
)

// unsolicitedPrefix starts the line net/http's Transport writes on the log
// package when a server sends bytes on an idle HTTP/1 connection
// (net/http/transport.go, readLoopPeekFailLocked). Its %q quotes up to a read
// buffer of bytes the server or a proxy chose, an echoed credential included,
// and no net/http option reaches it. TestUnsolicitedResponseLineThroughNetHTTP
// makes net/http write the line, so a reworded one fails there.
const unsolicitedPrefix = "Unsolicited response received on idle HTTP channel starting with "

// replaceAttr checks len(groups) because slog passes the built-in message with
// nil groups, and an app's own "msg" attribute inside a group is not a log line.
func replaceAttr(groups []string, a slog.Attr) slog.Attr {
	a = UTCTime(groups, a)
	if len(groups) == 0 && a.Key == slog.MessageKey && a.Value.Kind() == slog.KindString {
		if msg, ok := withholdPeerBytes(a.Value.String()); ok {
			a.Value = slog.StringValue(msg)
		}
	}
	return a
}

// withholdPeerBytes reports whether msg holds net/http's unsolicited-response
// line and, if so, returns it with the quoted bytes replaced by their count and
// the err text kept. The prefix is searched for, not anchored, because
// log.SetPrefix and log flags put text before it. A line whose quote does not
// parse keeps only what precedes the quote.
func withholdPeerBytes(msg string) (string, bool) {
	i := strings.Index(msg, unsolicitedPrefix)
	if i < 0 {
		return "", false
	}
	head, rest := msg[:i+len(unsolicitedPrefix)], msg[i+len(unsolicitedPrefix):]
	quoted, err := strconv.QuotedPrefix(rest)
	if err != nil {
		return head + "[bytes withheld]", true
	}
	raw, _ := strconv.Unquote(quoted) // QuotedPrefix returned a valid literal.
	return head + "[" + strconv.Itoa(len(raw)) + " bytes]" + rest[len(quoted):], true
}
