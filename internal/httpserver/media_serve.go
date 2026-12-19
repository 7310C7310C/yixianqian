package httpserver

import (
	"container/list"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/7310C7310C/yixianqian/internal/db"
	"github.com/7310C7310C/yixianqian/internal/media"
)

// mediaObject is the storage metadata needed to stream one media row. All
// fields come from the database row the caller already authorises; the object
// key is never exposed to the client.
type mediaObject struct {
	ID         string
	ObjectKey  string
	ObjectSize int64
	ObjectType string
	ThumbKey   string
	ThumbSize  int64
	Width      int
}

// serveMediaObject streams original or thumbnail bytes with a long private
// cache and an ETag. Authorisation must already have happened in the caller;
// this helper only handles storage, conditional requests and headers.
func (a *App) serveMediaObject(w http.ResponseWriter, r *http.Request, m mediaObject, thumb bool) {
	key, size, contentType, variant := m.ObjectKey, m.ObjectSize, m.ObjectType, "orig"
	maxAge := time.Hour
	if thumb {
		key, size, contentType, variant = m.ThumbKey, m.ThumbSize, "image/jpeg", "thumb"
		maxAge = 24 * time.Hour
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	etag := `"` + m.ID + "-" + variant + `"`

	// 同一缩略图 URL 会按 Accept 返回 JPEG 或 WebP；缓存必须分键。
	// 关闭 WebP/缺 cwebp 时不加 Vary，保持旧响应逐字节不变。
	if thumb && a.webpNegotiable() {
		w.Header().Add("Vary", "Accept")
		if acceptsWebP(r.Header.Get("Accept")) &&
			a.serveWebP(w, r, m, media.WebPBaseKey(m.ThumbKey), `"`+m.ID+"-thumb-webp\"") {
			return
		}
	}

	// 缩略图走有界磁盘缓存（授权已在上游完成）：命中直接回字节，未命中读 R2
	// 后落盘。原图不缓存（体积大、流量低）。
	if thumb && a.thumbCache != nil {
		cacheKey := media.ThumbCacheKey(m.ID, m.ThumbKey, m.ThumbSize)
		if data, ok := a.thumbCache.Get(cacheKey); ok {
			a.thumbCacheHits.Add(1)
			writeMediaBytes(w, r, etag, contentType, int64(len(data)), data)
			return
		}
		a.thumbCacheMisses.Add(1)
		data, err := a.readStoreObject(w, r, m, key, size)
		if err != nil {
			return
		}
		if err := a.thumbCache.Put(cacheKey, data); err != nil {
			a.logger(r).Warn("thumb cache write failed", "error", err, "media_id", m.ID)
		}
		writeMediaBytes(w, r, etag, contentType, int64(len(data)), data)
		return
	}

	obj, err := a.store.Get(r.Context(), key)
	if errors.Is(err, media.ErrObjectNotFound) {
		mediaFailure(w, r, http.StatusNotFound, "")
		return
	}
	if err != nil {
		a.logger(r).Error("open media object failed", "error", err, "media_id", m.ID)
		mediaFailure(w, r, http.StatusInternalServerError, "internal server error")
		return
	}
	defer obj.Close()

	// GetObject is lazy (single GET). Read the first chunk before writing
	// headers so a missing object can still return 404 and the old extra HEAD
	// request disappears.
	first := int64(32 << 10)
	if size > 0 && size < first {
		first = size
	}
	buf := make([]byte, first)
	n, readErr := io.ReadFull(obj, buf)
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		if media.IsObjectNotFound(readErr) {
			mediaFailure(w, r, http.StatusNotFound, "")
			return
		}
		a.logger(r).Error("open media object failed", "error", readErr, "media_id", m.ID)
		mediaFailure(w, r, http.StatusInternalServerError, "internal server error")
		return
	}
	buf = buf[:n]

	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, max-age="+strconv.FormatInt(int64(maxAge.Seconds()), 10)+", immutable")
	if mediaETagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("Content-Disposition", "inline")
	w.WriteHeader(http.StatusOK)
	if n > 0 {
		_, _ = w.Write(buf)
	}
	if remaining := size - int64(n); remaining > 0 {
		if _, err := io.CopyN(w, obj, remaining); err != nil {
			a.logger(r).Debug("stream media interrupted", "error", err, "media_id", m.ID)
		}
	}
}

