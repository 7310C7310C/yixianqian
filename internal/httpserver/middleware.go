package httpserver

import (
	"context"
	"errors"
	"hash/fnv"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/7310C7310C/yixianqian/internal/auth"
	"github.com/7310C7310C/yixianqian/internal/db"
	"github.com/7310C7310C/yixianqian/internal/platform"
	webassets "github.com/7310C7310C/yixianqian/web"
)

func (a *App) withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := sanitizeRequestID(r.Header.Get("X-Request-ID"))
		if id == "" {
			id = platform.NewRequestID()
		}
		w.Header().Set("X-Request-ID", id)
		next.ServeHTTP(w, r.WithContext(withRequestID(r.Context(), id)))
	})
}

func (a *App) withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", securityPolicyWithQuery(r.URL.Path, r.URL.Query()))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", frameOptionsWithQuery(r.URL.Path, r.URL.Query()))
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		if a.cfg.SessionCookieSecure {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

// securityPolicy keeps script-src strict ('self') everywhere; the bundled v1
// SPA's static inline scripts are allowed per response by sha256 hashes
// (addInlineScriptHashes) in serveLegacyApp. style-src keeps 'unsafe-inline'
// on the SPA shell because Vue/Vant bind dynamic style attributes; every other
// route keeps the strict policy. base-uri must allow the shell's <base> tag.
func securityPolicy(path string) string {
	return securityPolicyWithQuery(path, nil)
}

func securityPolicyWithQuery(path string, query url.Values) string {
	frameAncestors := "'none'"
	if embeddablePage(path, query) {
		// 账号安全页、管理台由用户端 SPA 以同源 iframe 内嵌；只放宽 framing，
		// 其他 CSP 指令保持严格。native_admin 在 /app handler 校验管理员后另行放宽。
		frameAncestors = "'self'"
	}
	return securityPolicyForPath(path, frameAncestors)
}

func securityPolicyForPath(path, frameAncestors string) string {
	if path == "/" || path == "/app" {
		return "default-src 'self'; base-uri 'self'; form-action 'self'; frame-ancestors " + frameAncestors + "; " +
			"img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; font-src 'self' data:; " +
			"script-src 'self'; object-src 'none'"
	}
	// /register creates blob: previews for selected photos; every other
	// scan-safe page keeps the stricter data:-only image policy.
	imgSrc := "'self' data:"
	if path == "/register" {
		imgSrc += " blob:"
	}
	return "default-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors " + frameAncestors + "; " +
		"img-src " + imgSrc + "; style-src 'self'; font-src 'self' data:; script-src 'self'; object-src 'none'"
}

// embeddablePage lists server-rendered pages that the user SPA opens in a
// same-origin iframe. Keeping the allowlist narrow avoids weakening clickjacking
// protection for the rest of the app.
//
// /app?native_admin=1 不能只凭 query 放宽：query 由客户端控制，普通用户也能带。
// 该路径保持严格 framing，由 handleLegacyApp 在认证并确认管理员角色后再放宽。
func embeddablePage(path string, _ url.Values) bool {
	return path == "/password" || path == "/admin" || strings.HasPrefix(path, "/admin/")
}

func frameOptions(path string) string {
	return frameOptionsWithQuery(path, nil)
}

func frameOptionsWithQuery(path string, query url.Values) string {
	if embeddablePage(path, query) {
		return "SAMEORIGIN"
	}
	return "DENY"
}

func (a *App) withClientIP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := platform.ClientIP(r.RemoteAddr, r.Header, a.trusted)
		next.ServeHTTP(w, r.WithContext(withClientIP(r.Context(), ip)))
	})
}

func (a *App) withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, start: start}
		// 路由指标要读 ServeMux 匹配后的 r.Pattern；withSession 会用
		// r.WithContext 复制请求，外层拿不到 pattern，所以用 context 句柄
		// 让紧贴 mux 的 withRouteMetrics 回填。
		obs := &routeObservation{}
		next.ServeHTTP(sw, r.WithContext(withRouteObservation(r.Context(), obs)))
		status := sw.status
		if status == 0 {
			status = http.StatusOK
		}
		// handler 没写任何内容时 header 还没 flush，这里补上 Server-Timing。
		sw.setServerTiming()
		duration := time.Since(start)
		a.metricRequests.Add(1)
		switch {
		case status >= 500:
			a.metric5xx.Add(1)
		case status >= 400:
			a.metric4xx.Add(1)
		}
		a.observeRoute(obs, r.URL.Path, status, duration)
		log := a.logger(r).With(
			"method", r.Method,
			"path", r.URL.Path,
			"status", status,
			"bytes", sw.bytes,
			"duration_ms", duration.Milliseconds(),
			"ip", clientIP(r),
		)
		switch {
		case status >= 500:
			log.Error("request")
		case status >= 400:
			log.Warn("request")
		default:
			log.Info("request")
		}
	})
}

