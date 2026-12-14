package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// pprof is opt-in: an empty PPROF_ADDR (the config default) must not create a
// listener or a server at all.
func TestNewPprofServerDisabledByDefault(t *testing.T) {
	if srv := newPprofServer("", testLogger()); srv != nil {
		t.Fatalf("newPprofServer(\"\") = %#v, want nil", srv)
	}
}

func TestPprofHandlerServesProfiles(t *testing.T) {
	ts := httptest.NewServer(pprofHandler())
	defer ts.Close()

	for _, path := range []string{"/debug/pprof/", "/debug/pprof/goroutine?debug=1"} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			t.Fatalf("GET %s: read body: %v", path, readErr)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, resp.StatusCode)
		}
		if !strings.Contains(string(body), "goroutine") {
			t.Fatalf("GET %s body does not look like a pprof profile: %.120q", path, body)
		}
	}
}

// The optional listener must actually bind, serve pprof and stop on Shutdown
// (run() relies on that for ctx cancellation).
func TestPprofServerStartsAndShutsDown(t *testing.T) {
	srv := newPprofServer("127.0.0.1:0", testLogger())
	if srv == nil {
		t.Fatal("newPprofServer returned nil for a loopback address")
	}
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	resp, err := http.Get("http://" + ln.Addr().String() + "/debug/pprof/cmdline")
	if err != nil {
		t.Fatalf("GET /debug/pprof/cmdline: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("serve returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("pprof listener did not stop after Shutdown")
	}
}
