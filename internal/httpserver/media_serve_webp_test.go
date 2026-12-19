package httpserver

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/7310C7310C/yixianqian/internal/media"
)

func webpTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x % 255), uint8(y % 255), 120, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 82}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// webpTestEncoder returns an available encoder backed by a shell script, so
// negotiation/upload tests do not depend on the real cwebp binary.
func webpTestEncoder(t *testing.T) *media.WebPEncoder {
	t.Helper()
	fixture := filepath.Join(t.TempDir(), "fixture.webp")
	if err := os.WriteFile(fixture, []byte("RIFF\x00\x00\x00\x00WEBPVP8 "), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "cwebp")
	script := fmt.Sprintf("#!/bin/sh\ncp '%s' \"${10}\"\n", fixture)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	enc := media.NewWebPEncoder(path, 80, 5*time.Second)
	if !enc.Available() {
		t.Fatal("fake cwebp not available")
	}
	return enc
}

func webpTestApp(t *testing.T, store media.Store, withWebP bool) *App {
	t.Helper()
	app := testMediaApp(store)
	app.webpMisses = newWebPMissCache(webpMissTTL, webpMissCap)
	if withWebP {
		app.webp = webpTestEncoder(t)
	}
	return app
}

func webpTestPut(t *testing.T, store *fakeStore, key string, data []byte, contentType string) {
	t.Helper()
	if err := store.Put(context.Background(), key, data, contentType); err != nil {
		t.Fatal(err)
	}
}

func webpTestHas(store *fakeStore, key string) ([]byte, string, bool) {
	store.mu.Lock()
	defer store.mu.Unlock()
	data, ok := store.objects[key]
	return data, store.types[key], ok
}

// webpBlockingStore blocks the final Put for one key and records when the
// delete path reaches its first R2 Remove. Both signals make the
// worker/delete interleaving observable without relying on cwebp timing.
type webpBlockingStore struct {
	*fakeStore
	blockKey     string
	putEntered   chan struct{}
	putRelease   chan struct{}
	putOnce      sync.Once
	removeCalled chan struct{}
	removeOnce   sync.Once
}

func newWebPBlockingStore(inner *fakeStore, blockKey string) *webpBlockingStore {
	return &webpBlockingStore{
		fakeStore:    inner,
		blockKey:     blockKey,
		putEntered:   make(chan struct{}),
		putRelease:   make(chan struct{}),
		removeCalled: make(chan struct{}),
	}
}

func (s *webpBlockingStore) Put(ctx context.Context, key string, data []byte, contentType string) error {
	if key == s.blockKey {
		s.putOnce.Do(func() { close(s.putEntered) })
		<-s.putRelease
	}
	return s.fakeStore.Put(ctx, key, data, contentType)
}

func (s *webpBlockingStore) Remove(ctx context.Context, key string) error {
	s.removeOnce.Do(func() { close(s.removeCalled) })
	return s.fakeStore.Remove(ctx, key)
}

func TestAcceptsWebP(t *testing.T) {
	cases := []struct {
		accept string
		want   bool
	}{
		{"", false},
		{"image/jpeg", false},
		{"image/webp", true},
		{"image/avif,image/webp,image/apng,*/*;q=0.8", true},
		{"text/html, image/webp;q=0.9", true},
		{"image/webp;q=0", false},
		{"image/webp;q=0.001", true},
		{"image/webp;q=bogus", false},
		{"*/*", false},
		{"image/*", false},
	}
	for _, tc := range cases {
		if got := acceptsWebP(tc.accept); got != tc.want {
			t.Fatalf("acceptsWebP(%q)=%v want %v", tc.accept, got, tc.want)
		}
	}
}

