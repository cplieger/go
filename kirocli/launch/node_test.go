package launch

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
)

func TestFlags(t *testing.T) {
	if got, want := Flags(measured), []string{"--experimental-async-context-frame", "--max-semi-space-size=64"}; !slices.Equal(got, want) {
		t.Errorf("Flags(%s) = %q, want %q", measured, got, want)
	}
	Flags(measured)[0] = "--changed"
	if Flags(measured)[0] == "--changed" {
		t.Error("a caller's change reached the next caller")
	}
	for _, version := range []string{"", "v22.23.5", "v24.11.0", "22.23.4"} {
		if got := Flags(version); got != nil {
			t.Errorf("Flags(%q) = %q, want none", version, got)
		}
	}
}

func TestCheckNode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "s3cr3t")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	node := func(name, body string) (path, hash string) {
		t.Helper()
		path, content := filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n")
		syscall.ForkLock.RLock() // as in unpack
		err := os.WriteFile(path, content, 0o700)
		syscall.ForkLock.RUnlock()
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(content)
		return path, hex.EncodeToString(sum[:])
	}
	good, goodHash := node("good", "echo "+measured)
	newer, newerHash := node("newer", "echo v24.11.0; echo more")
	broken, brokenHash := node("broken", "exit 3")
	for _, tc := range []struct {
		name, node, hash string
		reason           Reason
		detail           string
	}{
		{"the node kiro-cli carries", good, goodHash, "", ""},
		{"another node", good, newerHash, NodeUnverified, "not the one"},
		{"no node", filepath.Join(dir, "gone"), goodHash, NodeUnverified, "no such file"},
		{"another version", newer, newerHash, NodeVersion, "v24.11.0"},
		{"no version", broken, brokenHash, NodeVersion, "does not tell"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flags, why := checkNode(tc.node, tc.hash)
			if why.Reason != tc.reason || !strings.Contains(why.Detail, tc.detail) {
				t.Errorf("fallback = %+v, want %q with %q", why, tc.reason, tc.detail)
			}
			if (flags != nil) != (tc.reason == "") {
				t.Errorf("flags = %q with fallback %q", flags, why.Reason)
			}
			if strings.Contains(why.Detail, "s3cr3t") || strings.Contains(why.Detail, "\n") {
				t.Errorf("detail = %q, want one line without the path", why.Detail)
			}
		})
	}
}

func TestNodeHash(t *testing.T) {
	const name = "KIRO_KAS_NODE_PATH"
	hash := strings.Repeat("0123456789abcdef", 4)
	for _, tc := range []struct {
		name, program, want string
	}{
		{"right before the name", "\x7fELF..." + hash + name + "KIRO_KAS_SERVER_PATH", hash},
		{"before a later one", name + "...." + hash + name, hash},
		{"across two reads", strings.Repeat("\x00", 1<<20-40) + hash + name, hash},
		{"no name", hash + "KIRO_KAS_SERVER_PATH", ""},
		{"uppercase", strings.ToUpper(hash) + name, ""},
		{"too short", hash[:63] + name, ""},
		{"not right before", hash + "." + name, ""},
		{"empty", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NodeHash(strings.NewReader(tc.program))
			if got != tc.want || (err == nil) != (tc.want != "") {
				t.Errorf("NodeHash = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
	t.Run("a failing read", func(t *testing.T) {
		cause := &os.PathError{Op: "read", Path: "/s3cr3t", Err: syscall.EIO}
		if _, err := NodeHash(iotest.ErrReader(cause)); !errors.Is(err, syscall.EIO) || strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("NodeHash = %v, want EIO without the path", err)
		}
	})
}

// However the program arrives, the hash is the same.
func FuzzNodeHash_reads(f *testing.F) {
	f.Add([]byte("x" + testHash + "KIRO_KAS_NODE_PATH"))
	f.Add([]byte("KIRO_KAS_NODE_PATH" + testHash + "KIRO_KAS_NODE_PATHKIRO_KAS_NODE_PATH"))
	f.Add([]byte(testHash))
	f.Fuzz(func(t *testing.T, program []byte) {
		whole, wholeErr := NodeHash(bytes.NewReader(program))
		bytewise, bytewiseErr := NodeHash(iotest.OneByteReader(bytes.NewReader(program)))
		if whole != bytewise || (wholeErr == nil) != (bytewiseErr == nil) {
			t.Errorf("at once %q, %v; byte by byte %q, %v", whole, wholeErr, bytewise, bytewiseErr)
		}
		if wholeErr == nil && !bytes.Contains(program, []byte(whole+"KIRO_KAS_NODE_PATH")) {
			t.Errorf("NodeHash = %q, which the program does not hold before the name", whole)
		}
	})
}