// serveThumbRequest serves ?size=thumb with an optional width variant.
// ?size=thumb (no w) keeps the legacy 512px thumbnail; w=768/1024/1280 serves
// the pre-generated variant when present and falls back to 512 otherwise.
func (a *App) serveThumbRequest(w http.ResponseWriter, r *http.Request, m mediaObject) {
	width, _ := strconv.Atoi(r.URL.Query().Get("w"))
	width = effectiveThumbWidth(m.Width, width)
	switch width {
	case 768, 1024, 1280:
		a.serveThumbVariant(w, r, m, width)
	default:
		a.serveMediaObject(w, r, m, true)
	}
}

// effectiveThumbWidth caps a requested variant to the source's useful width.
// A 480px avatar asking for 1280 should serve 512 immediately instead of doing
// three R2 404 probes; a 736px source maps to 768; a 1080px source to 1024.
func effectiveThumbWidth(original, requested int) int {
	if original <= 0 || requested <= 512 {
		return requested
	}
	maxUseful := original * 115 / 100
	if requested <= maxUseful {
		return requested
	}
	switch {
	case maxUseful >= 1024:
		return 1024
	case maxUseful >= 768:
		return 768
	default:
		return 512
	}
}

func thumbVariantKey(base string, width int) string {
	return media.ThumbVariantKey(base, width)
}

// serveThumbVariant streams a pre-generated width variant. Variants live next
// to the base thumb: <name>_thumb_768.jpg etc. Missing variants fall back to the
// 512 thumb so old/incomplete backfills never break a card image.
func (a *App) serveThumbVariant(w http.ResponseWriter, r *http.Request, m mediaObject, width int) {
	// 宽度变体同样按 Accept 协商；WebP 探测失败（含 404 负缓存）后仍走 JPEG
	// 候选，最后保留原有的「无变体 → 302 回 512」行为。
	if a.webpNegotiable() {
		w.Header().Add("Vary", "Accept")
		if acceptsWebP(r.Header.Get("Accept")) {
			for _, candidate := range thumbVariantCandidates(width) {
				// WebP 只生成 768/1024；1280 不再生成，避免一次无谓 R2 探测。
				if candidate > 1024 {
					continue
				}
				key := media.WebPVariantKey(m.ThumbKey, candidate)
				if key == "" || key == m.ThumbKey {
					continue
				}
				etag := `"` + m.ID + "-thumb-" + strconv.Itoa(candidate) + "-webp\""
				if a.serveWebP(w, r, m, key, etag) {
					return
				}
			}
		}
	}

	// Try the requested width, then smaller variants. This keeps a missing
	// 1280 variant from falling all the way back to 512 on a DPR3 phone.
	for _, candidate := range thumbVariantCandidates(width) {
		key := thumbVariantKey(m.ThumbKey, candidate)
		if key == "" || key == m.ThumbKey {
			continue
		}
		etag := `"` + m.ID + "-thumb-" + strconv.Itoa(candidate) + `"`
		cacheKey := media.ThumbCacheKey(m.ID, key, 0)
		if a.thumbCache != nil {
			if data, ok := a.thumbCache.Get(cacheKey); ok {
				a.thumbCacheHits.Add(1)
				writeMediaBytes(w, r, etag, "image/jpeg", int64(len(data)), data)
				return
			}
			a.thumbCacheMisses.Add(1)
		}
		obj, err := a.store.Get(r.Context(), key)
		if errors.Is(err, media.ErrObjectNotFound) {
			continue
		}
		if err != nil {
			a.logger(r).Error("open thumb variant failed", "error", err, "media_id", m.ID, "width", candidate)
			mediaFailure(w, r, http.StatusInternalServerError, "internal server error")
			return
		}
		data, readErr := io.ReadAll(io.LimitReader(obj, 4<<20))
		_ = obj.Close()
		if readErr != nil || len(data) == 0 {
			continue
		}
		if a.thumbCache != nil {
			if err := a.thumbCache.Put(cacheKey, data); err != nil {
				a.logger(r).Warn("thumb variant cache write failed", "error", err, "media_id", m.ID, "width", candidate)
			}
		}
		writeMediaBytes(w, r, etag, "image/jpeg", int64(len(data)), data)
		return
	}
	// No variant exists (typically a source narrower than 768). Redirect to the
	// base 512 thumb and cache the redirect, so every card view does not probe
	// the same missing 768/1024 keys again.
	// 受权媒体只允许浏览器私有缓存，禁止共享缓存复用 302。
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.Redirect(w, r, r.URL.Path+"?size=thumb", http.StatusFound)
}

