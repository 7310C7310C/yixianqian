// Package httpserver wires routes, middleware and handlers.
package httpserver

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/7310C7310C/yixianqian/internal/auth"
	"github.com/7310C7310C/yixianqian/internal/config"
	"github.com/7310C7310C/yixianqian/internal/db"
	"github.com/7310C7310C/yixianqian/internal/face"
	"github.com/7310C7310C/yixianqian/internal/media"
	"github.com/7310C7310C/yixianqian/internal/platform"
	"github.com/7310C7310C/yixianqian/internal/tencentface"
)

// App holds the process-wide dependencies shared by all handlers.
type App struct {
	cfg   config.Config
	db    *db.DB
	store media.Store
	// thumbCache 只缓存 ?size=thumb 的字节；nil = 未配置缓存。
	thumbCache *media.ThumbCache
	// webp 编码器只服务缩略图衍生图；nil = WEBP_ENABLED=false 或 cwebp 缺失，
	// 此时 URL/HTML/响应都保持旧行为（只发 JPEG）。
	webp *media.WebPEncoder
	// webpMisses 是 WebP 对象的 404 负缓存，避免每张卡片重复探测 R2。
	webpMisses *webpMissCache
	// webpPutMu 串行化「worker 最后一次 R2 Put」与「删除路径」：删除先拿锁、
	// 标记 webpDeleted，再删对象；worker 拿锁后若已删除则放弃写入。这样不会
	// 出现删除后后台 worker 又把 WebP 写回来的隐私残留。
	webpPutMu sync.Mutex
	// webpDeleted 记录近期删除的 thumbKey（TTL + 容量上限），只在 webpPutMu
	// 内经 markWebPDeleted / webpDeleteMarked 存取。
	webpDeleted webpDeletedIndex
	// WebP 衍生图后台池：队列有界，Close 等 worker 退出，避免子进程泄漏。
	webpJobs     chan webpJob
	webpStop     chan struct{}
	webpStopOnce sync.Once
	webpWG       sync.WaitGroup
	// webpCtx 在 Close 时取消，杀掉正在运行的 cwebp 子进程。
	webpCtx    context.Context
	webpCancel context.CancelFunc
	// webpInline 是测试钩子：同步执行 WebP 任务，便于上传断言。
	webpInline bool
	// siteAssets 缓存公开小图（当前只有小天使二维码），避免匿名请求反复
	// 从 PostgreSQL 读取最多 2MB 的 bytea；上传成功后主动失效。
	siteAssets siteAssetCache
	// 命中/未命中计数（运维观察用，不参与逻辑）。
	thumbCacheHits   atomic.Int64
	thumbCacheMisses atomic.Int64
	// 轻量 Prometheus 指标（无外部依赖）：请求量、错误量、SSE 连接数。
	metricRequests atomic.Int64
	metric4xx      atomic.Int64
	metric5xx      atomic.Int64
	metricSSE      atomic.Int64
	// routeMetrics 按 ServeMux pattern 聚合请求量/时延（/metrics 用）；
	// 零值可用，&App{} 的单测也能直接记录。
	routeMetrics routeMetrics
	tpl          *Templates
	log          *slog.Logger
	csrf         *auth.CSRF
	trusted      []netip.Prefix
	clock        platform.Clock

	// faceProbe 在照片上传后同步运行；失败只记日志，不阻断上传。
	faceProbe face.Probe
	// faceCompliance 是腾讯云照片合规判定（图像标签 + 静默活体）；nil =
	// 未启用。它只影响 has_face，不产生人脸几何。
	faceCompliance face.Compliance

	loginIPLimiter    *auth.Limiter
	loginPhoneLimiter *auth.Limiter
	activationLimiter *auth.Limiter
	uploadLimiter     *auth.Limiter
	// profilePasswordLimiter 限制「修改手机号需当前密码」的验证尝试，避免
	// 已登录会话被用来爆破账号密码。
	profilePasswordLimiter *auth.Limiter

	hashSem  chan struct{}
	mediaSem chan struct{}
	// faceSem 限制本地人脸检测并发；它独立于 mediaSem，避免慢 probe
	// 让普通上传排队超时（429）。
	faceSem chan struct{}

	// registrationFaceProbeBudget 是注册响应前同步检测的总预算；默认
	// maxRegistrationFaceProbeBudget，测试可缩短。
	registrationFaceProbeBudget time.Duration

	// notifier 为 SSE 通知流提供 LISTEN/NOTIFY 唤醒；database 为 nil 的
	// 纯 handler 单测里保持 nil，流退回 15 秒兜底轮询。
	notifier *db.NotificationHub

	// SSE 连接登记：限制单账号并发流，并让 Shutdown 主动通知客户端重连。
	sseMu       sync.Mutex
	sseConns    map[int64]int
	sseShutdown chan struct{}
	sseStopOnce sync.Once

	// homeInflight/cardsInflight 合并同一用户同一查询的并发重复构建。
	homeInflight  inflightGroup
	cardsInflight inflightGroup
	// readCache 是批次9 的 10s 成功响应缓存（home+cards **共享**同一实例与同一份
	// 32MiB/1024 条总预算，避免两接口各自 32MiB）。
	readCache *readCache

	// photoGrants 记住「哪些 /cards/photo 媒体曾下发给哪个 viewer」，让牌堆里
	// 尚未建立点赞/活动关系的候选照片可被本人短时读取；默认拒绝，见 photo_grants.go。
	photoGrants *photoGrantStore

	// auditExportMax 仅测试可覆盖审计 CSV 导出上限；<=0 时用 adminAuditExportMax。
	auditExportMax int
	// latestMigrationVersion 仅测试可替换；nil 时读取 embed migrations 的最大版本。
	latestMigrationVersion func() (int64, error)
}

