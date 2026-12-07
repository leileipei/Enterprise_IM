package httpserver

import (
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"time"
)

// metricsProcessStart anchors im_uptime_seconds. Package initialization runs at
// process start, before any request is handled.
var metricsProcessStart = time.Now()

// HandlerWithMetrics serves a Prometheus text-format /metrics endpoint when
// enabled. This is operational observability, never a business grant: it
// exposes only process and runtime counters — no request contents, identities,
// tokens, or tenant data. When disabled the route is not registered and a
// request to /metrics falls through to the router's 404 (fail-closed default,
// invariant 4). Runtime memory statistics use runtime.ReadMemStats, which
// briefly stops the world; scrape infrequently (the endpoint is intended for
// periodic scrapes, not per-request use).
func HandlerWithMetrics(next http.Handler, enabled bool) http.Handler {
	if !enabled {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/metrics" {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		writeMetrics(w)
	})
}

func writeMetrics(w io.Writer) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	uptime := time.Since(metricsProcessStart).Seconds()
	gauge := func(name, help string, value string) {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n%s %s\n", name, help, name, name, value)
	}
	gauge("im_up", "Process is up.", "1")
	gauge("im_uptime_seconds", "Process uptime in seconds.", strconv.FormatFloat(uptime, 'f', -1, 64))
	gauge("go_goroutines", "Number of goroutines that currently exist.", strconv.Itoa(runtime.NumGoroutine()))
	gauge("go_memstats_heap_alloc_bytes", "Heap bytes allocated and not yet freed.", strconv.FormatUint(ms.HeapAlloc, 10))
	gauge("go_memstats_heap_inuse_bytes", "Heap bytes in use by the heap allocator.", strconv.FormatUint(ms.HeapInuse, 10))
	gauge("go_memstats_sys_bytes", "Total bytes of memory obtained from the OS.", strconv.FormatUint(ms.Sys, 10))
}