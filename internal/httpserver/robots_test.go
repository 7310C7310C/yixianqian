package httpserver

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRobotsTxtAnonymous(t *testing.T) {
	app := newLegacySocialTestApp(t)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/robots.txt", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("content-type = %q", got)
	}
	want := "User-agent: *\nDisallow: /app\nDisallow: /admin\nDisallow: /legacy/\nDisallow: /media/\nAllow: /\n"
	if got := rec.Body.String(); got != want {
		t.Fatalf("robots body = %q, want %q", got, want)
	}
	for i := 0; i < rec.Body.Len(); i++ {
		if rec.Body.Bytes()[i] >= 128 {
			t.Fatalf("robots.txt must be ASCII-only, byte %d at %d", rec.Body.Bytes()[i], i)
		}
	}
}