const (
	// 必须覆盖最坏排队：队列 32 / 2 worker = 最多 16 个 job 在前，
	// 每个 job 60s 超时，再加当前 job 本身与一个 job 的安全余量，共
	// 18×60s=1080s。若 TTL 短于排队上界，删除前已入队但尚未启动的 job
	// 可能在墓碑过期后把 WebP 写回。
	webpDeletedTTL = (webpQueueSize/webpWorkers + 2) * webpJobTimeout
	// 有界：只保留近期删除的 thumbKey，避免墓碑集合长期增长。
	webpDeletedLimit = 4096
)

// webpDeletedIndex 是带 TTL 与容量上限的删除墓碑集合，零值可用（&App{} 的
// 单测无需初始化）。它不是并发安全的：调用方必须持有 App.webpPutMu，使墓碑
// 标记、worker 的 tombstone 检查与最终 R2 Put、删除对象处于同一临界区。
type webpDeletedIndex struct {
	entries map[string]time.Time
}

// markWebPDeleted 记录 thumbKey 的删除时间；调用方必须持有 webpPutMu。
func (a *App) markWebPDeleted(thumbKey string) {
	if thumbKey == "" {
		return
	}
	a.webpDeleted.mark(thumbKey, time.Now())
}

// webpDeleteMarked 报告 thumbKey 是否仍在删除 TTL 内；调用方必须持有
// webpPutMu（与 markWebPDeleted 同一把锁）。
func (a *App) webpDeleteMarked(thumbKey string) bool {
	return a.webpDeleted.marked(thumbKey, time.Now())
}

// mark 先清理过期条目；容量满时淘汰最旧的一条，保证集合有界。
func (x *webpDeletedIndex) mark(key string, now time.Time) {
	if x.entries == nil {
		x.entries = make(map[string]time.Time, 64)
	}
	x.prune(now)
	if _, ok := x.entries[key]; !ok {
		for len(x.entries) >= webpDeletedLimit {
			x.evictOldest()
		}
	}
	x.entries[key] = now
}

// marked 惰性清理被命中且已过期的条目；过期视为未删除。
func (x *webpDeletedIndex) marked(key string, now time.Time) bool {
	at, ok := x.entries[key]
	if !ok {
		return false
	}
	if now.Sub(at) >= webpDeletedTTL {
		delete(x.entries, key)
		return false
	}
	return true
}

func (x *webpDeletedIndex) prune(now time.Time) {
	for key, at := range x.entries {
		if now.Sub(at) >= webpDeletedTTL {
			delete(x.entries, key)
		}
	}
}

func (x *webpDeletedIndex) evictOldest() {
	oldestKey := ""
	var oldest time.Time
	for key, at := range x.entries {
		if oldestKey == "" || at.Before(oldest) {
			oldestKey, oldest = key, at
		}
	}
	if oldestKey != "" {
		delete(x.entries, oldestKey)
	}
}

