package httpserver

import (
	"fmt"
	"io"
	"net/http"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// routeMetricMaxRoutes bounds the route label set. Requests for a pattern
	// that would be the 257th are folded into route="other", so scanners or
	// one-off paths cannot grow /metrics without bound.
	routeMetricMaxRoutes = 256
	routeMetricOther     = "other"
	// routeStatusClassCount covers 1xx-5xx.
	routeStatusClassCount = 5
)

var routeStatusClasses = [routeStatusClassCount]string{"1xx", "2xx", "3xx", "4xx", "5xx"}

func routeStatusClassIndex(code int) int {
	switch {
	case code >= 500:
		return 4
	case code >= 400:
		return 3
	case code >= 300:
		return 2
	case code >= 200:
		return 1
	default:
		return 0
	}
}

// routeStat aggregates one route label. Atomics keep recording lock-free after
// the registry lookup.
type routeStat struct {
	requests     [routeStatusClassCount]atomic.Int64
	observations atomic.Int64
	sumNanos     atomic.Int64
	maxNanos     atomic.Int64
}

func (s *routeStat) record(code int, d time.Duration) {
	s.requests[routeStatusClassIndex(code)].Add(1)
	s.observations.Add(1)
	ns := d.Nanoseconds()
	s.sumNanos.Add(ns)
	for {
		old := s.maxNanos.Load()
		if ns <= old || s.maxNanos.CompareAndSwap(old, ns) {
			return
		}
	}
}

// routeMetrics is the zero-value-usable registry held by App. Its mutex only
// guards map insertion/lookup; recording is atomic.
type routeMetrics struct {
	mu    sync.Mutex
	stats map[string]*routeStat
}

func (m *routeMetrics) record(route string, code int, d time.Duration) {
	m.mu.Lock()
	stat := m.stats[route]
	if stat == nil {
		if m.stats == nil {
			m.stats = make(map[string]*routeStat, 32)
		}
		if len(m.stats) >= routeMetricMaxRoutes {
			route = routeMetricOther
			stat = m.stats[route]
		}
		if stat == nil {
			stat = &routeStat{}
			m.stats[route] = stat
		}
	}
	m.mu.Unlock()
	stat.record(code, d)
}

type routeMetricSample struct {
	route        string
	counts       [routeStatusClassCount]int64
	observations int64
	sumSecond    float64
	maxSecond    float64
}

// snapshot copies the registry and sorts by route for deterministic /metrics
// output (scrapers do not care, humans diffing curl output do).
func (m *routeMetrics) snapshot() []routeMetricSample {
	m.mu.Lock()
	stats := make(map[string]*routeStat, len(m.stats))
	routes := make([]string, 0, len(m.stats))
	for route, stat := range m.stats {
		routes = append(routes, route)
		stats[route] = stat
	}
	m.mu.Unlock()

	sort.Strings(routes)
	out := make([]routeMetricSample, 0, len(routes))
	for _, route := range routes {
		stat := stats[route]
		sample := routeMetricSample{
			route:        route,
			observations: stat.observations.Load(),
			sumSecond:    float64(stat.sumNanos.Load()) / float64(time.Second),
			maxSecond:    float64(stat.maxNanos.Load()) / float64(time.Second),
		}
		for i := 0; i < routeStatusClassCount; i++ {
			sample.counts[i] = stat.requests[i].Load()
		}
		out = append(out, sample)
	}
	return out
}

