package measure

import (
	"bytes"
	"os"
	"runtime"
	"runtime/metrics"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var started = time.Now()

// process adds what every Go dashboard looks for about the process itself,
// under the names Prometheus' own library uses.
func process(page []byte) []byte {
	add := func(name, help, kind string, v float64) {
		page = line(head(page, name, help, kind), name, "", v)
	}
	add("process_start_time_seconds", "When the process started, in Unix seconds.", "gauge", float64(started.UnixMilli())/1000)
	add("go_goroutines", "Goroutines that exist.", "gauge", float64(runtime.NumGoroutine()))
	heap := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(heap)
	add("go_memstats_heap_alloc_bytes", "Memory the program's own data takes.", "gauge", float64(heap[0].Value.Uint64()))
	var used syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &used) == nil {
		add("process_cpu_seconds_total", "Processor time used.", "counter", float64(used.Utime.Nano()+used.Stime.Nano())/1e9)
	}
	if text, err := os.ReadFile("/proc/self/statm"); err == nil {
		if fields := bytes.Fields(text); len(fields) > 1 {
			if pages, err := strconv.ParseFloat(string(fields[1]), 64); err == nil {
				add("process_resident_memory_bytes", "Memory the process takes.", "gauge", pages*float64(os.Getpagesize()))
			}
		}
	}
	if open, err := os.ReadDir("/proc/self/fd"); err == nil {
		add("process_open_fds", "Open files and connections.", "gauge", float64(len(open)-1)) // without this folder
	}
	page = head(page, "go_info", "The Go version the program was built with.", "gauge")
	return line(page, "go_info", `version="`+strings.ReplaceAll(runtime.Version(), `"`, "")+`"`, 1)
}