func thumbVariantCandidates(width int) []int {
	out := make([]int, 0, 3)
	seen := make(map[int]bool, 3)
	for _, candidate := range []int{width, 1024, 768} {
		if candidate > width || seen[candidate] {
			continue
		}
		seen[candidate] = true
		out = append(out, candidate)
	}
	return out
}

// webpNegotiable reports whether this process can serve WebP at all. With
// WEBP_ENABLED=false or a missing cwebp the app keeps the old JPEG-only
// response: no Vary header and no WebP probes.
func (a *App) webpNegotiable() bool { return a != nil && a.webpEncoder() != nil }

// acceptsWebP checks Accept (what the client can render), never
// Accept-Encoding. Only an explicit image/webp with q>0 counts: image/* and
// */* do not promise that an old WebView can decode WebP.
func acceptsWebP(accept string) bool {
	if strings.TrimSpace(accept) == "" {
		return false
	}
	for _, part := range strings.Split(accept, ",") {
		mediatype, params, err := mime.ParseMediaType(strings.TrimSpace(part))
		if err != nil || mediatype != "image/webp" {
			continue
		}
		if q, ok := params["q"]; ok {
			f, err := strconv.ParseFloat(q, 64)
			if err != nil || f <= 0 {
				continue
			}
		}
		return true
	}
	return false
}

// serveWebP streams one derivative WebP object. It reports false when the
// object is absent or unreadable so the caller can fall back to JPEG.
func (a *App) serveWebP(w http.ResponseWriter, r *http.Request, m mediaObject, key, etag string) bool {
	data, ok := a.loadWebPObject(r, m, key)
	if !ok {
		return false
	}
	writeMediaBytes(w, r, etag, "image/webp", int64(len(data)), data)
	return true
}

// loadWebPObject resolves a WebP derivative from the thumb disk cache, then
// R2. Confirmed misses enter a short negative cache so a card that has no WebP
// yet does not probe R2 on every render. Authorisation already happened in the
// caller; this helper only reads storage.
func (a *App) loadWebPObject(r *http.Request, m mediaObject, key string) ([]byte, bool) {
	if key == "" {
		return nil, false
	}
	cacheKey := media.ThumbCacheKey(m.ID, key, 0)
	if a.thumbCache != nil {
		if data, ok := a.thumbCache.Get(cacheKey); ok {
			a.thumbCacheHits.Add(1)
			return data, true
		}
		a.thumbCacheMisses.Add(1)
	}
	if a.webpMisses.Missing(key, time.Now()) {
		return nil, false
	}
	obj, err := a.store.Get(r.Context(), key)
	if errors.Is(err, media.ErrObjectNotFound) {
		a.webpMisses.Mark(key, time.Now())
		return nil, false
	}
	if err != nil {
		a.logger(r).Warn("open webp variant failed", "error", err, "media_id", m.ID)
		return nil, false
	}
	data, readErr := io.ReadAll(io.LimitReader(obj, 4<<20))
	_ = obj.Close()
	if readErr != nil {
		if media.IsObjectNotFound(readErr) {
			a.webpMisses.Mark(key, time.Now())
		} else {
			a.logger(r).Warn("read webp variant failed", "error", readErr, "media_id", m.ID)
		}
		return nil, false
	}
	if len(data) == 0 {
		// 空对象等同于缺失；不要把暂时性 R2 读错误也负缓存。
		a.webpMisses.Mark(key, time.Now())
		return nil, false
	}
	if a.thumbCache != nil {
		if err := a.thumbCache.Put(cacheKey, data); err != nil {
			a.logger(r).Warn("webp cache write failed", "error", err, "media_id", m.ID)
		}
	}
	return data, true
}

