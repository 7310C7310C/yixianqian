package httpserver

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

func newObservabilityTestApp() *App {
	return &App{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// headerSnapshotRecorder snapshots headers at the first WriteHeader, before a
// real network flush. httptest.ResponseRecorder keeps accepting header writes
// after WriteHeader, so it cannot prove Server-Timing is set pre-flush.
type headerSnapshotRecorder struct {
	*httptest.ResponseRecorder
	atWriteHeader http.Header
}

func (w *headerSnapshotRecorder) WriteHeader(code int) {
	if w.atWriteHeader == nil {
		w.atWriteHeader = w.Header().Clone()
	}
	w.ResponseRecorder.WriteHeader(code)
}

// app;dur=<milliseconds with one decimal>, e.g. app;dur=0.4
var serverTimingPattern = regexp.MustCompile(`^app;dur=[0-9]+\.[0-9]$`)

func requireServerTiming(t *testing.T, header http.Header) {
	t.Helper()
	got := header.Get("Server-Timing")
	if !serverTimingPattern.MatchString(got) {
		t.Fatalf("Server-Timing = %q, want app;dur=<ms with 1 decimal>", got)
	}
}

func TestServerTimingOnImplicitWrite(t *testing.T) {
	app := newObservabilityTestApp()
	h := app.withLogging(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	requireServerTiming(t, rec.Header())
	if body := rec.Body.String(); body != "ok" {
		t.Fatalf("body = %q, want ok", body)
	}
}

func TestServerTimingOnNotModifiedPreservesStatus(t *testing.T) {
	app := newObservabilityTestApp()
	h := app.withLogging(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"etag-1"`)
		w.WriteHeader(http.StatusNotModified)
	}))

	rec := &headerSnapshotRecorder{ResponseRecorder: httptest.NewRecorder()}
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/static/app.min.js", nil))

	if rec.Code != http.StatusNotModified {
		t.Fatalf("status = %d, want 304", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("304 body = %q, want empty", rec.Body.String())
	}
	if got := rec.Header().Get("ETag"); got != `"etag-1"` {
		t.Fatalf("ETag = %q", got)
	}
	requireServerTiming(t, rec.atWriteHeader)
}

func TestServerTimingOnEmptyResponse(t *testing.T) {
	app := newObservabilityTestApp()
	h := app.withLogging(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	requireServerTiming(t, rec.Header())
}

// SSE depends on http.ResponseController being able to reach the real
// connection through the logging writer's Unwrap. The timing header must be
// present by the first WriteHeader, i.e. before the first flush.
func TestStatusWriterKeepsStreamingPath(t *testing.T) {
	app := newObservabilityTestApp()
	h := app.withLogging(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache, no-transform")
		w.WriteHeader(http.StatusOK)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush through Unwrap: %v", err)
		}
		_, _ = io.WriteString(w, "data: 1\n\n")
	}))

	rec := &headerSnapshotRecorder{ResponseRecorder: httptest.NewRecorder()}
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/legacy/api/notifications/stream", nil))

	if !rec.Flushed {
		t.Fatal("underlying writer was not flushed")
	}
	if got := rec.Header().Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q", got)
	}
	requireServerTiming(t, rec.atWriteHeader)
}

func TestRouteMetricsUseServeMuxPattern(t *testing.T) {
	app := newObservabilityTestApp()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /things/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})
	// production innermost wiring: withReadCacheEpoch installs withRouteMetrics.
	h := app.withLogging(app.withReadCacheEpoch(mux))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/things/42", nil))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rec.Code)
	}

	samples := app.routeMetrics.snapshot()
	if len(samples) != 1 {
		t.Fatalf("route samples = %+v, want exactly one", samples)
	}
	sample := samples[0]
	if sample.route != "/things/{id}" {
		t.Fatalf("route = %q, want /things/{id} (method prefix stripped)", sample.route)
	}
	if got := sample.counts[routeStatusClassIndex(http.StatusCreated)]; got != 1 {
		t.Fatalf("2xx count = %d, want 1", got)
	}
	if sample.observations != 1 {
		t.Fatalf("duration count = %d, want 1", sample.observations)
	}
	if sample.sumSecond <= 0 || sample.maxSecond <= 0 {
		t.Fatalf("duration sum/max = %v/%v, want > 0", sample.sumSecond, sample.maxSecond)
	}
}

func TestRouteMetricsOnWritePath(t *testing.T) {
	app := newObservabilityTestApp()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /things/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	h := app.withLogging(app.withReadCacheEpoch(mux))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/things/7", nil))

	samples := app.routeMetrics.snapshot()
	if len(samples) != 1 || samples[0].route != "/things/{id}" {
		t.Fatalf("route samples = %+v, want /things/{id}", samples)
	}
	if got := samples[0].counts[routeStatusClassIndex(http.StatusOK)]; got != 1 {
		t.Fatalf("2xx count = %d, want 1", got)
	}
}

func TestRouteMetricsFallbackNormalizesUnyieldedPath(t *testing.T) {
	app := newObservabilityTestApp()
	// A session gate short-circuits before the mux: no pattern, so the
	// normalized path must keep IDs out of the label.
	h := app.withLogging(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "denied", http.StatusForbidden)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/legacy/api/messages/98765/report", nil))

	samples := app.routeMetrics.snapshot()
	if len(samples) != 1 {
		t.Fatalf("route samples = %+v, want one", samples)
	}
	if samples[0].route != "/legacy/api/messages/:id/report" {
		t.Fatalf("route = %q, want /legacy/api/messages/:id/report", samples[0].route)
	}
	if got := samples[0].counts[routeStatusClassIndex(http.StatusForbidden)]; got != 1 {
		t.Fatalf("4xx count = %d, want 1", got)
	}
}

// End-to-end through the real Handler(): withSession copies the request, so
// this guards that the route observer survives that copy and that /metrics
// answers with Server-Timing.
func TestHandlerRouteMetricsEndToEnd(t *testing.T) {
	app := newObservabilityTestApp()
	h := app.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%.200q", rec.Code, rec.Body.String())
	}
	requireServerTiming(t, rec.Header())

	samples := app.routeMetrics.snapshot()
	if len(samples) != 1 || samples[0].route != "/metrics" {
		t.Fatalf("route samples = %+v, want /metrics", samples)
	}
	if got := samples[0].counts[routeStatusClassIndex(http.StatusOK)]; got != 1 {
		t.Fatalf("2xx count = %d, want 1", got)
	}
}

func TestRouteStatusClassIndex(t *testing.T) {
	cases := map[int]string{
		0:   "1xx",
		100: "1xx",
		200: "2xx",
		204: "2xx",
		301: "3xx",
		304: "3xx",
		404: "4xx",
		503: "5xx",
	}
	for code, want := range cases {
		if got := routeStatusClasses[routeStatusClassIndex(code)]; got != want {
			t.Errorf("status %d class = %q, want %q", code, got, want)
		}
	}
}

func TestNormalizeRoutePath(t *testing.T) {
	cases := map[string]string{
		"":           "/",
		"/":          "/",
		"/v2":        "/v2",
		"/cards":     "/cards",
		"/media/123": "/media/:id",
		"/media/7f3d9c2a-1b2c-3d4e-5f60-718293a4b5c6":          "/media/:id",
		"/legacy/api/messages/507f1f77bcf86cd799439011/report": "/legacy/api/messages/:id/report",
		"/static/app.min.js":                                   "/static/app.min.js",
		"/users/abc@example.com":                               "/users/:id",
		"/verylongsegmentverylongsegmentverylong":              "/:id",
	}
	for in, want := range cases {
		if got := normalizeRoutePath(in); got != want {
			t.Errorf("normalizeRoutePath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRouteMetricsCapsDistinctRoutes(t *testing.T) {
	var m routeMetrics
	const overflow = 7
	for i := 0; i < routeMetricMaxRoutes+overflow; i++ {
		m.record(fmt.Sprintf("/probe/%d", i), http.StatusNotFound, time.Millisecond)
	}

	samples := m.snapshot()
	if len(samples) != routeMetricMaxRoutes+1 {
		t.Fatalf("distinct routes = %d, want %d (cap + other)", len(samples), routeMetricMaxRoutes+1)
	}
	var other *routeMetricSample
	for i := range samples {
		if samples[i].route == routeMetricOther {
			other = &samples[i]
		}
	}
	if other == nil {
		t.Fatal(`route="other" overflow bucket missing`)
	}
	if other.observations != overflow {
		t.Fatalf("other count = %d, want %d", other.observations, overflow)
	}
	if got := other.counts[routeStatusClassIndex(http.StatusNotFound)]; got != overflow {
		t.Fatalf("other 4xx = %d, want %d", got, overflow)
	}
}

func TestMetricsExposeRouteSeries(t *testing.T) {
	app := &App{}
	app.routeMetrics.record("/things/{id}", http.StatusCreated, 1200*time.Microsecond)
	app.routeMetrics.record("/things/{id}", http.StatusNotFound, 3*time.Millisecond)
	app.routeMetrics.record("/a\"b", http.StatusOK, time.Millisecond)

	rec := httptest.NewRecorder()
	app.handleMetrics(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	t.Logf("metrics body:\n%s", body)

	for _, want := range []string{
		"# TYPE yxq_route_requests_total counter",
		`yxq_route_requests_total{route="/things/{id}",status="2xx"} 1`,
		`yxq_route_requests_total{route="/things/{id}",status="4xx"} 1`,
		`yxq_route_duration_seconds_sum{route="/things/{id}"} 0.0042`,
		`yxq_route_duration_seconds_count{route="/things/{id}"} 2`,
		`yxq_route_duration_seconds_max{route="/things/{id}"} 0.003`,
		`yxq_route_requests_total{route="/a\"b",status="2xx"} 1`,
		"yxq_http_requests_total 0",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics body missing %q", want)
		}
	}
}

func TestEscapeLabelValue(t *testing.T) {
	cases := map[string]string{
		"plain":       "plain",
		`/a"b`:        `/a\"b`,
		`/a\b`:        `/a\\b`,
		"/a\nb":       `/a\nb`,
		"/media/{id}": "/media/{id}",
	}
	for in, want := range cases {
		if got := escapeLabelValue(in); got != want {
			t.Errorf("escapeLabelValue(%q) = %q, want %q", in, got, want)
		}
	}
}

// The public application mux must never expose pprof; the optional listener is
// a separate server in cmd/server. A profile endpoint would return 200.
func TestMainMuxDoesNotExposePprof(t *testing.T) {
	app := newObservabilityTestApp()
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil))
	if rec.Code == http.StatusOK {
		t.Fatalf("public mux served /debug/pprof/ with 200")
	}
	if strings.Contains(rec.Body.String(), "goroutine profile") {
		t.Fatalf("public mux returned pprof body")
	}
}