func (a *App) withRecover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				a.logger(r).Error("panic recovered", "panic", rec, "stack", string(debug.Stack()))
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// refreshesSessionCookie keeps Set-Cookie off high-volume media responses.
// The SPA's HTML/API requests around them refresh the same cookie, so active
// users stay well below the browser's 400-day persistent-cookie cap.
func refreshesSessionCookie(path string) bool {
	return !strings.HasPrefix(path, "/cards/photo/") &&
		!strings.HasPrefix(path, "/profile/photo/") &&
		!strings.HasPrefix(path, "/media/")
}

// sessionCookieRefreshWriter defers the Set-Cookie refresh until the handler
// has chosen its headers. It never appends a refresh after the handler already
// set/cleared the session cookie (login, logout, stale-admin 401), so the
// handler's cookie stays last. Authenticated responses are marked
// private/no-store: attaching a session token to a public-cacheable response
// would let a shared cache replay the token. 304s are left untouched because
// they carry no body and the next 200/API response refreshes the cookie.
type sessionCookieRefreshWriter struct {
	http.ResponseWriter
	name        string
	refresh     func()
	wroteHeader bool
}

func (w *sessionCookieRefreshWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	if code != http.StatusNotModified {
		markPrivateNoStore(w.Header())
		if !w.hasSessionCookie() {
			w.refresh()
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *sessionCookieRefreshWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func (w *sessionCookieRefreshWriter) Flush() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	// The immediate wrapper may not expose Flusher (statusWriter only has
	// Unwrap); ResponseController walks Unwrap to the real connection.
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *sessionCookieRefreshWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *sessionCookieRefreshWriter) hasSessionCookie() bool {
	for _, sc := range w.Header().Values("Set-Cookie") {
		if strings.HasPrefix(sc, w.name+"=") {
			return true
		}
	}
	return false
}

// markPrivateNoStore keeps a session-bearing response out of shared caches
// without dropping directives such as SSE's no-transform. Existing no-store
// or private directives are left untouched (exact header assertions depend on
// them); only public/uncacheable headers are strengthened.
func markPrivateNoStore(h http.Header) {
	cc := h.Get("Cache-Control")
	lower := strings.ToLower(cc)
	if strings.Contains(lower, "no-store") || strings.Contains(lower, "private") {
		return
	}
	if cc == "" || strings.Contains(lower, "public") {
		h.Set("Cache-Control", "private, no-store")
		return
	}
	h.Set("Cache-Control", cc+", private, no-store")
}

func (a *App) withSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if strings.HasPrefix(path, "/static/") || path == "/healthz" || path == "/readyz" ||
			path == "/favicon.ico" || path == "/robots.txt" {
			next.ServeHTTP(w, r)
			return
		}

		ctx := r.Context()
		cookie, err := r.Cookie(a.cfg.SessionCookieName)
		if err == nil && cookie.Value != "" {
			sess, user, err := a.db.GetSession(ctx, auth.HashToken(cookie.Value))
			switch {
			case err == nil:
				ctx = withSession(ctx, &sess)
				ctx = withUser(ctx, &user)

				touchCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				// 15 分钟节流：last_seen_at 只用于在线状态，写放大比秒级精度更重要。
				// SQL 内的条件保证多实例/并发请求下仍最多每 15 分钟更新一次。
				if err := a.db.TouchSession(touchCtx, sess.ID, 15*time.Minute); err != nil {
					a.logger(r).Debug("touch session failed", "error", err)
				}
				cancel()

				// Sliding expiry: once less than half the configured lifetime
				// remains, push expires_at to now()+TTL. The DB re-checks the
				// threshold with its own clock, so app/DB skew cannot turn this
				// into a write per request. Revoked sessions (password change
				// elsewhere) still fail GetSession and are cleared below.
				if a.cfg.SessionTTL > 0 && a.clock.Now().Add(a.cfg.SessionTTL/2).After(sess.ExpiresAt) {
					extendCtx, extendCancel := context.WithTimeout(ctx, 2*time.Second)
					newExpiry, extendErr := a.db.ExtendSession(extendCtx, sess.ID, a.cfg.SessionTTL)
					extendCancel()
					if extendErr != nil {
						if !errors.Is(extendErr, db.ErrNotFound) {
							a.logger(r).Debug("extend session failed", "error", extendErr)
						}
					} else {
						sess.ExpiresAt = newExpiry
					}
				}

				// Chromium/Firefox cap persistent cookies at 400 days, so a
				// 10-year Max-Age by itself would still drop active users at
				// day 400. Re-issue the same token on authenticated non-media
				// responses via a writer that waits for the handler's headers
				// (see sessionCookieRefreshWriter). Media stays header-light
				// because the SPA/API requests around it refresh the cookie.
				if refreshesSessionCookie(path) {
					baseWriter := w
					w = &sessionCookieRefreshWriter{
						ResponseWriter: baseWriter,
						name:           a.cfg.SessionCookieName,
						refresh: func() {
							a.setSessionCookie(baseWriter, cookie.Value, sess.ExpiresAt)
						},
					}
				}

				if sess.MustChangePassword && !passwordChangePathAllowed(path) {
					if strings.HasPrefix(path, "/api/") {
						writeAPIError(w, http.StatusForbidden, "password_change_required",
							"请先修改临时密码。")
						return
					}
					http.Redirect(w, r, "/password?required=1", http.StatusSeeOther)
					return
				}
				if a.registrationGate(w, r, user) {
					return
				}
				if a.idCardGate(w, r, user) {
					return
				}
				if a.regionGate(w, r, user) {
					return
				}
			case errors.Is(err, db.ErrNotFound):
				a.clearSessionCookie(w)
			default:
				a.logger(r).Error("load session failed", "error", err)
			}
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
	// start 非零时在第一次 WriteHeader/Write 之前注入 Server-Timing；
	// 只有 withLogging 创建的 writer 会计时，内层只记状态的
	// statusWriter（readCacheEpoch）保持零值，避免覆盖完整耗时。
	start time.Time
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.setServerTiming()
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
		w.setServerTiming()
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

// setServerTiming writes `Server-Timing: app;dur=<ms>` once, before headers
// flush. Existing values (handler-set or an earlier/outer writer with an
// earlier start) win, and a zero start is a no-op. 304s keep their status and
// empty body; only this header is added.
func (w *statusWriter) setServerTiming() {
	if w.start.IsZero() || w.Header().Get("Server-Timing") != "" {
		return
	}
	ms := float64(time.Since(w.start)) / float64(time.Millisecond)
	w.Header().Set("Server-Timing", "app;dur="+strconv.FormatFloat(ms, 'f', 1, 64))
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// passwordChangePathAllowed lists the only destinations reachable while a
// temporary password still has to be replaced.
func passwordChangePathAllowed(path string) bool {
	switch path {
	case "/password", "/logout", "/healthz", "/readyz", "/favicon.ico", "/robots.txt", "/legacy/api/password":
		return true
	}
	return strings.HasPrefix(path, "/static/")
}

func sanitizeRequestID(raw string) string {
	if raw == "" || len(raw) > 64 {
		return ""
	}
	for _, c := range raw {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' {
			continue
		}
		return ""
	}
	return raw
}

type staticAsset struct {
	gz []byte
	br []byte
}

// staticHandler serves the embedded static tree with precompressed .gz/.br
// siblings plus an encoding-specific ETag. 性能护栏（AGENTS.md「性能护栏」）：
// 边缘 /static/ 缓存按 $yxq_static_enc 分键，删除预压缩或 ETag 会让跨洋首载
// 退化；改动前必须跑 make perf-budget + make perf-bench 前后对比。
func staticHandler() http.Handler {
	sub, err := fs.Sub(webassets.FS, "static")
	if err != nil {
		panic(err)
	}
	return staticHandlerFS(sub)
}

// staticHandlerFS serves a static tree rooted at fsys. Production passes the
// embedded web/static subtree; tests pass fstest.MapFS with synthetic variants.
// Negotiation is br > gzip > identity; direct requests for a variant file are
// 404 so a compressed payload can never be served as identity.
func staticHandlerFS(fsys fs.FS) http.Handler {
	files := http.StripPrefix("/static/", http.FileServer(http.FS(fsys)))
	assets := make(map[string]staticAsset)
	_ = fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		if strings.HasSuffix(path, ".gz") || strings.HasSuffix(path, ".br") {
			return nil
		}
		var asset staticAsset
		if data, readErr := fs.ReadFile(fsys, path+".gz"); readErr == nil {
			asset.gz = data
		}
		if data, readErr := fs.ReadFile(fsys, path+".br"); readErr == nil {
			asset.br = data
		}
		if asset.gz != nil || asset.br != nil {
			assets[path] = asset
		}
		return nil
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".gz") || strings.HasSuffix(r.URL.Path, ".br") {
			http.NotFound(w, r)
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/static/")
		versioned := r.URL.Query().Get("v") == assetVersion
		if versioned {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=3600")
		}
		asset, hasVariant := assets[path]
		acceptEncoding := r.Header.Get("Accept-Encoding")
		encoding := "identity"
		var body []byte
		switch {
		case asset.br != nil && acceptsBrotli(acceptEncoding):
			encoding, body = "br", asset.br
		case asset.gz != nil && acceptsGzip(acceptEncoding):
			encoding, body = "gzip", asset.gz
		}
		if hasVariant {
			w.Header().Set("Vary", "Accept-Encoding")
		}
		etag := staticETag(path, encoding)
		w.Header().Set("ETag", etag)
		if mediaETagMatches(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if body != nil {
			if ct := mime.TypeByExtension(filepath.Ext(path)); ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			w.Header().Set("Content-Encoding", encoding)
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
			return
		}
		files.ServeHTTP(w, r)
	})
}

// staticETag is stable for one build: assetVersion changes with embedded files,
// the path hash separates files, and the encoding separates br/gzip/identity.
func staticETag(path, encoding string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(path))
	return `"av` + assetVersion + `-` + strconv.FormatUint(uint64(h.Sum32()), 16) + `-` + encoding + `"`
}

// acceptsGzip reports whether the Accept-Encoding header allows gzip.
//
// The rule mirrors the three regex entries of the edge nginx map in
// deploy/nginx/relay-next.conf ($yxq_static_gzip): a bare "gzip" token or a q
// value made only of digits/dots with at least one non-zero digit accepts;
// q=0/0.0 and a q value starting outside [0-9.,] refuse. Anything else (extra
// parameters, malformed q) matches neither map entry and is ignored unless
// another gzip token accepts; a refusal anywhere wins. Only the exact "gzip"
// token counts, so legacy aliases such as "x-gzip" stay identity — the relay
// normalises the header it forwards ($yxq_upstream_ae), which keeps both
// layers deciding identically.
func acceptsGzip(header string) bool {
	return acceptsEncoding(header, "gzip")
}

// acceptsBrotli applies the same exact-token, refusal-wins map rules as gzip
// so edge and origin cannot disagree about a single encoding.
func acceptsBrotli(header string) bool {
	return acceptsEncoding(header, "br")
}

// acceptsEncoding reproduces the nginx maps in deploy/nginx/relay-next.conf
// ($yxq_static_br / $yxq_static_gzip). nginx uses the first matching entry and
// the refusal entry is listed first, so a refused token anywhere in the header
// wins over accepting tokens. A token matching neither entry (extra
// parameters, q=00.0, q=1e3, ...) is ignored and does not veto another token.
//
// The map's [^0-9.,] refusal branch also matches a whitespace character right
// after "q=" once the q=0 branch fails, so "gzip;q= 0.5" refuses while
// "gzip;q =0.5" accepts. Keep this in sync with the nginx maps.
func acceptsEncoding(header, encoding string) bool {
	accepted := false
	for _, token := range strings.Split(header, ",") {
		i := skipEncodingSpace(token, 0)
		if !hasPrefixFoldASCII(token[i:], encoding) {
			continue
		}
		i += len(encoding)
		i = skipEncodingSpace(token, i)
		if i == len(token) {
			accepted = true
			continue
		}
		if token[i] != ';' {
			continue
		}
		i = skipEncodingSpace(token, i+1)
		if i == len(token) || (token[i] != 'q' && token[i] != 'Q') {
			continue
		}
		i = skipEncodingSpace(token, i+1)
		if i == len(token) || token[i] != '=' {
			continue
		}
		switch classifyEncodingQuality(token[i+1:]) {
		case encodingQualityRefused:
			return false
		case encodingQualityAccepted:
			accepted = true
		}
	}
	return accepted
}

type encodingQualityDecision int

const (
	encodingQualityIgnored encodingQualityDecision = iota
	encodingQualityRefused
	encodingQualityAccepted
)

// classifyEncodingQuality applies the map's refusal entry before its accept
// entry to one q value: a value starting outside [0-9.,] (including a leading
// space) refuses, as does a value made only of zeros. Otherwise the value must
// be digits/dots with at least one non-zero digit to accept. Anything else
// matches neither entry and is ignored.
func classifyEncodingQuality(value string) encodingQualityDecision {
	if value == "" {
		return encodingQualityIgnored
	}
	c := value[0]
	if isNginxSpace(c) {
		return encodingQualityRefused
	}
	if c == '0' {
		if zeroEncodingQuality(value) {
			return encodingQualityRefused
		}
	} else if c == ',' {
		return encodingQualityIgnored // commas delimit tokens; unreachable here
	} else if c != '.' && (c < '1' || c > '9') {
		return encodingQualityRefused
	}
	nonZero := false
	for i := 0; i < len(value); i++ {
		c = value[i]
		switch {
		case c >= '0' && c <= '9':
			nonZero = nonZero || c != '0'
		case c == '.':
		case isNginxSpace(c):
			// A q value may end with whitespace, but nothing may follow it.
			for ; i < len(value); i++ {
				if !isNginxSpace(value[i]) {
					return encodingQualityIgnored
				}
			}
		default:
			return encodingQualityIgnored
		}
	}
	if nonZero {
		return encodingQualityAccepted
	}
	return encodingQualityIgnored
}

// zeroEncodingQuality reports whether value is "0" or "0." followed only by
// zeros and trailing whitespace, i.e. the map's q=0 refusal branch.
func zeroEncodingQuality(value string) bool {
	i := 1 // value[0] == '0'
	if i < len(value) && value[i] == '.' {
		i++
		for i < len(value) && value[i] == '0' {
			i++
		}
	}
	i = skipEncodingSpace(value, i)
	return i == len(value)
}

// hasPrefixFoldASCII is strings.HasPrefix with ASCII-only folding, matching
// nginx's ~* flag for the ASCII encoding tokens.
func hasPrefixFoldASCII(s, prefix string) bool {
	if len(s) < len(prefix) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		a, b := s[i], prefix[i]
		if a == b {
			continue
		}
		if a|0x20 != b|0x20 || a|0x20 < 'a' || a|0x20 > 'z' {
			return false
		}
	}
	return true
}