func (a *App) writeRouteMetrics(w io.Writer) {
	samples := a.routeMetrics.snapshot()
	fmt.Fprintf(w, "# HELP yxq_route_requests_total HTTP requests by matched route pattern and status class.\n")
	fmt.Fprintf(w, "# TYPE yxq_route_requests_total counter\n")
	for _, sample := range samples {
		for i, class := range routeStatusClasses {
			if sample.counts[i] == 0 {
				continue
			}
			fmt.Fprintf(w, "yxq_route_requests_total{route=\"%s\",status=\"%s\"} %d\n",
				escapeLabelValue(sample.route), class, sample.counts[i])
		}
	}
	fmt.Fprintf(w, "# HELP yxq_route_duration_seconds Request duration by matched route pattern (summary without quantiles).\n")
	fmt.Fprintf(w, "# TYPE yxq_route_duration_seconds summary\n")
	for _, sample := range samples {
		route := escapeLabelValue(sample.route)
		fmt.Fprintf(w, "yxq_route_duration_seconds_sum{route=\"%s\"} %s\n", route, formatSeconds(sample.sumSecond))
		fmt.Fprintf(w, "yxq_route_duration_seconds_count{route=\"%s\"} %d\n", route, sample.observations)
		fmt.Fprintf(w, "yxq_route_duration_seconds_max{route=\"%s\"} %s\n", route, formatSeconds(sample.maxSecond))
	}
}

func formatSeconds(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// escapeLabelValue applies the Prometheus text-format escaping rules for label
// values: backslash, double quote and newline.
func escapeLabelValue(v string) string {
	if !strings.ContainsAny(v, "\\\"\n") {
		return v
	}
	var b strings.Builder
	b.Grow(len(v) + 8)
	for i := 0; i < len(v); i++ {
		switch v[i] {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteByte(v[i])
		}
	}
	return b.String()
}

// handleMetrics is intentionally dependency-free: a small Prometheus text
// exposition of the counters the process already keeps. Nginx only exposes
// /metrics to localhost, so it is not a public fingerprint.
func (a *App) handleMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	fmt.Fprintf(w, "# HELP yxq_http_requests_total HTTP requests handled.\n")
	fmt.Fprintf(w, "# TYPE yxq_http_requests_total counter\n")
	fmt.Fprintf(w, "yxq_http_requests_total %d\n", a.metricRequests.Load())
	fmt.Fprintf(w, "# HELP yxq_http_4xx_total HTTP 4xx responses.\n")
	fmt.Fprintf(w, "# TYPE yxq_http_4xx_total counter\n")
	fmt.Fprintf(w, "yxq_http_4xx_total %d\n", a.metric4xx.Load())
	fmt.Fprintf(w, "# HELP yxq_http_5xx_total HTTP 5xx responses.\n")
	fmt.Fprintf(w, "# TYPE yxq_http_5xx_total counter\n")
	fmt.Fprintf(w, "yxq_http_5xx_total %d\n", a.metric5xx.Load())
	fmt.Fprintf(w, "# HELP yxq_sse_connections_active Active notification SSE connections.\n")
	fmt.Fprintf(w, "# TYPE yxq_sse_connections_active gauge\n")
	fmt.Fprintf(w, "yxq_sse_connections_active %d\n", a.metricSSE.Load())
	fmt.Fprintf(w, "# HELP yxq_thumb_cache_hits_total Thumbnail disk-cache hits.\n")
	fmt.Fprintf(w, "# TYPE yxq_thumb_cache_hits_total counter\n")
	fmt.Fprintf(w, "yxq_thumb_cache_hits_total %d\n", a.thumbCacheHits.Load())
	fmt.Fprintf(w, "# HELP yxq_thumb_cache_misses_total Thumbnail disk-cache misses.\n")
	fmt.Fprintf(w, "# TYPE yxq_thumb_cache_misses_total counter\n")
	fmt.Fprintf(w, "yxq_thumb_cache_misses_total %d\n", a.thumbCacheMisses.Load())
	fmt.Fprintf(w, "# HELP yxq_goroutines Current goroutines.\n")
	fmt.Fprintf(w, "# TYPE yxq_goroutines gauge\n")
	fmt.Fprintf(w, "yxq_goroutines %d\n", runtime.NumGoroutine())
	fmt.Fprintf(w, "# HELP yxq_memory_alloc_bytes Current Go heap allocation.\n")
	fmt.Fprintf(w, "# TYPE yxq_memory_alloc_bytes gauge\n")
	fmt.Fprintf(w, "yxq_memory_alloc_bytes %d\n", mem.Alloc)
	a.writeRouteMetrics(w)
}
