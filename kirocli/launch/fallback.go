package launch

import "strings"

// Reason is why the engine runs without the launcher's flags, or not at all. Its text is stable, for a log field or a stored record.
type Reason string

const (
	// NodeUnverified means the node beside the engine cannot be read, or is not the one kiro-cli carries.
	NodeUnverified Reason = "node_unverified"
	// NodeVersion means nobody has measured the flags on that node's version, or it does not tell its version.
	NodeVersion Reason = "node_version"
	// LaunchConfig means the launcher cannot read its configuration, as after an update of the app it belongs to.
	LaunchConfig Reason = "launch_config"
	// NotStarted means the launcher started nothing: kiro-cli's command names no engine with a node beside it, or that
	// node does not start. kiro-cli then needs a start without the launcher.
	NotStarted Reason = "not_started"
)

// Fallback is a [Reason] with one line of detail that holds no path.
type Fallback struct {
	Reason Reason `json:"reason"`
	Detail string `json:"detail"`
}

// because builds a Fallback from one of this module's errors, which hold no path.
func because(r Reason, err error) Fallback {
	return Fallback{r, strings.TrimPrefix(err.Error(), "kirocli: ")}
}

const fallbackPrefix = "kiro-cli's launcher: "

// String is one line, for a stderr that [ParseFallback] reads.
func (f Fallback) String() string { return fallbackPrefix + string(f.Reason) + ": " + f.Detail }

// ParseFallback reads a line [Fallback.String] wrote, without its line break.
func ParseFallback(line string) (Fallback, bool) {
	rest, ok := strings.CutPrefix(line, fallbackPrefix)
	if !ok {
		return Fallback{}, false
	}
	reason, detail, ok := strings.Cut(rest, ": ")
	switch f := (Fallback{Reason(reason), detail}); f.Reason {
	case NodeUnverified, NodeVersion, LaunchConfig, NotStarted:
		return f, ok
	}
	return Fallback{}, false
}