// isNginxSpace matches PCRE's \s. HTTP header values cannot contain most of
// these bytes, but the parser is also exercised directly by tests.
func isNginxSpace(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\v', '\f', '\r':
		return true
	}
	return false
}

func skipEncodingSpace(s string, i int) int {
	for i < len(s) && isNginxSpace(s[i]) {
		i++
	}
	return i
}

// withReadCacheEpoch 在任何**成功的写请求**后递增读缓存世代号（epoch++）：
// 覆盖 /legacy/api/*、/api/*、/admin/*、/media/* 等所有非 GET/HEAD/OPTIONS；
// 排除 /static/、/healthz 与埋点（/legacy/api/track*、/legacy/api/client-events），
// 避免高频埋点把缓存刷穿。4xx/5xx 不 bump。多实例需 pub/sub 传播（见 DECISIONS）。
func (a *App) withReadCacheEpoch(next http.Handler) http.Handler {
	// 路由指标必须紧贴 mux 才能读到 ServeMux 回填的 r.Pattern；本中间件在
	// Handler() 里是最内层包装，所以 pattern 钩子挂这里，不改共享的路由表。
	next = a.withRouteMetrics(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !readCacheEpochWrite(r) {
			next.ServeHTTP(w, r)
			return
		}
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		status := sw.status
		if status == 0 {
			status = http.StatusOK
		}
		if status < 400 {
			a.bumpReadCacheEpoch()
		}
	})
}

// readCacheEpochWrite 判断该请求是否应当触发 epoch++（写方法、非静态/健康/埋点）。
func readCacheEpochWrite(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	path := r.URL.Path
	switch {
	case strings.HasPrefix(path, "/static/"):
		return false
	case path == "/healthz" || path == "/readyz":
		return false
	case strings.HasPrefix(path, "/legacy/api/track"):
		return false
	case path == "/legacy/api/client-events":
		return false
	}
	return true
}
