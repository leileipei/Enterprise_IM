package httpserver

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestMetricsDisabledIsFailClosed(t *testing.T) {
	// Disabled: the route is not registered, so /metrics falls through to the
	// router's 404 (invariant 4). Health probes are unaffected.
	h := HandlerWithMetrics(Handler(nil), false)
	for _, tc := range []struct{ method, path string; want int }{
		{"GET", "/metrics", http.StatusNotFound},
		{"POST", "/metrics", http.StatusNotFound},
		{"GET", "/health/live", http.StatusOK},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.want {
			t.Fatal("disabled metrics route", tc.method, tc.path, "got", w.Code, "want", tc.want)
		}
	}
}

func TestMetricsEnabledServesPrometheusFormat(t *testing.T) {
	h := HandlerWithMetrics(Handler(nil), true)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Code != http.StatusOK {
		t.Fatal("enabled /metrics status", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") || !strings.Contains(ct, "version=0.0.4") {
		t.Fatal("wrong content type", ct)
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("metrics response not private", w.Header())
	}
	body := w.Body.String()
	for _, want := range []string{"im_up", "im_uptime_seconds", "go_goroutines",
		"go_memstats_heap_alloc_bytes", "go_memstats_heap_inuse_bytes", "go_memstats_sys_bytes"} {
		if !strings.Contains(body, want+" ") {
			t.Fatal("missing metric", want)
		}
	}
	// Every emitted line must be a comment, blank, or "name value" with a
	// numeric value — a malformed line breaks Prometheus scrapes.
	for _, line := range strings.Split(body, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, " ")
		if !ok || name == "" {
			t.Fatal("malformed metrics line", line)
		}
		if _, err := strconv.ParseFloat(value, 64); err != nil {
			t.Fatal("non-numeric metric value", line)
		}
	}
}

func TestMetricsEnabledOnlyServesGETAndPassesRest(t *testing.T) {
	h := HandlerWithMetrics(Handler(nil), true)
	// Non-GET /metrics is not served by the decorator; it reaches the router,
	// which has no such route.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/metrics", nil))
	if w.Code != http.StatusNotFound {
		t.Fatal("POST /metrics should not be served", w.Code)
	}
	// Other paths pass through untouched (health probes keep working).
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/health/live", nil))
	if w.Code != http.StatusOK {
		t.Fatal("passthrough health probe broken", w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/me", nil))
	if w.Code != http.StatusNotFound {
		t.Fatal("passthrough business route changed", w.Code)
	}
}