// New loads templates and constructs the application.
func New(cfg config.Config, database *db.DB, store media.Store, logger *slog.Logger) (*App, error) {
	// Directly-constructed Config values in tests may omit optional limits.
	if cfg.MaxHashes <= 0 {
		cfg.MaxHashes = 2
	}
	if cfg.MaxMedia <= 0 {
		cfg.MaxMedia = 1
	}
	if cfg.MediaMaxPixels <= 0 {
		cfg.MediaMaxPixels = media.DefaultMaxPixels
	}
	if cfg.MediaMaxDim <= 0 {
		cfg.MediaMaxDim = media.DefaultMaxDimension
	}
	// 照片配额日界时区：Load() 已校验；直接构造 Config 的测试/工具也走同一
	// 默认与校验，非法值直接拒绝启动（决策 44）。
	if cfg.PhotoQuotaLocation == nil {
		name := cfg.PhotoQuotaTZ
		if name == "" {
			name = "Asia/Shanghai"
		}
		loc, err := time.LoadLocation(name)
		if err != nil {
			return nil, fmt.Errorf("httpserver: photo quota timezone %q: %w", name, err)
		}
		cfg.PhotoQuotaLocation = loc
	}
	tpl, err := LoadTemplates()
	if err != nil {
		return nil, err
	}
	trusted, err := platform.ParseTrustedProxies(strings.Join(cfg.TrustedProxies, ","))
	if err != nil {
		return nil, fmt.Errorf("httpserver: trusted proxies: %w", err)
	}
	probe, err := face.NewPythonProbe(cfg.FaceProbeCmd, cfg.FaceProbeTimeout)
	if err != nil {
		return nil, fmt.Errorf("httpserver: face probe: %w", err)
	}
	probe.ModelPath = cfg.FaceModelPath
	// 腾讯云照片合规判定：默认关闭。任一腾讯开关为 true 时必须带齐凭证，
	// 否则拒绝启动（DECISIONS §1.3）；运行期外部错误仍 fail-open。凭证不写日志。
	if (cfg.TencentFaceEnabled || cfg.TencentFaceBackfill) &&
		(strings.TrimSpace(cfg.TencentSecretID) == "" || strings.TrimSpace(cfg.TencentSecretKey) == "") {
		return nil, fmt.Errorf("httpserver: Tencent face enabled without credentials (TENCENT_SECRET_ID/TENCENT_SECRET_KEY)")
	}
	var faceCompliance face.Compliance
	if cfg.TencentFaceEnabled {
		checker, err := tencentface.NewChecker(tencentface.Options{
			SecretID:  cfg.TencentSecretID,
			SecretKey: cfg.TencentSecretKey,
			Region:    cfg.TencentRegion,
			Timeout:   cfg.TencentFaceTimeout,
			Logger:    logger,
		})
		if err != nil {
			return nil, fmt.Errorf("httpserver: tencent face: %w", err)
		}
		if !checker.Configured() {
			return nil, fmt.Errorf("httpserver: tencent face enabled without credentials")
		}
		faceCompliance = checker
	}
	var notifier *db.NotificationHub
	if database != nil {
		notifier = db.NewNotificationHub(context.Background(), database.DSN(), logger)
	}
	// 性能护栏（AGENTS.md「性能护栏」）：thumbCache 与 readCache 都是有界优化，
	// 初始化失败必须降级而不是拒绝启动；改动须保留预算/epoch 语义并跑 perf-bench。
	thumbCache, cacheErr := media.NewThumbCache(cfg.MediaCacheDir, cfg.MediaCacheBytes)
	if cacheErr != nil {
		// 批次9：缓存目录不可写/不存在时降级关闭，不得拒绝启动（批次8 曾因此
		// 部署失败）。缓存是纯优化，失败只影响命中率。
		logger.Warn("thumb cache disabled", "dir", cfg.MediaCacheDir, "error", cacheErr)
		thumbCache = nil
	}
	if thumbCache != nil {
		entries, bytes := thumbCache.Stats()
		logger.Info("thumb cache ready", "dir", cfg.MediaCacheDir, "limit_bytes", cfg.MediaCacheBytes,
			"entries", entries, "bytes", bytes)
	}
	// WebP 衍生图是纯优化：缺 cwebp 时在启动期降级为 JPEG-only，而不是拒绝
	// 启动或让每次上传都尝试失败的子进程。
	var webpEncoder *media.WebPEncoder
	if cfg.WebPEnabled {
		webpEncoder = media.NewWebPEncoder(cfg.WebPBinary, cfg.WebPQuality, cfg.WebPTimeout)
		if !webpEncoder.Available() {
			logger.Warn("webp encoder unavailable; serving jpeg only", "binary", cfg.WebPBinary)
			webpEncoder = nil
		}
	}

	app := &App{
		cfg:                         cfg,
		db:                          database,
		store:                       store,
		thumbCache:                  thumbCache,
		webp:                        webpEncoder,
		webpMisses:                  newWebPMissCache(webpMissTTL, webpMissCap),
		readCache:                   newReadCacheFromConfig(cfg),
		tpl:                         tpl,
		log:                         logger,
		csrf:                        auth.NewCSRF(cfg.CSRFKey(), 2*time.Hour),
		trusted:                     trusted,
		clock:                       platform.SystemClock{},
		faceProbe:                   probe,
		faceCompliance:              faceCompliance,
		loginIPLimiter:              auth.NewLimiter(20, 15*time.Minute),
		loginPhoneLimiter:           auth.NewLimiter(10, 15*time.Minute),
		activationLimiter:           auth.NewLimiter(10, time.Hour),
		uploadLimiter:               auth.NewLimiter(60, time.Hour),
		profilePasswordLimiter:      auth.NewLimiter(10, 15*time.Minute),
		hashSem:                     make(chan struct{}, cfg.MaxHashes),
		mediaSem:                    make(chan struct{}, cfg.MaxMedia),
		faceSem:                     make(chan struct{}, maxConcurrentFaceProbes),
		registrationFaceProbeBudget: maxRegistrationFaceProbeBudget,
		notifier:                    notifier,
		sseConns:                    make(map[int64]int),
		sseShutdown:                 make(chan struct{}),
	}
	app.photoGrants = newPhotoGrantStore(defaultPhotoGrantTTL, defaultPhotoGrantMaxViewers,
		defaultPhotoGrantMaxTargets, app.clock.Now)
	app.startWebPWorkers()
	return app, nil
}

