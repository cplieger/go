package webpush

import (
	"strings"
	"testing"
	"time"
)

func TestCheckMessage(t *testing.T) {
	ok := Message{Payload: []byte("hi"), TTL: time.Minute}
	with := func(f func(*Message)) Message { m := ok; f(&m); return m }
	tests := []struct {
		name string
		m    Message
		want Reason
	}{
		{"valid", ok, ""},
		{"payload MaxPayload", with(func(m *Message) { m.Payload = make([]byte, MaxPayload) }), ""},
		{"payload MaxPayload+1", with(func(m *Message) { m.Payload = make([]byte, MaxPayload+1) }), ReasonPayload},
		{"TTL zero", with(func(m *Message) { m.TTL = 0 }), ReasonTTL},
		{"TTL 999ms", with(func(m *Message) { m.TTL = 999 * time.Millisecond }), ReasonTTL},
		{"TTL negative", with(func(m *Message) { m.TTL = -time.Second }), ReasonTTL},
		{"TTL 1s", with(func(m *Message) { m.TTL = time.Second }), ""},
		{"urgency very-low", with(func(m *Message) { m.Urgency = UrgencyVeryLow }), ""},
		{"urgency low", with(func(m *Message) { m.Urgency = UrgencyLow }), ""},
		{"urgency normal", with(func(m *Message) { m.Urgency = UrgencyNormal }), ""},
		{"urgency high", with(func(m *Message) { m.Urgency = UrgencyHigh }), ""},
		{"urgency urgent", with(func(m *Message) { m.Urgency = "urgent" }), ReasonUrgency},
		{"urgency upper case", with(func(m *Message) { m.Urgency = "HIGH" }), ReasonUrgency},
		{"topic 32", with(func(m *Message) { m.Topic = strings.Repeat("aZ9_-", 6) + "ab" }), ""},
		{"topic 33", with(func(m *Message) { m.Topic = strings.Repeat("a", 33) }), ReasonTopic},
		{"topic with +", with(func(m *Message) { m.Topic = "a+b" }), ReasonTopic},
		{"topic with slash", with(func(m *Message) { m.Topic = "a/b" }), ReasonTopic},
		{"topic with =", with(func(m *Message) { m.Topic = "ab==" }), ReasonTopic},
		{"topic with space", with(func(m *Message) { m.Topic = "a b" }), ReasonTopic},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkMessage("fcm.googleapis.com", tt.m)
			switch {
			case tt.want == "" && err != nil:
				t.Errorf("checkMessage = %v, want nil", err)
			case tt.want != "" && err == nil:
				t.Errorf("checkMessage = nil, want %s", tt.want)
			case tt.want != "" && (err.Reason != tt.want || err.Host != "fcm.googleapis.com"):
				t.Errorf("checkMessage = {%s %q}, want Reason %s on fcm.googleapis.com", err.Reason, err.Host, tt.want)
			}
		})
	}
}
