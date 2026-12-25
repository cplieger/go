package webpush

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"testing"
)

const marker = "MARKER-7f3a9c"

// goAwayLike has the shape of net/http's http2.GoAwayError: a value type
// whose exported field carries the peer's debug data.
type goAwayLike struct {
	LastStreamID uint32
	DebugData    string
}

func (g goAwayLike) Error() string { return "http2: server sent GOAWAY: " + g.DebugData }

func TestErrorText(t *testing.T) {
	tests := []struct {
		name string
		err  *Error
		want string
	}{
		{"host and cause", newError("fcm.googleapis.com", ReasonTransport, errors.New("x"), "reset"), "webpush: fcm.googleapis.com: transport: reset"},
		{"host, refusal", refusal("fcm.googleapis.com", ReasonKey), "webpush: fcm.googleapis.com: key_invalid"},
		{"no host, refusal", refusal("", ReasonEndpoint), "webpush: endpoint_invalid"},
		{"no host, cause", newError("", ReasonProxy, errors.New("x"), "proxy_func_failed"), "webpush: proxy: proxy_func_failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestErrorCause(t *testing.T) {
	if got := newError("fcm.googleapis.com", ReasonTransport, errors.New("x"), "reset").Cause(); got != "reset" {
		t.Errorf("Cause() = %q, want reset", got)
	}
	if got := refusal("fcm.googleapis.com", ReasonTTL).Cause(); got != "" {
		t.Errorf("refusal Cause() = %q, want empty", got)
	}
}

func TestErrorIsAndUnwrap(t *testing.T) {
	for _, target := range []error{context.Canceled, context.DeadlineExceeded} {
		cause := &url.Error{Op: "Post", URL: "https://fcm.googleapis.com/" + marker, Err: fmt.Errorf("dial: %w", target)}
		err := error(newError("fcm.googleapis.com", ReasonTransport, cause, "timeout"))
		if !errors.Is(err, target) {
			t.Errorf("errors.Is(err, %v) = false", target)
		}
		if errors.Unwrap(err) != nil {
			t.Error("errors.Unwrap(err) != nil")
		}
		if _, ok := errors.AsType[*url.Error](err); ok {
			t.Error("errors.As found the *url.Error cause")
		}
	}
	if errors.Is(refusal("", ReasonEndpoint), context.Canceled) {
		t.Error("a refusal matched context.Canceled")
	}
}

func TestErrorRenderingsHideCause(t *testing.T) {
	causes := map[string]error{
		"url.Error":       &url.Error{Op: "Post", URL: "https://fcm.googleapis.com/" + marker + "?q=" + marker, Err: errors.New(marker)},
		"GoAwayError":     goAwayLike{LastStreamID: 1, DebugData: marker},
		"wrapped GoAway":  fmt.Errorf("round trip: %w", goAwayLike{DebugData: marker}),
		"malformed reply": fmt.Errorf("net/http: malformed HTTP status code %q", marker),
	}
	for cname, c := range causes {
		e := newError("fcm.googleapis.com", ReasonTransport, c, "unknown")
		var buf bytes.Buffer
		slog.New(slog.NewJSONHandler(&buf, nil)).Error("send failed", "err", e)
		renderings := map[string]string{
			"Error()":     e.Error(),
			"%v":          fmt.Sprintf("%v", e),
			"%+v":         fmt.Sprintf("%+v", e),
			"%#v":         fmt.Sprintf("%#v", e),
			"%s":          fmt.Sprintf("%s", e),
			"%q":          fmt.Sprintf("%q", e),
			"Sprint(*e)":  fmt.Sprint(*e),
			"%#v of *e":   fmt.Sprintf("%#v", *e),
			"%+v of *e":   fmt.Sprintf("%+v", *e),
			"slog (JSON)": buf.String(),
		}
		for rname, got := range renderings {
			t.Run(cname+"/"+rname, func(t *testing.T) {
				if strings.Contains(got, marker) {
					t.Errorf("marker in %s: %s", rname, got)
				}
			})
		}
		if _, ok := errors.AsType[goAwayLike](e); ok {
			t.Errorf("%s: errors.As found the GoAway-shaped cause", cname)
		}
	}
}