// Close releases background resources owned by the app. Callers that build an
// App in tests must call it so the LISTEN connection does not outlive the DB.
func (a *App) Close() {
	a.stopWebP()
	a.ShutdownSSE()
	if a.notifier != nil {
		a.notifier.Close()
	}
}

// ShutdownSSE tells connected SSE handlers to send a reconnect event and
// return, so http.Server.Shutdown does not have to wait for the full timeout
// and force-close every stream.
func (a *App) ShutdownSSE() {
	a.sseStopOnce.Do(func() { close(a.sseShutdown) })
}

const maxSSEConnsPerUser = 3

func (a *App) acquireSSE(userID int64) bool {
	a.sseMu.Lock()
	defer a.sseMu.Unlock()
	if a.sseConns[userID] >= maxSSEConnsPerUser {
		return false
	}
	a.sseConns[userID]++
	a.metricSSE.Add(1)
	return true
}

func (a *App) releaseSSE(userID int64) {
	a.sseMu.Lock()
	defer a.sseMu.Unlock()
	if n := a.sseConns[userID]; n > 1 {
		a.sseConns[userID] = n - 1
	} else {
		delete(a.sseConns, userID)
	}
	a.metricSSE.Add(-1)
}

// acquireGate bounds expensive in-process work (Argon2, image decode). The
// caller must release exactly once when it returns true.
func (a *App) acquireGate(w http.ResponseWriter, r *http.Request, sem chan struct{}, timeout time.Duration) bool {
	select {
	case sem <- struct{}{}:
		return true
	case <-time.After(timeout):
		a.renderError(w, r, http.StatusTooManyRequests, "系统繁忙", "目前请求较多，请稍后再试。")
		return false
	case <-r.Context().Done():
		return false
	}
}

func (a *App) acquireGateAPI(w http.ResponseWriter, r *http.Request, sem chan struct{}, timeout time.Duration) bool {
	select {
	case sem <- struct{}{}:
		return true
	case <-time.After(timeout):
		writeAPIError(w, http.StatusTooManyRequests, "busy", "目前请求较多，请稍后再试。")
		return false
	case <-r.Context().Done():
		return false
	}
}

func releaseGate(sem chan struct{}) { <-sem }

func (a *App) acquireHash(w http.ResponseWriter, r *http.Request) bool {
	return a.acquireGate(w, r, a.hashSem, 2*time.Second)
}

// acquireHashQuiet 只做 Argon2 并发限流，不直接写响应，方便共用调用方
// 按 HTML 或 legacy JSON 自己渲染失败结果。
func (a *App) acquireHashQuiet(r *http.Request) (ok, busy bool) {
	select {
	case a.hashSem <- struct{}{}:
		return true, false
	case <-time.After(2 * time.Second):
		return false, true
	case <-r.Context().Done():
		return false, false
	}
}

func (a *App) releaseHash() { releaseGate(a.hashSem) }

func (a *App) acquireMedia(w http.ResponseWriter, r *http.Request, api bool) bool {
	if api {
		return a.acquireGateAPI(w, r, a.mediaSem, 2*time.Second)
	}
	return a.acquireGate(w, r, a.mediaSem, 2*time.Second)
}

func (a *App) releaseMedia() { releaseGate(a.mediaSem) }
