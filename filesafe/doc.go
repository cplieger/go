// Package filesafe provides crash-safe atomic file writes (temp, fsync,
// rename, then a directory fsync, or on Windows a flush of the published
// file, all through an *os.Root), bounded reads, regular-file opens,
// writability probes, stale-temp sweeps, flock leases, key and data checks by
// mode and access-control list, and a custody check, using only the standard
// library. A nil error from a write means the data reached its final path.
//
// A write without [WithMode] creates the file like [os.Create] and never
// chmods it. WithMode and the key checks ([CheckPrivateFile],
// [CheckPrivateDir]) refuse any access beyond the owner's; [WithDataMode] and
// the data checks ([CheckDataDir], [CheckDataFile]) refuse only a redirect and
// report reach as a [Reach]. [Trust.CheckCustody] runs on Linux.
// https://github.com/cplieger/go/tree/main/filesafe documents every guarantee.
package filesafe
