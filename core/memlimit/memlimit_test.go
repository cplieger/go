package memlimit

import (
	"math"
	"runtime"
	"runtime/debug"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cplieger/go/core/slogx/capture"
)

func files(all map[string]string) fstest.MapFS {
	out := fstest.MapFS{}
	for name, text := range all {
		out[name] = &fstest.MapFile{Data: []byte(text)}
	}
	return out
}

func TestOfContainer(t *testing.T) {
	const v1 = "12:pids:/docker/a1\n5:memory:/docker/a1\n1:name=systemd:/docker/a1\n"
	for name, c := range map[string]struct {
		files map[string]string
		want  int64
	}{
		"version 2, as a container sees itself": {map[string]string{"proc/self/cgroup": "0::/\n", "sys/fs/cgroup/memory.max": "268435456\n"}, 256 << 20},
		"version 2, without a limit":            {map[string]string{"proc/self/cgroup": "0::/\n", "sys/fs/cgroup/memory.max": "max\n"}, 0},
		"version 2, the host's groups": {map[string]string{
			"proc/self/cgroup": "0::/system.slice/app\n", "sys/fs/cgroup/system.slice/app/memory.max": "max\n", "sys/fs/cgroup/system.slice/memory.max": "1000\n",
		}, 1000},
		"version 2, the smaller of two": {map[string]string{
			"proc/self/cgroup": "0::/a/b\n", "sys/fs/cgroup/a/b/memory.max": "3000\n", "sys/fs/cgroup/a/memory.max": "2000\n",
		}, 2000},
		"version 1, as a container sees itself": {map[string]string{"proc/self/cgroup": v1, "sys/fs/cgroup/memory/memory.limit_in_bytes": "1000\n"}, 1000},
		"version 1, without a limit":            {map[string]string{"proc/self/cgroup": v1, "sys/fs/cgroup/memory/memory.limit_in_bytes": "9223372036854771712\n"}, 0},
		"no groups at all":                      {nil, 0},
		"a file that says something else":       {map[string]string{"proc/self/cgroup": "0::/\nnonsense\n", "sys/fs/cgroup/memory.max": "-5\n"}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			if got := ofContainer(files(c.files)); got != c.want {
				t.Errorf("ofContainer = %d, want %d", got, c.want)
			}
		})
	}
}

func TestGoal(t *testing.T) {
	for _, c := range []struct { // in MiB
		memory int64
		share  float64
		beside int64
		want   int64
	}{
		{1000, 0, 0, 900},
		{1000, 0, 100, 800},
		{1000, 0, -5, 900},
		{256, 0, 0, 224},
		{256, 0, 200, 56}, // a quarter of what it has without Beside
		{4096, 0.25, 0, 1024},
		{4096, 0.25, 24, 1000},
		{1000, 1.5, 0, 900},
		{1000, -1, 0, 900},
		{0, 0.5, 100, 0},
		{64, 0, 0, 32},
		{63, 0, 0, 0}, // the next ones would leave Go less than its own upkeep
		{40, 0, 0, 0},
		{32, 0, 0, 0},
		{128, 0.25, 0, 32},
		{100, 0.25, 0, 0},
		{128, 0, 92, 0},
	} {
		if got := goal(c.memory<<20, c.share, c.beside<<20) >> 20; got != c.want {
			t.Errorf("of %d MiB, share %v, with %d beside, Go gets %d, want %d", c.memory, c.share, c.beside, got, c.want)
		}
	}
}

func TestSet_GoesOwnSettingWins(t *testing.T) {
	before := debug.SetMemoryLimit(-1)
	t.Setenv(variable, "off")
	if got := Set(Config{}); got != 0 || debug.SetMemoryLimit(-1) != before {
		t.Errorf("Set = %d, and the limit is %d, before %d", got, debug.SetMemoryLimit(-1), before)
	}
}

// One line, however often Go collects, and none while there is room.
func TestWatch(t *testing.T) {
	const line = "memlimit.limit.near"
	for name, c := range map[string]struct {
		limit int64
		want  int
	}{"no room": {1, 1}, "room": {math.MaxInt64, 0}} {
		t.Run(name, func(t *testing.T) {
			log, rec := capture.New()
			watch(log, c.limit)
			for range 5 {
				runtime.GC()
				time.Sleep(10 * time.Millisecond) // the cleanup runs in a goroutine of the runtime
			}
			if got := rec.Count(line); got != c.want {
				t.Errorf("%d lines after five collections, want %d", got, c.want)
			}
		})
	}
}
