package httpclient

import (
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"net/url"
	"strings"
	"testing"
)

// LogSafeError keeps this package's marks, the transport's retry steps and
// every errors.Join or multi-%w branch around the reduced cause, and drops any
// other wrapper above a *url.Error, whose message was rendered with the URL in
// it.
func TestLogSafeError_KeepsMarksAndJoinBranchesDropsOtherWrappers(t *testing.T) {
	t.Parallel()
	const secretURL = "https://api.example/x?token=s3cret"
	urlErr := func() error { return &url.Error{Op: "Get", URL: secretURL, Err: io.ErrUnexpectedEOF} }
	sibling := errors.New("independent failure")
	cases := []struct {
		name  string
		in    error
		check func(t *testing.T, got error)
	}{
		{"Permanent", Permanent(urlErr()), func(t *testing.T, got error) {
			if !IsPermanent(got) || !errors.Is(got, io.ErrUnexpectedEOF) {
				t.Errorf("got %v: IsPermanent=%v, want the mark kept over the cause", got, IsPermanent(got))
			}
		}},
		// The cause is not transient by itself, so only the kept mark makes
		// the reduced error transient.
		{"MarkTransient", MarkTransient(&url.Error{Op: "Get", URL: secretURL, Err: errors.New("boom")}), func(t *testing.T, got error) {
			if !IsTransient(got) {
				t.Errorf("got %v, want the transient mark kept", got)
			}
		}},
		{"AttemptTimeout", AttemptTimeout(urlErr()), func(t *testing.T, got error) {
			if !IsAttemptTimeout(got) {
				t.Errorf("got %v, want the attempt-timeout mark kept", got)
			}
		}},
		{"errors.Join sibling", errors.Join(sibling, urlErr()), func(t *testing.T, got error) {
			if !errors.Is(got, sibling) || !errors.Is(got, io.ErrUnexpectedEOF) {
				t.Errorf("got %v, want both branches kept", got)
			}
		}},
		{"fmt.Errorf wrapper", fmt.Errorf("fetch items: %w", urlErr()), func(t *testing.T, got error) {
			if !errors.Is(got, io.ErrUnexpectedEOF) {
				t.Errorf("got %v, want the cause", got)
			}
		}},
		{"multi-%w wrapper", fmt.Errorf("a: %w, b: %w", sibling, urlErr()), func(t *testing.T, got error) {
			if !errors.Is(got, sibling) || !errors.Is(got, io.ErrUnexpectedEOF) {
				t.Errorf("got %v, want both wrapped errors kept", got)
			}
			if got.Error() != "transport failure\nunexpected EOF" {
				t.Errorf("got %q, want the branches by class without the wrapper's text", got)
			}
		}},
		{"retry step", newStageError("prepare retry", urlErr()), func(t *testing.T, got error) {
			if got.Error() != "httpclient: prepare retry" || !errors.Is(got, io.ErrUnexpectedEOF) {
				t.Errorf("got %q, want the step kept over the cause", got)
			}
		}},
		{"retry step over a foreign error with no cause", newStageError("rewind request body", emptyJoinURL{}), func(t *testing.T, got error) {
			if got.Error() != "httpclient: rewind request body" || errors.Unwrap(got).Error() != errRequestFailed.Error() || !errors.Is(got, emptyJoinURL{}) {
				t.Errorf("got %q, want the step over the empty join's placeholder, matching the cause", got)
			}
		}},
		{"a join branch with no cause", errors.Join(sibling, emptyJoinURL{}), func(t *testing.T, got error) {
			if got.Error() != "transport failure\nrequest failed" {
				t.Errorf("got %q, want each branch's class", got)
			}
		}},
		{"a join of nil branches", nilBranchesURL{}, func(t *testing.T, got error) {
			if got.Error() != errRequestFailed.Error() {
				t.Errorf("got %q, want the empty join's placeholder", got)
			}
		}},
		{"a foreign error with no cause", emptyJoinURL{}, func(t *testing.T, got error) {
			if got.Error() != errRequestFailed.Error() {
				t.Errorf("got %q, want the empty join's placeholder", got)
			}
		}},
		{"Permanent over a foreign error with no cause", Permanent(emptyJoinURL{}), func(t *testing.T, got error) {
			if got.Error() != errRequestFailed.Error() || !IsPermanent(got) {
				t.Errorf("got %q, want the mark over the empty join's placeholder", got)
			}
		}},
		{"MarkTransient over a foreign error with no cause", MarkTransient(emptyJoinURL{}), func(t *testing.T, got error) {
			if got.Error() != errRequestFailed.Error() || !IsTransient(got) {
				t.Errorf("got %q, want the mark over the empty join's placeholder", got)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := LogSafeError(tc.in)
			if got == nil {
				t.Fatal("LogSafeError reduced a non-nil error to nil")
			}
			if strings.Contains(got.Error(), "s3cret") || strings.Contains(got.Error(), "api.example") {
				t.Fatalf("LogSafeError(%s) = %q, still renders the URL", tc.name, got)
			}
			tc.check(t, got)
		})
	}
}

// formattedCause renders one text through Error and another through fmt's %v.
type formattedCause struct{}

func (formattedCause) Error() string { return "plain" }
func (formattedCause) Format(f fmt.State, verb rune) {
	if verb == 'v' {
		_, _ = f.Write([]byte("formatted-v"))
	}
}

// A retry step renders the step alone, whatever text or fmt.Formatter its
// cause carries, and still unwraps to that cause.
func TestStageError_renders_the_step_alone(t *testing.T) {
	t.Parallel()
	e := newStageError("prepare retry", formattedCause{})
	if got := e.Error(); got != "httpclient: prepare retry" {
		t.Errorf("stageError.Error() = %q, want the step alone", got)
	}
	if got := fmt.Sprintf("%v", e); got != "httpclient: prepare retry" {
		t.Errorf("Sprintf(%%v, stageError) = %q, want the step alone", got)
	}
	if !errors.Is(e, formattedCause{}) {
		t.Error("stageError does not unwrap to its cause")
	}
}

// emptyJoinURL surfaces a *url.Error through an As method and unwraps to no
// branches, so its branches rejoin to nothing and it reduces to the placeholder.
type emptyJoinURL struct{}

func (emptyJoinURL) Error() string   { return "Get \"https://api.example/x?token=s3cret\": EOF" }
func (emptyJoinURL) Unwrap() []error { return nil }
func (emptyJoinURL) As(target any) bool {
	if p, ok := target.(**url.Error); ok {
		*p = &url.Error{Op: "Get", URL: "https://api.example/x?token=s3cret", Err: io.EOF}
		return true
	}
	return false
}

// nilBranchesURL is emptyJoinURL with one nil branch, which errors.Join drops.
type nilBranchesURL struct{ emptyJoinURL }

func (nilBranchesURL) Unwrap() []error { return []error{nil} }

// asURLError surfaces a *url.Error through an As method and no Unwrap, so the
// reduction has no chain to descend.
type asURLError struct{}

func (asURLError) Error() string { return "Get \"https://api.example/x?token=s3cret\": EOF" }
func (asURLError) As(target any) bool {
	if p, ok := target.(**url.Error); ok {
		*p = &url.Error{Op: "Get", URL: "https://api.example/x?token=s3cret", Err: io.EOF}
		return true
	}
	return false
}

func TestLogSafeError_AnUnwrapLessURLErrorReducesToAPlaceholder(t *testing.T) {
	t.Parallel()
	got := LogSafeError(asURLError{})
	if got == nil || strings.Contains(got.Error(), "s3cret") {
		t.Fatalf("LogSafeError(asURLError) = %v, want a non-nil error without the URL", got)
	}
}

// A join is reduced branch by branch: the branch whose operand a fixed stage
// hides renders the stage, its sibling renders its own class, and which of
// the two comes first changes neither verdict.
func TestLogSafeError_each_join_branch_renders_its_own_class(t *testing.T) {
	t.Parallel()
	hidden := func() error { return newStageError("prepare retry", url.EscapeError("%"+operand)) }
	visible := func() error { return textproto.ProtocolError("malformed MIME header line: \"" + operand + "\"") }
	cases := []struct {
		name string
		in   error
		want string
	}{
		{"the hidden branch first", errors.Join(hidden(), visible()), "httpclient: prepare retry\nmalformed response header"},
		{"the visible branch first", errors.Join(visible(), hidden()), "malformed response header\nhttpclient: prepare retry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := LogSafeError(tc.in)
			if got.Error() != tc.want {
				t.Errorf("LogSafeError = %q, want each branch reduced to %q", got, tc.want)
			}
			if strings.Contains(got.Error(), operand) {
				t.Errorf("LogSafeError = %q, renders an operand a branch carried", got)
			}
			if !errors.Is(got, url.EscapeError("%"+operand)) {
				t.Error("the stage-hidden branch no longer reaches its own cause")
			}
			if !errors.Is(got, textproto.ProtocolError("malformed MIME header line: \""+operand+"\"")) {
				t.Error("the peer-text branch no longer reaches its own cause")
			}
		})
	}
}

