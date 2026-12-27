package launch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/kirocli/internal/pathless"
)

// measuredFlags maps a Node.js version to the flags that made kiro-cli's engine faster on it.
var measuredFlags = map[string][]string{
	"v22.23.4": {"--experimental-async-context-frame", "--max-semi-space-size=64"},
}

// Flags returns the Node.js flags measured on nodeVersion, such as "v22.23.4", and none for any other version.
//
// They belong on the command line, never in NODE_OPTIONS, which reaches every program the engine starts and where
// Node.js 24 and later refuse --experimental-async-context-frame.
func Flags(nodeVersion string) []string { return slices.Clone(measuredFlags[nodeVersion]) }

// nodeVersionBudget bounds `node --version`, which answers in about 10 ms. A var for tests.
var nodeVersionBudget = 10 * time.Second

// checkNode returns the flags for node when its file has the wanted hash and its version was measured.
func checkNode(node, wantHash string) ([]string, Fallback) {
	hash, err := fileHash(node)
	if err != nil {
		return nil, because(NodeUnverified, err)
	}
	if hash != wantHash {
		return nil, Fallback{NodeUnverified, "the node beside the engine is not the one kiro-cli carries"}
	}
	version, err := nodeVersion(node)
	if err != nil {
		return nil, because(NodeVersion, err)
	}
	flags := Flags(version)
	if flags == nil {
		measured := strings.Join(slices.Sorted(maps.Keys(measuredFlags)), ", ")
		return nil, Fallback{NodeVersion, "node is " + version + ", and the flags were measured on " + measured}
	}
	return flags, Fallback{}
}

func fileHash(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec,nolintlint // G703: the node beside the engine kiro-cli names
	if err != nil {
		return "", pathless.Error("cannot read kiro-cli's node", err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", pathless.Error("cannot read kiro-cli's node", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// nodeVersion runs node with no environment, so no NODE_OPTIONS can change or stop it.
func nodeVersion(node string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), nodeVersionBudget)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "--version") //nolint:gosec,nolintlint // G702: its hash is the wanted one
	cmd.Env = []string{}
	out, err := cmd.Output()
	if err != nil {
		return "", pathless.Error("kiro-cli's node does not tell its version", err)
	}
	version := strings.TrimSpace(string(out))
	if number, ok := strings.CutPrefix(version, "v"); !ok || strings.Trim(number, "0123456789.") != "" {
		return "", pathless.Error("kiro-cli's node does not tell its version", nil)
	}
	return version, nil
}

const hashLen = sha256.Size * 2

// NodeHash returns the sha256, in lowercase hex, of the Node.js that program, a kiro-cli executable, carries. kiro-cli
// keeps it right before the name KIRO_KAS_NODE_PATH; a program without it there is an error.
func NodeHash(program io.Reader) (string, error) {
	const chunk = 1 << 20
	needle := []byte(nodePathVar)
	keep := hashLen + len(needle)
	window := make([]byte, 0, keep+chunk)
	for {
		n, err := program.Read(window[len(window) : len(window)+chunk])
		window = window[:len(window)+n]
		if hash, ok := hashBefore(window, needle); ok {
			return hash, nil
		}
		if errors.Is(err, io.EOF) {
			return "", pathless.Error("the program holds no hash of its node", nil)
		}
		if err != nil {
			return "", pathless.Error("cannot read the program", err)
		}
		if len(window) > keep {
			window = window[:copy(window, window[len(window)-keep:])]
		}
	}
}

// hashBefore returns the hash right before the first needle that has one.
func hashBefore(window, needle []byte) (string, bool) {
	for from := 0; ; {
		i := bytes.Index(window[from:], needle)
		if i < 0 {
			return "", false
		}
		at := from + i
		if at >= hashLen && isHash(window[at-hashLen:at]) {
			return string(window[at-hashLen : at]), true
		}
		from = at + 1
	}
}

func isHash(b []byte) bool {
	return len(b) == hashLen && len(bytes.Trim(b, "0123456789abcdef")) == 0
}