const (
	// 10 分钟足够覆盖一次卡片会话；新生成/回填的 WebP 最迟 10 分钟后可见。
	webpMissTTL = 10 * time.Minute
	// 有界：只记住近期缺失的 key，避免长期占用内存。
	webpMissCap = 4096
)

type webpMissEntry struct {
	key string
	at  time.Time
}

// webpMissCache is a tiny TTL cache for WebP objects confirmed missing in R2.
// It is a pure optimisation: eviction or expiry only costs an extra GET.
type webpMissCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	limit   int
	order   *list.List
	entries map[string]*list.Element
}

func newWebPMissCache(ttl time.Duration, limit int) *webpMissCache {
	if ttl <= 0 || limit <= 0 {
		return nil
	}
	return &webpMissCache{
		ttl:     ttl,
		limit:   limit,
		order:   list.New(),
		entries: make(map[string]*list.Element, limit),
	}
}

func (c *webpMissCache) Missing(key string, now time.Time) bool {
	if c == nil || key == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.entries[key]
	if !ok {
		return false
	}
	entry := elem.Value.(*webpMissEntry)
	if now.Sub(entry.at) >= c.ttl {
		c.order.Remove(elem)
		delete(c.entries, key)
		return false
	}
	return true
}

func (c *webpMissCache) Mark(key string, now time.Time) {
	if c == nil || key == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.entries[key]; ok {
		elem.Value.(*webpMissEntry).at = now
		c.order.MoveToBack(elem)
		return
	}
	c.entries[key] = c.order.PushBack(&webpMissEntry{key: key, at: now})
	for c.order.Len() > c.limit {
		front := c.order.Front()
		if front == nil {
			break
		}
		entry := front.Value.(*webpMissEntry)
		c.order.Remove(front)
		delete(c.entries, entry.key)
	}
}

// Card srcset caps at 1024; 1280 is no longer generated (wasted CPU/storage).
var thumbVariantWidths = []int{768, 1024}

// Old deployments wrote 1280; deletion still removes it.
var thumbVariantDeleteWidths = []int{768, 1024, 1280}

// putThumbVariants is best-effort: card images fall back to 512 when a
// variant is absent, so a variant upload failure must not fail the photo save.
// It only writes JPEG variants; WebP is enqueued after the media row commits.
func (a *App) putThumbVariants(ctx context.Context, original []byte, contentType, thumbKey string, originalWidth int) map[int][]byte {
	return a.putThumbVariantsWithBase(ctx, original, contentType, thumbKey, nil, originalWidth)
}

func (a *App) putThumbVariantsWithBase(ctx context.Context, original []byte, contentType, thumbKey string, baseThumb []byte, originalWidth int) map[int][]byte {
	if contentType != "image/jpeg" || thumbKey == "" {
		return nil
	}
	widths := make([]int, 0, len(thumbVariantWidths))
	for _, width := range thumbVariantWidths {
		// Allow a small upscale (<=15%) for near-miss sources such as 736px;
		// skip large fake upscales (480 -> 768/1024/1280).
		if originalWidth > 0 && width*100 > originalWidth*115 {
			continue
		}
		widths = append(widths, width)
	}
	// 一次 decode 生成全部宽度，避免上传请求内重复解码 3 次。
	var variants map[int][]byte
	if len(widths) > 0 {
		var err error
		variants, err = media.ResizeWidthsJPEG(original, widths, 82)
		if errors.Is(err, media.ErrVariantWidth) {
			variants = nil
		} else if err != nil {
			a.log.Warn("thumb variant encode failed", "error", err)
		}
	}
	for width, data := range variants {
		if err := a.store.Put(ctx, thumbVariantKey(thumbKey, width), data, "image/jpeg"); err != nil {
			a.log.Warn("thumb variant upload failed", "error", err, "width", width)
		}
	}
	return variants
}

