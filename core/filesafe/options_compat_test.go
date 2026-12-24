package filesafe_test

import "github.com/cplieger/go/core/filesafe"

// v120Option is the method set filesafe.Option exposed in v1.2.0: an Option
// embedded WriteOption, SweepOption and PrivateDirOption and nothing else. A
// downstream interface that embedded those three was assignable to
// filesafe.Option, and must stay so.
type v120Option interface {
	filesafe.WriteOption
	filesafe.SweepOption
	filesafe.PrivateDirOption
}

// This conversion compiles only while filesafe.Option has no method beyond
// the three v120Option embeds. Adding a fourth (an applySyncDir for a wider
// SyncDirOption, say) breaks the assignment a v1.2.0 consumer relied on, and
// this file stops compiling. WithLogger returns an Option, so it is one
// witness that the set is still inhabited.
var (
	_            = func(o v120Option) filesafe.Option { return o }
	_ v120Option = filesafe.WithLogger(nil)
)
