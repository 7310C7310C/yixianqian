package httpserver

import (
	"context"
	"net/http"
	"strings"
	"time"
)

// Route-level observability. The timing start and the status writer live in
// withLogging (outermost timing point); the ServeMux pattern is only known
// after the mux matched, on the *copy* of the request that withSession built
// with r.WithContext. A wrapper outside the mux therefore cannot read
// r.Pattern, so withLogging publishes a per-request handle in the context and
// withRouteMetrics fills it in right after the mux returns. No product
// behavior depends on this file.

// routeObservation carries the matched ServeMux pattern from the innermost
// wrapper up to withLogging. It is written and read on the request goroutine
// only, so no synchronization is needed.
type routeObservation struct {
	pattern string
}

type routeObservationKey struct{}

func withRouteObservation(ctx context.Context, obs *routeObservation) context.Context {
	return context.WithValue(ctx, routeObservationKey{}, obs)
}

func routeObservationFrom(ctx context.Context) *routeObservation {
	obs, _ := ctx.Value(routeObservationKey{}).(*routeObservation)
	return obs
}

// withRouteMetrics must sit directly around the mux: r.Pattern is set only by
// ServeMux.ServeHTTP. It records nothing itself, it just hands the pattern to
// withLogging, which owns the request timer and status.
func (a *App) withRouteMetrics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		obs := routeObservationFrom(r.Context())
		if obs != nil {
			// defer so a panicking handler still reports its route.
			defer func() { obs.pattern = r.Pattern }()
		}
		next.ServeHTTP(w, r)
	})
}

// observeRoute attributes one finished request to a bounded route label.
// Session gates and recovered panics never reach the mux, so they fall back
// to the normalized path instead of an empty label.
func (a *App) observeRoute(obs *routeObservation, path string, status int, d time.Duration) {
	pattern := ""
	if obs != nil {
		pattern = obs.pattern
	}
	a.routeMetrics.record(routeName(pattern, path), status, d)
}

// routeName prefers the ServeMux pattern (already normalized by the mux, e.g.
// "/media/{id}") and drops its method prefix so GET/POST share one series.
func routeName(pattern, path string) string {
	pattern = strings.TrimSpace(pattern)
	if pattern != "" {
		if _, rest, ok := strings.Cut(pattern, " "); ok {
			pattern = strings.TrimSpace(rest)
		}
		if pattern != "" {
			return pattern
		}
	}
	return normalizeRoutePath(path)
}

// normalizeRoutePath is the fallback for requests that never reached the mux
// (auth/password/ID-card gates, panics). Numeric and ID-looking segments
// collapse to ":id" so anonymous probes cannot grow the route label set.
func normalizeRoutePath(path string) string {
	if path == "" || path[0] != '/' {
		return "/"
	}
	segments := strings.Split(path, "/")
	for i, seg := range segments {
		if dynamicPathSegment(seg) {
			segments[i] = ":id"
		}
	}
	return strings.Join(segments, "/")
}

// dynamicPathSegment reports whether one path segment looks like an ID rather
// than a stable route word. Pure digits always collapse; long or mostly
// numeric segments (UUIDs, hex IDs, slugs) collapse too; ordinary words such
// as "cards" or "v2" stay readable. Non-URL-safe bytes collapse defensively.
func dynamicPathSegment(seg string) bool {
	if seg == "" {
		return false
	}
	digits := 0
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		switch {
		case c >= '0' && c <= '9':
			digits++
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '-', c == '_', c == '.':
		default:
			return true
		}
	}
	if digits == len(seg) || len(seg) >= 32 {
		return true
	}
	return digits >= 4 && digits*4 >= len(seg)
}