// An error whose text quotes the remote end renders as its fixed class through
// the reduction, and the reduction still unwraps to the original, so
// errors.Is, errors.As and CauseOf match what they matched before.
func TestLogSafeError_peer_text_renders_its_class(t *testing.T) {
	t.Parallel()
	const canary = "tok3n-abc123"
	protoErr := textproto.ProtocolError("malformed MIME header line: \"/hooks/" + canary + "\"")
	hostErr := x509.HostnameError{Certificate: &x509.Certificate{DNSNames: []string{canary + ".example"}}, Host: "api.example"}
	proxyErr := &net.OpError{Op: "proxyconnect", Net: "tcp", Err: errors.New("Forbidden " + canary)}
	locErr := errors.New("failed to parse Location header \"/hooks/" + canary + "/%zz\": invalid URL escape")
	statusErr := errors.New("malformed HTTP status code \"" + canary + "\"")
	cases := []struct {
		name  string
		in    error
		want  string
		reach func(error) bool
	}{
		{
			"malformed header under a wrapper", fmt.Errorf("read body: %w", protoErr), "malformed response header",
			func(e error) bool { got, ok := errors.AsType[textproto.ProtocolError](e); return ok && got == protoErr },
		},
		{
			"certificate names", &url.Error{Op: "Get", URL: "https://api.example/x", Err: hostErr}, "tls: certificate is not valid for the host",
			func(e error) bool { _, ok := errors.AsType[x509.HostnameError](e); return ok && CauseOf(e) == CauseTLS },
		},
		{
			"proxy reason phrase", &url.Error{Op: "Get", URL: "https://api.example/x", Err: proxyErr}, "httpclient: proxy connect failed: proxy_dial_failed",
			func(e error) bool {
				got, ok := errors.AsType[*net.OpError](e)
				return ok && got != proxyErr && got.Op == proxyErr.Op && got.Addr == nil
			},
		},
		{
			"bad Location", &url.Error{Op: "Get", URL: "/hooks/" + canary, Err: locErr}, classTransport,
			func(e error) bool { return errors.Is(e, locErr) },
		},
		{
			"malformed status line", statusErr, classTransport,
			func(e error) bool { return errors.Is(e, statusErr) },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := LogSafeError(tc.in)
			if got.Error() != tc.want {
				t.Errorf("LogSafeError = %q, want %q", got, tc.want)
			}
			if !tc.reach(got) {
				t.Errorf("LogSafeError = %q no longer reaches the original error", got)
			}
			if _, ok := errors.AsType[*url.Error](got); ok {
				t.Errorf("LogSafeError = %q still reaches a *url.Error", got)
			}
		})
	}
}