func TestServeThumbWebPNegotiation(t *testing.T) {
	store := newFakeStore()
	m := mediaObjectFixture("m1")
	jpegThumb := webpTestJPEG(t, 64, 64)
	m.ThumbSize = int64(len(jpegThumb))
	webpBytes := []byte("RIFF\x00\x00\x00\x00WEBPVP8 fake")
	webpTestPut(t, store, m.ThumbKey, jpegThumb, "image/jpeg")
	webpTestPut(t, store, media.WebPBaseKey(m.ThumbKey), webpBytes, "image/webp")
	app := webpTestApp(t, store, true)

	req := httptest.NewRequest(http.MethodGet, "/media/m1?size=thumb", nil)
	req.Header.Set("Accept", "image/avif,image/webp,*/*;q=0.8")
	rec := httptest.NewRecorder()
	app.serveMediaObject(rec, req, m, true)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), webpBytes) {
		t.Fatalf("webp status=%d body=%q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "image/webp" {
		t.Fatalf("content-type=%q", got)
	}
	if got := rec.Header().Get("ETag"); got != `"m1-thumb-webp"` {
		t.Fatalf("etag=%q", got)
	}
	if got := rec.Header().Get("Vary"); got != "Accept" {
		t.Fatalf("vary=%q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, max-age=86400, immutable" {
		t.Fatalf("cache-control=%q", got)
	}

	rec = httptest.NewRecorder()
	app.serveMediaObject(rec, httptest.NewRequest(http.MethodGet, "/media/m1?size=thumb", nil), m, true)
	if !bytes.Equal(rec.Body.Bytes(), jpegThumb) {
		t.Fatalf("jpeg fallback body mismatch")
	}
	if got := rec.Header().Get("Content-Type"); got != "image/jpeg" {
		t.Fatalf("jpeg content-type=%q", got)
	}
	if got := rec.Header().Get("ETag"); got != `"m1-thumb"` {
		t.Fatalf("jpeg etag=%q", got)
	}
	if got := rec.Header().Get("Vary"); got != "Accept" {
		t.Fatalf("jpeg vary=%q", got)
	}
}

func TestServeThumbWebP304IsPerFormat(t *testing.T) {
	store := newFakeStore()
	m := mediaObjectFixture("m1")
	jpegThumb := webpTestJPEG(t, 64, 64)
	m.ThumbSize = int64(len(jpegThumb))
	webpBytes := []byte("RIFF\x00\x00\x00\x00WEBPVP8 fake")
	webpTestPut(t, store, m.ThumbKey, jpegThumb, "image/jpeg")
	webpTestPut(t, store, media.WebPBaseKey(m.ThumbKey), webpBytes, "image/webp")
	app := webpTestApp(t, store, true)

	// 浏览器手里的 JPEG ETag 不能让 WebP 请求 304。
	req := httptest.NewRequest(http.MethodGet, "/media/m1?size=thumb", nil)
	req.Header.Set("Accept", "image/webp")
	req.Header.Set("If-None-Match", `"m1-thumb"`)
	rec := httptest.NewRecorder()
	app.serveMediaObject(rec, req, m, true)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/webp" {
		t.Fatalf("jpeg etag on webp request status=%d type=%q", rec.Code, rec.Header().Get("Content-Type"))
	}

	req = httptest.NewRequest(http.MethodGet, "/media/m1?size=thumb", nil)
	req.Header.Set("Accept", "image/webp")
	req.Header.Set("If-None-Match", `"m1-thumb-webp"`)
	rec = httptest.NewRecorder()
	app.serveMediaObject(rec, req, m, true)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("webp etag status=%d", rec.Code)
	}

	// JPEG 请求也不能被 WebP ETag 命中。
	req = httptest.NewRequest(http.MethodGet, "/media/m1?size=thumb", nil)
	req.Header.Set("If-None-Match", `"m1-thumb-webp"`)
	rec = httptest.NewRecorder()
	app.serveMediaObject(rec, req, m, true)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("webp etag on jpeg request status=%d type=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestServeThumbWebPNegativeCacheFallsBack(t *testing.T) {
	store := newFakeStore()
	m := mediaObjectFixture("m1")
	jpegThumb := webpTestJPEG(t, 64, 64)
	m.ThumbSize = int64(len(jpegThumb))
	webpTestPut(t, store, m.ThumbKey, jpegThumb, "image/jpeg")
	app := webpTestApp(t, store, true)

	req := httptest.NewRequest(http.MethodGet, "/media/m1?size=thumb", nil)
	req.Header.Set("Accept", "image/webp")
	rec := httptest.NewRecorder()
	app.serveMediaObject(rec, req, m, true)
	if got := rec.Header().Get("Content-Type"); got != "image/jpeg" {
		t.Fatalf("missing webp fallback type=%q", got)
	}
	webpKey := media.WebPBaseKey(m.ThumbKey)
	if !app.webpMisses.Missing(webpKey, time.Now()) {
		t.Fatal("confirmed miss was not negative cached")
	}

	// 对象后来补上了，但负缓存窗口内仍然走 JPEG（避免每次卡片都回源）。
	webpTestPut(t, store, webpKey, []byte("RIFF\x00\x00\x00\x00WEBPVP8 late"), "image/webp")
	rec = httptest.NewRecorder()
	app.serveMediaObject(rec, req, m, true)
	if got := rec.Header().Get("Content-Type"); got != "image/jpeg" {
		t.Fatalf("negative cache ignored, type=%q", got)
	}

	// 新进程（新负缓存）立即看到 WebP。
	fresh := webpTestApp(t, store, true)
	rec = httptest.NewRecorder()
	fresh.serveMediaObject(rec, req, m, true)
	if got := rec.Header().Get("Content-Type"); got != "image/webp" {
		t.Fatalf("fresh app type=%q", got)
	}
}

func TestServeThumbWebPDisabledKeepsLegacy(t *testing.T) {
	store := newFakeStore()
	m := mediaObjectFixture("m1")
	jpegThumb := webpTestJPEG(t, 64, 64)
	m.ThumbSize = int64(len(jpegThumb))
	webpTestPut(t, store, m.ThumbKey, jpegThumb, "image/jpeg")
	webpTestPut(t, store, media.WebPBaseKey(m.ThumbKey), []byte("RIFF\x00\x00\x00\x00WEBPVP8 x"), "image/webp")
	app := webpTestApp(t, store, false)

	req := httptest.NewRequest(http.MethodGet, "/media/m1?size=thumb", nil)
	req.Header.Set("Accept", "image/webp")
	rec := httptest.NewRecorder()
	app.serveMediaObject(rec, req, m, true)
	if rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("kill switch type=%q", rec.Header().Get("Content-Type"))
	}
	if got := rec.Header().Get("ETag"); got != `"m1-thumb"` {
		t.Fatalf("kill switch etag=%q", got)
	}
	if got := rec.Header().Get("Vary"); got != "" {
		t.Fatalf("kill switch must not add Vary, got %q", got)
	}
}

