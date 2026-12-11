package slogx

import (
	"fmt"
	"testing"
)

func FuzzWithholdPeerBytes(f *testing.F) {
	f.Add([]byte("HTTP/1.1 200 OK\r\n"), "EOF")
	f.Add([]byte{0, 0xff, '"', '\\'}, "")
	f.Add([]byte("leak-me "+unsolicitedPrefix+`"ab"`), "") // the peer's bytes hold the prefix itself
	f.Fuzz(func(t *testing.T, peer []byte, errText string) {
		msg := fmt.Sprintf(unsolicitedFormat, peer, errText)
		want := fmt.Sprintf("%s[%d bytes]; err=%s", unsolicitedPrefix, len(peer), errText)
		if got, ok := withholdPeerBytes(msg); !ok || got != want {
			t.Errorf("withholdPeerBytes(%q) = (%q, %v), want (%q, true)", msg, got, ok, want)
		}
	})
}
