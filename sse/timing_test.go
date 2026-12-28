package sse

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// timingContract is the machine-readable half of the shared timing table;
// the TypeScript client pins its constants to the same file.
type timingContract struct {
	MaxOffset             string `json:"max_offset"`
	KeepaliveEvent        string `json:"keepalive_event"`
	Wire                  int    `json:"wire"`
	KeepaliveMS           int    `json:"keepalive_ms"`
	WriteTimeoutBeats     int    `json:"write_timeout_beats"`
	MaxFrameBytes         int    `json:"max_frame_bytes"`
	ReplayMaxBytesFrames  int    `json:"replay_max_bytes_frames"`
	ResetWriteTimeoutMS   int    `json:"reset_write_timeout_ms"`
	WatchdogBeats         int    `json:"watchdog_beats"`
	WatchdogFloorMS       int    `json:"watchdog_floor_ms"`
	RetryMS               int    `json:"retry_ms"`
	BaseMS                int    `json:"base_ms"`
	CapMS                 int    `json:"cap_ms"`
	ReplyMaxEventsCeiling int    `json:"reply_max_events_ceiling"`
	ClientBufferFloor     int    `json:"client_buffer_floor"`
	ReplayTTLFloorExtraMS int    `json:"replay_ttl_floor_extra_ms"`
	HeldMaxBytesFrames    int    `json:"held_max_bytes_frames"`
	DigestMaxSubjects     int    `json:"digest_max_subjects"`
	DigestMaxBodyBytes    int    `json:"digest_max_body_bytes"`
	MaxScopeTopics        int    `json:"max_scope_topics"`
	MaxScopeHeaderBytes   int    `json:"max_scope_header_bytes"`
	MaxTopicBytes         int    `json:"max_topic_bytes"`
}

func TestTiming_goConstantsMatchContract(t *testing.T) {
	raw, err := os.ReadFile("timing.json")
	if err != nil {
		t.Fatalf("read timing.json: %v", err)
	}
	var c timingContract
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("decode timing.json: %v", err)
	}
	h := mustNew(t)
	ms := func(d time.Duration) int { return int(d.Milliseconds()) }

	checks := []struct {
		name string
		got  any
		want any
	}{
		{"Wire", Wire, c.Wire},
		{"MaxFrameBytes", MaxFrameBytes, c.MaxFrameBytes},
		{"MaxOffset", strconv.FormatUint(MaxOffset, 10), c.MaxOffset},
		{"defaultKeepaliveEvent", defaultKeepaliveEvent, c.KeepaliveEvent},
		{"defaultKeepalive", ms(h.cfg.keepalive), c.KeepaliveMS},
		{"writeTimeout default", ms(h.cfg.writeTimeout), c.WriteTimeoutBeats * c.KeepaliveMS},
		{"writeTimeoutBeats", writeTimeoutBeats, c.WriteTimeoutBeats},
		{"defaultReplayMaxBytes", h.cfg.maxBytes, c.ReplayMaxBytesFrames * c.MaxFrameBytes},
		{"resetWriteTimeout", ms(resetWriteTimeout), c.ResetWriteTimeoutMS},
		{"defaultReconnectDelay", ms(h.cfg.reconnectDelay), c.RetryMS},
		{"replyMaxCeiling", replyMaxCeiling, c.ReplyMaxEventsCeiling},
		{"clientBufferFloor", clientBufferFloor, c.ClientBufferFloor},
		{"watchdogBeats", watchdogBeats, c.WatchdogBeats},
		{"watchdogFloor", ms(watchdogFloor), c.WatchdogFloorMS},
		{"clientBackoffBase", ms(clientBackoffBase), c.BaseMS},
		{"clientBackoffCap", ms(clientBackoffCap), c.ReplayTTLFloorExtraMS},
		{"clientBackoffCap is cap_ms", ms(clientBackoffCap), c.CapMS},
		{"replayTTLFloor at the defaults", ms(replayTTLFloor(h.cfg.keepalive, h.cfg.reconnectDelay)), max(c.WatchdogBeats*c.KeepaliveMS, c.WatchdogFloorMS) + c.ReplayTTLFloorExtraMS},
		{"replayTTLFloor at 1s keepalive", ms(replayTTLFloor(time.Second, h.cfg.reconnectDelay)), c.WatchdogFloorMS + c.ReplayTTLFloorExtraMS},
		{"replayTTLFloor at a retry past the cap", ms(replayTTLFloor(time.Second, time.Minute)), c.WatchdogFloorMS + 60_000 + c.BaseMS},
		{"held_max_bytes_frames equals replay_max_bytes_frames", c.HeldMaxBytesFrames, c.ReplayMaxBytesFrames},
		{"defaultDigestMaxSubjects", defaultDigestMaxSubjects, c.DigestMaxSubjects},
		{"defaultDigestMaxBody", defaultDigestMaxBody, c.DigestMaxBodyBytes},
		{"MaxScopeTopics", MaxScopeTopics, c.MaxScopeTopics},
		{"MaxScopeHeaderBytes", MaxScopeHeaderBytes, c.MaxScopeHeaderBytes},
		{"maxTopicBytes", maxTopicBytes, c.MaxTopicBytes},
	}
	for _, chk := range checks {
		if chk.got != chk.want {
			t.Errorf("%s = %v, want %v from timing.json", chk.name, chk.got, chk.want)
		}
	}
	if got := mustNew(t, WithReplay(1024), WithReplayTTL(replayTTL)); got.cfg.replyMax != c.ReplyMaxEventsCeiling || got.cfg.clientBuffer != 1024 {
		t.Errorf("New(WithReplay(1024)) replyMax/clientBuffer = %d/%d, want %d/1024", got.cfg.replyMax, got.cfg.clientBuffer, c.ReplyMaxEventsCeiling)
	}
}

// TestTiming_goModRequires pins the module's direct requires: errcode for the
// code grammar, httpserver and textsafe at runtime, jsonx for the JSON
// safe-integer bound and rapid for the property tests. Indirect requires are left out, since they follow httpserver's own and
// are not sse's to choose.
func TestTiming_goModRequires(t *testing.T) {
	raw, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	inBlock := false
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "require (":
			inBlock = true
		case line == ")":
			inBlock = false
		case strings.HasPrefix(line, "require "):
			got = append(got, strings.Fields(line)[1])
		case inBlock && line != "" && !strings.HasSuffix(line, "// indirect"):
			got = append(got, strings.Fields(line)[0])
		}
	}
	slices.Sort(got)
	want := []string{
		"github.com/cplieger/go/errcode",
		"github.com/cplieger/go/httpserver/v3",
		"github.com/cplieger/go/jsonx/v2",
		"github.com/cplieger/go/textsafe",
		"pgregory.net/rapid",
	}
	if !slices.Equal(got, want) {
		t.Errorf("go.mod requires = %q, want exactly %q", got, want)
	}
}