func TestServeThumbVariantWebPNegotiation(t *testing.T) {
	store := newFakeStore()
	m := mediaObjectFixture("m1")
	m.Width = 2000
	jpegThumb := webpTestJPEG(t, 64, 64)
	m.ThumbSize = int64(len(jpegThumb))
	webpTestPut(t, store, m.ThumbKey, jpegThumb, "image/jpeg")
	jpeg768 := webpTestJPEG(t, 96, 96)
	webpTestPut(t, store, thumbVariantKey(m.ThumbKey, 768), jpeg768, "image/jpeg")
	webp768 := []byte("RIFF\x00\x00\x00\x00WEBPVP8 w768")
	webpTestPut(t, store, media.WebPVariantKey(m.ThumbKey, 768), webp768, "image/webp")
	app := webpTestApp(t, store, true)

	// 请求 1024：1024 WebP 缺失时退到 768 WebP，而不是 JPEG。
	req := httptest.NewRequest(http.MethodGet, "/cards/photo/m1?size=thumb&w=1024", nil)
	req.Header.Set("Accept", "image/webp")
	rec := httptest.NewRecorder()
	app.serveThumbRequest(rec, req, m)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), webp768) {
		t.Fatalf("width webp status=%d body=%q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("ETag"); got != `"m1-thumb-768-webp"` {
		t.Fatalf("width webp etag=%q", got)
	}
	if got := rec.Header().Get("Vary"); got != "Accept" {
		t.Fatalf("width vary=%q", got)
	}

	// 不接受 WebP：使用 JPEG 768 变体与 JPEG ETag。
	rec = httptest.NewRecorder()
	app.serveThumbRequest(rec, httptest.NewRequest(http.MethodGet, "/cards/photo/m1?size=thumb&w=768", nil), m)
	if got := rec.Header().Get("ETag"); got != `"m1-thumb-768"` {
		t.Fatalf("width jpeg etag=%q", got)
	}
	if got := rec.Header().Get("Content-Type"); got != "image/jpeg" {
		t.Fatalf("width jpeg type=%q", got)
	}
}