// enqueueWebPVariants is called only after the media row is committed, so a
// failed/rolled-back upload cannot leave a background cwebp job behind.
// Registration passes the already-encoded 512 thumb; other callers may pass nil
// and simply get no base/hero WebP.
func (a *App) enqueueWebPVariants(thumbKey string, baseThumb []byte, variants map[int][]byte) {
	if thumbKey == "" || a.webpEncoder() == nil {
		return
	}
	if len(baseThumb) == 0 && len(variants) == 0 {
		return
	}
	a.enqueueWebP(webpJob{thumbKey: thumbKey, baseJPEG: baseThumb, variants: variants})
}

const (
	// 与 MAX_MEDIA=1 的上传并发配合：2 个 cwebp worker 不会抢满 CPU。
	webpWorkers = 2
	// 队列有界；满时丢弃任务，cmd/thumbwarm -variants 会补齐。
	webpQueueSize = 32
	// 单媒体最多 4 次编码（base/hero/768/1024），每次内部另有 cwebp 超时。
	webpJobTimeout = 60 * time.Second
)

type webpJob struct {
	thumbKey string
	baseJPEG []byte
	variants map[int][]byte
}

// startWebPWorkers starts the bounded background pool once. App values built
// directly in tests keep webpJobs nil, so enqueue is a no-op unless a test opts
// into webpInline.
func (a *App) startWebPWorkers() {
	if a.webpEncoder() == nil || a.webpJobs != nil {
		return
	}
	a.webpJobs = make(chan webpJob, webpQueueSize)
	a.webpStop = make(chan struct{})
	a.webpCtx, a.webpCancel = context.WithCancel(context.Background())
	a.webpWG.Add(webpWorkers)
	for i := 0; i < webpWorkers; i++ {
		go func() {
			defer a.webpWG.Done()
			for {
				select {
				case <-a.webpStop:
					return
				default:
				}
				select {
				case <-a.webpStop:
					return
				case job := <-a.webpJobs:
					a.runWebPJob(job)
				}
			}
		}()
	}
}

// stopWebP drains nothing: queued jobs are best-effort and lost on shutdown;
// cancelling the shared context kills a running cwebp, and the wait only
// guarantees no child process outlives Close.
func (a *App) stopWebP() {
	if a.webpStop == nil {
		return
	}
	a.webpStopOnce.Do(func() {
		if a.webpCancel != nil {
			a.webpCancel()
		}
		close(a.webpStop)
	})
	a.webpWG.Wait()
}

func (a *App) enqueueWebP(job webpJob) {
	// 测试钩子：同步执行，让上传断言在调用返回后立即可见。
	if a.webpInline {
		a.runWebPJob(job)
		return
	}
	if a.webpJobs == nil {
		return
	}
	select {
	case a.webpJobs <- job:
	default:
		// 队列满：丢弃；回填会补，绝不让上传等后台。
	}
}

