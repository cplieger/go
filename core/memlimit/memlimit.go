// Package memlimit tells Go how much memory the app's container has.
//
// Go counts the processors of its container by itself, and not the memory. It collects
// garbage once the heap has doubled, so an app with 150 MiB in use grows to 300, and in a
// container of 256 MiB the kernel kills it although half of that is garbage. With the limit
// known, Go collects sooner instead.
package memlimit

import (
	"errors"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Config says what [Set] has to know. The zero value is right for most apps.
type Config struct {
	// Logger gets the lines; nil means slog.Default at the time of each.
	Logger *slog.Logger
	// Share is the part of the container's memory that is for this program's Go, such as 0.25
	// for an app that starts large programs beside itself. 0 is all of it, less a tenth or
	// 32 MiB for what is not Go's, whichever is more.
	Share float64
	// Beside is what else in this container needs its own memory, in bytes and as measured, such
	// as a small program that the app starts, or SQLite, whose memory Go does not see. 0 when
	// nobody can say.
	Beside int64
}

// variable is Go's own setting, which stands above the container's limit.
const variable = "GOMEMLIMIT"

// Set gives Go its part of the memory of the app's container as a soft limit, c.Share of it
// less c.Beside, and a quarter of its share at least. It returns the limit in bytes. It returns
// 0 and changes nothing when the container has no limit, when Go's part is below 32 MiB, or
// when GOMEMLIMIT is set. Call it once, first thing in main.
//
// A soft limit never stops the app. When what it has in use comes close to the limit, Go
// collects all the time and the app gets slow, so one line in the log says then that the
// container needs more.
func Set(c Config) int64 {
	if os.Getenv(variable) != "" {
		return 0
	}
	limit := goal(Container(), c.Share, c.Beside)
	if limit == 0 {
		return 0
	}
	debug.SetMemoryLimit(limit)
	watch(c.Logger, limit)
	return limit
}

// notGos is what an app needs at least that Go does not count: its own program, and what
// SQLite maps.
const notGos = 32 << 20

// leastGo is the smallest limit. Go's own upkeep takes several MiB of it, so with less a small
// program would clean up all the time that never comes near the container's limit without one.
const leastGo = 32 << 20

// goal is Go's part of a container's memory, 0 for none: in a container without a limit, and
// where the part is below leastGo.
func goal(memory int64, share float64, beside int64) int64 {
	part := max(memory-max(memory/10, notGos), 0)
	if share > 0 && share < 1 {
		part = int64(float64(memory) * share)
	}
	if part = max(part-max(beside, 0), part/4); part < leastGo {
		return 0
	}
	return part
}

// Container is the memory limit of the app's container in bytes, 0 for none.
func Container() int64 { return ofContainer(os.DirFS("/")) }

// noLimit is where version 1 of the control groups begins to mean none: the largest number
// of whole pages.
const noLimit = math.MaxInt64 &^ (1<<16 - 1)

// ofContainer is the smallest memory limit that binds this process, 0 for none.
func ofContainer(root fs.FS) int64 {
	groups, err := fs.ReadFile(root, "proc/self/cgroup")
	if err != nil {
		return 0
	}
	least := int64(0)
	for line := range strings.Lines(string(groups)) {
		parts := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(parts) != 3 {
			continue
		}
		switch {
		case parts[1] == "": // version 2
			least = smaller(least, ofGroup(root, "sys/fs/cgroup", parts[2], "memory.max"))
		case slices.Contains(strings.Split(parts[1], ","), "memory"):
			least = smaller(least, ofGroup(root, "sys/fs/cgroup/memory", parts[2], "memory.limit_in_bytes"))
		}
	}
	return least
}

// ofGroup is the smallest limit of a group and of those it lies in. A container sees its own
// group as the root, so the path of the host is not there.
func ofGroup(root fs.FS, base, group, file string) int64 {
	at, least := path.Clean("/"+group), int64(0)
	for {
		least = smaller(least, read(root, base+at+"/"+file))
		if at == "/" {
			return least
		}
		at = path.Dir(at)
	}
}

// smaller is the smaller of two limits, where 0 is none.
func smaller(a, b int64) int64 {
	if a == 0 || b != 0 && b < a {
		return b
	}
	return a
}

// read is a limit in bytes, 0 for a file without one.
func read(root fs.FS, name string) int64 {
	text, err := fs.ReadFile(root, path.Clean(name))
	if err != nil {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(text)), 10, 64) // "max" is no number
	if n >= noLimit || err != nil && !errors.Is(err, strconv.ErrRange) || n < 0 {
		return 0
	}
	return n
}

// watch says once that what is in use has come close to the limit. It looks after each
// collection, which a value that nobody holds tells of.
func watch(logger *slog.Logger, limit int64) {
	var once sync.Once
	var arm func()
	arm = func() {
		runtime.AddCleanup(new([16]byte), func(struct{}) {
			if used := inUse(); used > limit/5*4 {
				once.Do(func() { tell(logger, used, limit) })
				return
			}
			arm()
		}, struct{}{})
	}
	arm()
}

func inUse() int64 {
	live := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	metrics.Read(live)
	if live[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return int64(min(live[0].Value.Uint64(), math.MaxInt64)) //nolint:gosec // bounded in the same line
}

func tell(logger *slog.Logger, used, limit int64) {
	if logger == nil {
		logger = slog.Default()
	}
	logger.Warn("memlimit.limit.near", "used_bytes", used, "limit_bytes", limit,
		"detail", "give the container more memory, since the app gets slow this close to its limit")
}