func TestServeThumbVariantWebPMissKeepsRedirect(t *testing.T) {
	store := newFakeStore()
	m := mediaObjectFixture("m1")
	m.Width = 2000
	m.ThumbSize = 4
	webpTestPut(t, store, m.ThumbKey, []byte("jpeg"), "image/jpeg")
	app := webpTestApp(t, store, true)

	req := httptest.NewRequest(http.MethodGet, "/cards/photo/m1?size=thumb&w=768", nil)
	req.Header.Set("Accept", "image/webp")
	rec := httptest.NewRecorder()
	app.serveThumbRequest(rec, req, m)
	if rec.Code != http.StatusFound {
		t.Fatalf("status=%d want 302", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/cards/photo/m1?size=thumb" {
		t.Fatalf("location=%q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, max-age=86400" {
		t.Fatalf("redirect cache-control = %q, want private, max-age=86400", got)
	}
}

func TestServeMediaHeroWebPNegotiation(t *testing.T) {
	store := newFakeStore()
	m := mediaObjectFixture("m1")
	thumb := webpTestJPEG(t, 64, 64)
	m.ThumbSize = int64(len(thumb))
	webpTestPut(t, store, m.ThumbKey, thumb, "image/jpeg")
	heroWebP := []byte("RIFF\x00\x00\x00\x00WEBPVP8 hero")
	webpTestPut(t, store, media.WebPHeroKey(m.ThumbKey), heroWebP, "image/webp")
	app := webpTestApp(t, store, true)

	req := httptest.NewRequest(http.MethodGet, "/media/m1?size=hero", nil)
	req.Header.Set("Accept", "image/webp")
	rec := httptest.NewRecorder()
	app.serveMediaHero(rec, req, m)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), heroWebP) {
		t.Fatalf("hero webp status=%d body=%q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("ETag"); got != `"m1-hero-webp"` {
		t.Fatalf("hero webp etag=%q", got)
	}
	if got := rec.Header().Get("Content-Type"); got != "image/webp" {
		t.Fatalf("hero webp type=%q", got)
	}
	if got := rec.Header().Get("Vary"); got != "Accept" {
		t.Fatalf("hero vary=%q", got)
	}

	// JPEG hero 照旧由请求内缩放生成（老行为）。
	rec = httptest.NewRecorder()
	app.serveMediaHero(rec, httptest.NewRequest(http.MethodGet, "/media/m1?size=hero", nil), m)
	if rec.Header().Get("Content-Type") != "image/jpeg" || rec.Header().Get("ETag") != `"m1-hero"` {
		t.Fatalf("hero jpeg type=%q etag=%q", rec.Header().Get("Content-Type"), rec.Header().Get("ETag"))
	}
	if !bytes.HasPrefix(rec.Body.Bytes(), []byte{0xFF, 0xD8}) {
		t.Fatal("hero fallback is not a jpeg")
	}

	// 304 也按格式区分。
	req = httptest.NewRequest(http.MethodGet, "/media/m1?size=hero", nil)
	req.Header.Set("Accept", "image/webp")
	req.Header.Set("If-None-Match", `"m1-hero"`)
	rec = httptest.NewRecorder()
	app.serveMediaHero(rec, req, m)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/webp" {
		t.Fatalf("jpeg etag on hero webp status=%d type=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	req.Header.Set("If-None-Match", `"m1-hero-webp"`)
	rec = httptest.NewRecorder()
	app.serveMediaHero(rec, req, m)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("hero webp 304 status=%d", rec.Code)
	}
}

func TestServeMediaHeroWebPFallsBackToJPEG(t *testing.T) {
	store := newFakeStore()
	m := mediaObjectFixture("m1")
	thumb := webpTestJPEG(t, 64, 64)
	m.ThumbSize = int64(len(thumb))
	webpTestPut(t, store, m.ThumbKey, thumb, "image/jpeg")
	app := webpTestApp(t, store, true)

	req := httptest.NewRequest(http.MethodGet, "/media/m1?size=hero", nil)
	req.Header.Set("Accept", "image/webp")
	rec := httptest.NewRecorder()
	app.serveMediaHero(rec, req, m)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("missing hero webp status=%d type=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if got := rec.Header().Get("ETag"); got != `"m1-hero"` {
		t.Fatalf("hero fallback etag=%q", got)
	}
}

func TestRemoveMediaVariantsDeletesWebPDerivatives(t *testing.T) {
	store := newFakeStore()
	app := &App{store: store}
	thumb := "media/1/m_thumb.jpg"
	keys := []string{media.WebPBaseKey(thumb), media.WebPHeroKey(thumb)}
	for _, width := range thumbVariantDeleteWidths {
		keys = append(keys, thumbVariantKey(thumb, width), media.WebPVariantKey(thumb, width))
	}
	for _, key := range keys {
		webpTestPut(t, store, key, []byte("bytes"), "image/webp")
	}
	app.removeMediaVariants(httptest.NewRequest(http.MethodDelete, "/media/m1", nil), "m1", thumb)
	for _, key := range keys {
		if _, _, ok := webpTestHas(store, key); ok {
			t.Fatalf("derivative %s not deleted", key)
		}
	}
}

func TestPutThumbVariantsWebPIsAsyncBestEffort(t *testing.T) {
	store := newFakeStore()
	app := webpTestApp(t, store, true)
	app.webpInline = true
	app.cfg.MediaThumbSize = 512
	original := webpTestJPEG(t, 800, 600)
	thumb, err := media.ResizeWidthJPEG(original, 512, 82)
	if err != nil {
		t.Fatal(err)
	}
	thumbKey := "media/7/m_thumb.jpg"
	variants := app.putThumbVariantsWithBase(context.Background(), original, "image/jpeg", thumbKey, thumb, 800)
	app.enqueueWebPVariants(thumbKey, thumb, variants)

	for _, key := range []string{
		thumbVariantKey(thumbKey, 768),
		media.WebPBaseKey(thumbKey),
		media.WebPVariantKey(thumbKey, 768),
		media.WebPHeroKey(thumbKey),
	} {
		data, contentType, ok := webpTestHas(store, key)
		if !ok || len(data) == 0 {
			t.Fatalf("expected derivative %s", key)
		}
		wantType := "image/webp"
		if strings.HasSuffix(key, ".jpg") {
			wantType = "image/jpeg"
		}
		if contentType != wantType {
			t.Fatalf("%s content-type=%q want %q", key, contentType, wantType)
		}
	}
	if _, _, ok := webpTestHas(store, media.WebPVariantKey(thumbKey, 1024)); ok {
		t.Fatal("1024 variant must be skipped for an 800px source")
	}
}

func TestPutThumbVariantsWebPFailureKeepsJPEG(t *testing.T) {
	store := newFakeStore()
	app := webpTestApp(t, store, false)
	app.cfg.MediaThumbSize = 512
	app.webpInline = true
	path := filepath.Join(t.TempDir(), "cwebp")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	app.webp = media.NewWebPEncoder(path, 80, time.Second)
	original := webpTestJPEG(t, 800, 600)
	thumb, err := media.ResizeWidthJPEG(original, 512, 82)
	if err != nil {
		t.Fatal(err)
	}
	thumbKey := "media/8/m_thumb.jpg"
	variants := app.putThumbVariantsWithBase(context.Background(), original, "image/jpeg", thumbKey, thumb, 800)
	app.enqueueWebPVariants(thumbKey, thumb, variants)

	if _, _, ok := webpTestHas(store, thumbVariantKey(thumbKey, 768)); !ok {
		t.Fatal("jpeg variant must survive a webp failure")
	}
	for _, key := range []string{media.WebPBaseKey(thumbKey), media.WebPHeroKey(thumbKey)} {
		if _, _, ok := webpTestHas(store, key); ok {
			t.Fatalf("failed webp encode still stored %s", key)
		}
	}
}

func TestWebPWorkerPoolWritesAndStops(t *testing.T) {
	store := newFakeStore()
	app := webpTestApp(t, store, true)
	app.startWebPWorkers()
	t.Cleanup(app.stopWebP)

	thumbKey := "media/9/m_thumb.jpg"
	base := webpTestJPEG(t, 512, 384)
	app.enqueueWebP(webpJob{thumbKey: thumbKey, baseJPEG: base, variants: map[int][]byte{768: base}})

	deadline := time.Now().Add(5 * time.Second)
	for {
		_, _, ok := webpTestHas(store, media.WebPHeroKey(thumbKey))
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background webp job did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	app.stopWebP()
	if _, _, ok := webpTestHas(store, media.WebPBaseKey(thumbKey)); !ok {
		t.Fatal("base webp missing after worker run")
	}
}

// Deleting a media must win over a background worker that has already been
// enqueued; otherwise a private derivative can reappear after cleanup.
func TestWebPDeleteTombstoneBlocksLateWorker(t *testing.T) {
	store := newFakeStore()
	app := webpTestApp(t, store, true)
	app.webpInline = true
	thumbKey := "media/10/m_thumb.jpg"
	base := webpTestJPEG(t, 512, 384)
	webpTestPut(t, store, media.WebPBaseKey(thumbKey), []byte("old"), "image/webp")

	// Delete first (marks the tombstone and removes existing derivatives).
	app.removeMediaVariantsCtx(context.Background(), "m10", thumbKey)
	// A late worker must not recreate base/hero/width WebP.
	app.runWebPJob(webpJob{thumbKey: thumbKey, baseJPEG: base, variants: map[int][]byte{768: base}})

	for _, key := range []string{
		media.WebPBaseKey(thumbKey),
		media.WebPHeroKey(thumbKey),
		media.WebPVariantKey(thumbKey, 768),
	} {
		if _, _, ok := webpTestHas(store, key); ok {
			t.Fatalf("webp derivative %s reappeared after delete", key)
		}
	}
}

// Concurrent regression: a worker that has already passed the tombstone check
// and is blocked in its final R2 Put must lose against a delete. The delete
// waits on webpPutMu, marks the tombstone, then removes base/hero/width, so
// releasing the Put afterwards may only complete the in-flight write that the
// delete then removes. Removing webpPutMu from putEncodedWebP's put path makes
// this test fail (the released Put resurrects the base WebP).
func TestWebPDeleteDuringBlockedPutDoesNotResurrect(t *testing.T) {
	inner := newFakeStore()
	thumbKey := "media/11/m_thumb.jpg"
	store := newWebPBlockingStore(inner, media.WebPBaseKey(thumbKey))
	app := webpTestApp(t, store, true)
	base := webpTestJPEG(t, 512, 384)
	job := webpJob{thumbKey: thumbKey, baseJPEG: base, variants: map[int][]byte{768: base}}

	jobDone := make(chan struct{})
	go func() {
		defer close(jobDone)
		app.runWebPJob(job)
	}()
	select {
	case <-store.putEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("worker never reached the base webp put")
	}

	deleteDone := make(chan struct{})
	go func() {
		defer close(deleteDone)
		app.removeMediaVariantsCtx(context.Background(), "m11", thumbKey)
	}()

	released := false
	releasePut := func() {
		if !released {
			released = true
			close(store.putRelease)
		}
	}
	defer releasePut()

	// 正常路径：删除卡在 webpPutMu，只能等 Put 放行，超时后照常放行即可。
	// 若最终 Put 不再持锁（mutation），删除会先越过锁并开始 Remove；等它
	// 完成后再放行，被阻塞的 Put 就会把 base WebP 写回来（断言红）。
	select {
	case <-store.removeCalled:
		<-deleteDone
	case <-time.After(250 * time.Millisecond):
	}
	releasePut()

	select {
	case <-jobDone:
	case <-time.After(10 * time.Second):
		t.Fatal("webp job did not finish")
	}
	select {
	case <-deleteDone:
	case <-time.After(10 * time.Second):
		t.Fatal("delete did not finish")
	}

	for _, key := range []string{
		media.WebPBaseKey(thumbKey),
		media.WebPHeroKey(thumbKey),
		media.WebPVariantKey(thumbKey, 768),
	} {
		if data, _, ok := webpTestHas(inner, key); ok {
			t.Fatalf("webp derivative %s reappeared after delete (len=%d)", key, len(data))
		}
	}
}

func TestWebPDeletedIndexTTLAndBound(t *testing.T) {
	var index webpDeletedIndex
	now := time.Now()
	index.mark("thumb-ttl", now)
	if !index.marked("thumb-ttl", now.Add(webpDeletedTTL-time.Second)) {
		t.Fatal("tombstone expired before its TTL")
	}
	if index.marked("thumb-ttl", now.Add(webpDeletedTTL)) {
		t.Fatal("tombstone survived its TTL")
	}
	if _, ok := index.entries["thumb-ttl"]; ok {
		t.Fatal("expired tombstone was not removed")
	}

	// 时间递增保证最旧条目（thumb-0）可确定地被淘汰。
	for i := 0; i < webpDeletedLimit; i++ {
		index.mark(fmt.Sprintf("thumb-%d", i), now.Add(time.Duration(i)*time.Millisecond))
	}
	index.mark("thumb-new", now.Add(webpDeletedLimit*time.Millisecond))
	if got := len(index.entries); got > webpDeletedLimit {
		t.Fatalf("tombstone set size=%d, want <= %d", got, webpDeletedLimit)
	}
	if _, ok := index.entries["thumb-0"]; ok {
		t.Fatal("oldest tombstone was not evicted at the cap")
	}
	if !index.marked("thumb-new", now.Add(webpDeletedLimit*time.Millisecond)) {
		t.Fatal("fresh tombstone missing after eviction")
	}
}