func (a *App) runWebPJob(job webpJob) {
	if a.webpEncoder() == nil {
		return
	}
	// 不能使用请求 context：响应结束后它会被取消，后台 cwebp 会被杀掉。
	baseCtx := a.webpCtx
	if baseCtx == nil {
		// 直接调用（测试/工具）没有后台池上下文。
		baseCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(baseCtx, webpJobTimeout)
	defer cancel()
	for width, data := range job.variants {
		if err := a.putEncodedWebP(ctx, job, media.WebPVariantKey(job.thumbKey, width), data); err != nil {
			if !errors.Is(err, errWebPDeleted) {
				a.log.Warn("webp width variant failed", "error", err, "width", width)
			}
		}
	}
	if len(job.baseJPEG) == 0 {
		return
	}
	if err := a.putEncodedWebP(ctx, job, media.WebPBaseKey(job.thumbKey), job.baseJPEG); err != nil {
		if !errors.Is(err, errWebPDeleted) {
			a.log.Warn("webp base variant failed", "error", err)
		}
	}
	// 首屏 hero 也从 512 缩到 420 后预生成，请求路径只做读取。
	hero, err := media.HeroJPEG(job.baseJPEG, 420, 70)
	if err != nil {
		a.log.Warn("webp hero resize failed", "error", err)
		return
	}
	if err := a.putEncodedWebP(ctx, job, media.WebPHeroKey(job.thumbKey), hero); err != nil {
		if !errors.Is(err, errWebPDeleted) {
			a.log.Warn("webp hero variant failed", "error", err)
		}
	}
}

var errWebPDeleted = errors.New("httpserver: media deleted before webp put")

// putEncodedWebP encodes outside webpPutMu (cwebp is slow), then takes the lock
// only for the tombstone check and final R2 put. removeMediaVariants holds the
// same lock while it marks the tombstone and deletes objects, so a late worker
// cannot resurrect a derivative after the delete. The tombstone TTL covers the
// full queue backlog (18× webpJobTimeout) and is capped at webpDeletedLimit, so
// the index cannot grow forever.
func (a *App) putEncodedWebP(ctx context.Context, job webpJob, key string, jpegData []byte) error {
	enc := a.webpEncoder()
	if enc == nil {
		return media.ErrWebPUnavailable
	}
	data, err := enc.Encode(ctx, jpegData)
	if err != nil {
		return err
	}
	a.webpPutMu.Lock()
	defer a.webpPutMu.Unlock()
	if a.webpDeleteMarked(job.thumbKey) {
		return errWebPDeleted
	}
	return a.store.Put(ctx, key, data, "image/webp")
}

func (a *App) webpEncoder() *media.WebPEncoder {
	if a == nil || a.webp == nil || !a.webp.Available() {
		return nil
	}
	return a.webp
}

// serveMediaHero serves a small hero-only JPEG for the first-screen card.
// It is derived from the already-authorized thumbnail, cached separately from
// ?size=thumb, and keeps the same private/immutable semantics.
func (a *App) serveMediaHero(w http.ResponseWriter, r *http.Request, m mediaObject) {
	if m.ThumbKey == "" || m.ThumbSize <= 0 {
		a.serveMediaObject(w, r, m, true)
		return
	}
	// WebP hero 是上传/回填时预生成的；这里只读取，绝不在请求里跑 cwebp。
	if a.webpNegotiable() {
		w.Header().Add("Vary", "Accept")
		if acceptsWebP(r.Header.Get("Accept")) &&
			a.serveWebP(w, r, m, media.WebPHeroKey(m.ThumbKey), `"`+m.ID+"-hero-webp\"") {
			return
		}
	}
	etag := `"` + m.ID + "-hero" + `"`
	cacheKey := media.ThumbCacheKey(m.ID, m.ThumbKey+"|hero", m.ThumbSize)
	if a.thumbCache != nil {
		if data, ok := a.thumbCache.Get(cacheKey); ok {
			a.thumbCacheHits.Add(1)
			writeMediaBytes(w, r, etag, "image/jpeg", int64(len(data)), data)
			return
		}
		a.thumbCacheMisses.Add(1)
	}
	data, err := a.readStoreObject(w, r, m, m.ThumbKey, m.ThumbSize)
	if err != nil {
		return
	}
	hero, err := media.HeroJPEG(data, 420, 70)
	resized := err == nil
	if err != nil {
		a.logger(r).Warn("hero thumbnail resize failed", "error", err, "media_id", m.ID)
		hero = data
	}
	if resized && a.thumbCache != nil {
		if err := a.thumbCache.Put(cacheKey, hero); err != nil {
			a.logger(r).Warn("hero cache write failed", "error", err, "media_id", m.ID)
		}
	}
	writeMediaBytes(w, r, etag, "image/jpeg", int64(len(hero)), hero)
}

// activityPosterObject derives the cache identity from the poster media row, so
// replacing the poster changes the ETag (URLs are stable).
func activityPosterObject(p db.ActivityPoster) mediaObject {
	return mediaObject{
		ID:         "poster-" + p.MediaID,
		ObjectKey:  p.ObjectKey,
		ObjectSize: p.ByteSize,
		ObjectType: p.ContentType,
		ThumbKey:   p.ThumbKey,
		ThumbSize:  p.ThumbSize,
	}
}

// mediaFailure writes an uncacheable error response. Long-lived ETag/Cache
// headers must never survive a 404/500 (browsers would cache the failure).
func mediaFailure(w http.ResponseWriter, r *http.Request, status int, message string) {
	w.Header().Del("ETag")
	w.Header().Set("Cache-Control", "no-store")
	if status == http.StatusNotFound {
		http.NotFound(w, r)
		return
	}
	http.Error(w, message, status)
}

// mediaETagMatches implements the If-None-Match comparison used by our media
// endpoints: weak prefix and surrounding spaces are ignored; "*" matches all.
func mediaETagMatches(header, etag string) bool {
	header = strings.TrimSpace(header)
	if header == "" {
		return false
	}
	for _, raw := range strings.Split(header, ",") {
		candidate := strings.TrimSpace(raw)
		candidate = strings.TrimPrefix(candidate, "W/")
		if candidate == "*" || candidate == etag {
			return true
		}
	}
	return false
}

// readStoreObject 读取整个对象到内存并处理 404/500，供缩略图缓存路径使用。
// 返回 nil 表示已经写过错误响应。
func (a *App) readStoreObject(w http.ResponseWriter, r *http.Request, m mediaObject, key string, size int64) ([]byte, error) {
	obj, err := a.store.Get(r.Context(), key)
	if errors.Is(err, media.ErrObjectNotFound) {
		mediaFailure(w, r, http.StatusNotFound, "")
		return nil, err
	}
	if err != nil {
		a.logger(r).Error("open media object failed", "error", err, "media_id", m.ID)
		mediaFailure(w, r, http.StatusInternalServerError, "internal server error")
		return nil, err
	}
	defer obj.Close()
	data, err := io.ReadAll(io.LimitReader(obj, size+1))
	if err != nil {
		if media.IsObjectNotFound(err) {
			mediaFailure(w, r, http.StatusNotFound, "")
			return nil, err
		}
		a.logger(r).Error("open media object failed", "error", err, "media_id", m.ID)
		mediaFailure(w, r, http.StatusInternalServerError, "internal server error")
		return nil, err
	}
	if size > 0 && int64(len(data)) > size {
		data = data[:size]
	}
	return data, nil
}

// writeMediaBytes 用与流式路径完全相同的头语义回写内存字节。
func writeMediaBytes(w http.ResponseWriter, r *http.Request, etag, contentType string, size int64, data []byte) {
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, max-age=86400, immutable")
	if mediaETagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("Content-Disposition", "inline")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// purgeThumbs 在媒体删除后清理其缩略图缓存（缓存 key 含 object key，替换照片
// 会自然失效；删除需要显式清理）。
func (a *App) purgeThumbs(mediaID string) {
	if a.thumbCache == nil || mediaID == "" {
		return
	}
	a.thumbCache.RemoveMedia(mediaID)
	// 活动海报的缓存 key 是 poster-<mediaID>__…（ID 前缀不同），一并清理。
	a.thumbCache.RemoveMedia("poster-" + mediaID)
}
