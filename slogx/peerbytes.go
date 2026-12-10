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

// replaceAttr is the ReplaceAttr NewHandler installs: UTCTime, then
// withholdPeerBytes on the record's message.
func replaceAttr(groups []string, a slog.Attr) slog.Attr {
	a = UTCTime(groups, a)
	if len(groups) == 0 && a.Key == slog.MessageKey && a.Value.Kind() == slog.KindString {
		if msg, ok := withholdPeerBytes(a.Value.String()); ok {
			a.Value = slog.StringValue(msg)
		}
	}
	return a
}

// withholdPeerBytes reports whether msg is net/http's unsolicited-response
// line and, if so, returns it with the quoted bytes replaced by their count and
// the err text kept. A line whose quote does not parse keeps only the prefix.
func withholdPeerBytes(msg string) (string, bool) {
	rest, ok := strings.CutPrefix(msg, unsolicitedPrefix)
	if !ok {
		return "", false
	}
	quoted, err := strconv.QuotedPrefix(rest)
	if err != nil {
		return unsolicitedPrefix + "[bytes withheld]", true
	}
	raw, _ := strconv.Unquote(quoted) // QuotedPrefix returned a valid literal.
	return unsolicitedPrefix + "[" + strconv.Itoa(len(raw)) + " bytes]" + rest[len(quoted):], true
}
