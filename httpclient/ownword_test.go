package httpclient

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// secretive is an error of an API's client that keeps the network's to itself.
type secretive struct {
	below error
	says  func() string
}

func (secretive) Error() string       { return "the call failed" }
func (e secretive) CauseWord() string { return e.says() }
func (e secretive) Unwrap() error     { return e.below }

func hasWord(word string, below error) error {
	return secretive{below: below, says: func() string { return word }}
}

// dial is what a call returns when connect answers with why.
func dial(why error) error {
	return &url.Error{Op: "Get", URL: "http://nas.example/", Err: &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", why)}}
}

func TestCauseWord_anErrorThatSaysIt(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"nothing below it":              {hasWord("non_public_ip", nil), "non_public_ip"},
		"wrapped":                       {fmt.Errorf("list: %w", hasWord("bad_port", nil)), "bad_port"},
		"it knows better than the tree": {hasWord("dial_failed", syscall.ECONNREFUSED), "dial_failed"},
		"the outermost first":           {hasWord("one", hasWord("two", nil)), "one"},
		"beside another":                {errors.Join(errors.New("other"), hasWord("scheme", nil)), "scheme"},
		"it does not know":              {hasWord("", syscall.ECONNRESET), "reset"},
		"no word":                       {hasWord("Get http://nas.example/key", syscall.ECONNRESET), "reset"},
		"too long":                      {hasWord(strings.Repeat("a", 41), syscall.ECONNRESET), "reset"},
		"a method that panics":          {secretive{below: syscall.ECONNRESET, says: func() string { panic("no") }}, "reset"},
		"stopped":                       {fmt.Errorf("list: %w", context.Canceled), ""},
		"a proxy":                       {&ProxyConnectError{reason: ProxyAuthRequired}, "proxy_auth_required"},
		"not known":                     {errors.New("other"), ""},
		"nil":                           {nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := CauseWord(c.err); got != c.want {
				t.Errorf("CauseWord = %q, want %q", got, c.want)
			}
			if got := CauseWord(LogSafeError(c.err)); got != c.want {
				t.Errorf("CauseWord after LogSafeError = %q, want %q", got, c.want)
			}
		})
	}
	// The verdict about a second try never asks for the word, so its method may ask for the verdict.
	var asks error
	asks = secretive{below: syscall.ECONNRESET, says: func() string {
		if IsTransient(asks) {
			return "try_again"
		}
		return ""
	}}
	if got := CauseWord(asks); got != "try_again" {
		t.Errorf("CauseWord = %q", got)
	}
	if err := hasWord("refused", nil); CauseOf(err) != CauseUnknown || IsTransient(err) {
		t.Error("a word for the log decides something")
	}
}

// What the system answers is known, and stands on the page and in the log.
func TestDescribe_whatTheSystemSays(t *testing.T) {
	for errno, want := range map[syscall.Errno]struct{ word, sentence string }{
		syscall.EPERM:         {"not_permitted", "This machine does not allow the connection. A firewall on it can be the reason."},
		syscall.EACCES:        {"permission_denied", "This machine does not allow the connection. A security rule for the app can be the reason."},
		syscall.EADDRNOTAVAIL: {"no_local_address", "This machine has no address or port left to call the server from. An IPv6 server needs a machine with IPv6."},
		syscall.EMFILE:        {"too_many_open_files", "This machine has no room for one more connection."},
		syscall.EHOSTUNREACH:  {"unreachable", "The server's machine cannot be reached over the network."},
		syscall.ECONNREFUSED:  {"refused", "Nothing answers at the server's address and port."},
		syscall.EINVAL:        {"", "The request failed: invalid argument."},
	} {
		t.Run(errno.Error(), func(t *testing.T) {
			for _, err := range []error{dial(errno), LogSafeError(dial(errno))} {
				if got := CauseWord(err); got != want.word {
					t.Errorf("CauseWord = %q, want %q", got, want.word)
				}
				if got := Describe(err); got != want.sentence {
					t.Errorf("Describe = %q, want %q", got, want.sentence)
				}
			}
		})
	}
	file := &fs.PathError{Op: "open", Path: "/run/secrets/ca.pem", Err: syscall.EACCES}
	if got := CauseWord(file); got != "" || Describe(file) != CauseUnknown.Describe() {
		t.Errorf("a file that cannot be read is told as %q, %q", got, Describe(file))
	}
	for _, none := range []error{fmt.Errorf("secret file: %w", syscall.ENOENT), &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", syscall.EADDRINUSE)}} {
		if got := CauseWord(none); got != "" {
			t.Errorf("CauseWord(%v) = %q, want none: it is no call", none, got)
		}
	}
	for _, both := range []error{errors.Join(syscall.EACCES, dial(syscall.EHOSTUNREACH)), errors.Join(dial(syscall.EHOSTUNREACH), syscall.EACCES)} {
		if got := CauseWord(both); got != "unreachable" || Describe(both) != noRoute {
			t.Errorf("no way to the server beside another errno: %q, %q", got, Describe(both))
		}
	}
	for errno, say := range systemSays {
		if !isWord(say[0]) || !strings.HasSuffix(say[1], ".") {
			t.Errorf("%v: %q", errno, say)
		}
	}
}

// A socket file is no server at an address, and what helps there is something else.
func TestDescribe_aSocketFile(t *testing.T) {
	for errno, want := range map[syscall.Errno]struct{ word, sentence string }{
		syscall.EACCES:       {"permission_denied", "The app may not open the socket: its owner or group is another."},
		syscall.ENOENT:       {"not_found", "The socket is not there."},
		syscall.ECONNREFUSED: {"refused", "Nothing answers at the socket."},
		syscall.EMFILE:       {"too_many_open_files", "This machine has no room for one more connection."},
	} {
		op := &net.OpError{Op: "dial", Net: "unix", Addr: &net.UnixAddr{Name: "/run/made-up.sock", Net: "unix"}, Err: os.NewSyscallError("connect", errno)}
		err := &url.Error{Op: "Get", URL: "http://docker/version", Err: op}
		for _, err := range []error{err, LogSafeError(err)} {
			if word, sentence := CauseWord(err), Describe(err); word != want.word || sentence != want.sentence {
				t.Errorf("%v: %q, %q; want %q, %q", errno, word, sentence, want.word, want.sentence)
			}
		}
	}
	_, err := net.Dial("unix", filepath.Join(t.TempDir(), "none.sock"))
	if got := CauseWord(err); got != "not_found" {
		t.Errorf("CauseWord(%v) = %q, want not_found", err, got)
	}
}
