// Package kirocli reads kiro-cli's on-disk session store and finds its data and runtime directories.
//
// A session id comes from a file or a request, so it is untrusted until [ParseSessionID] admits it. A [SessionID] is
// the only form of an id any function here joins into a path, and its zero value is refused, so no unchecked id
// reaches the file system through this package.
//
// The store's layout is
//
//	<kiro home>/sessions/<bucket>/sess_<id>/session.json
//	<kiro home>/sessions/<bucket>/workflows/<workflow id>/workflow-state.json
//	<kiro home>/sessions/cli/
//
// where a bucket is one directory per workspace and cli holds sidecar files. [SessionDirs] finds a session in every
// bucket and returns an error for anything it cannot confirm absent, a link included. [ReadSessionRecord] reads a
// session's record, refusing a linked session directory and a linked or non-regular session.json; it does not check
// the bucket.
//
// [Env] resolves kiro-cli's data directory and its runtime root on Linux, in the order kiro-cli tries them.
//
// The launch subpackage runs kiro-cli's engine with faster Node.js flags.
//
// Every error carries a fixed reason and at most an errno, never a path or an id, so a log line cannot leak either.
package kirocli
