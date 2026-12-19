// Package config is the single entry point for environment configuration.
package config

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	// 内嵌 tzdata：PHOTO_QUOTA_TZ 的日界必须与部署机是否安装 tzdata 无关，
	// 精简容器或 scratch 镜像也要能 LoadLocation("Asia/Shanghai")。
	_ "time/tzdata"

	"github.com/7310C7310C/yixianqian/internal/platform"
)

const (
	defaultTrustedProxy = "45.125.16.205"
	// Sessions live until the password changes: a long TTL keeps the cookie
	// (and DB row) valid across long gaps, and the middleware slides the
	// expiry forward on use. Password changes still revoke other sessions.
	defaultSessionTTL      = 87600 * time.Hour // 10 years
	defaultAdminSessionTTL = time.Duration(0)  // 0 disables the extra admin cap
	defaultActivationTTL   = 24 * time.Hour
	defaultDBMaxConns      = 20
	defaultDBMinConns      = 2
	defaultMediaMaxBytes   = 10 << 20
	defaultMediaCacheBytes = 256 << 20
	defaultThumbSize       = 512
	defaultMaxHashes       = 2
	defaultMaxMedia        = 1
	// defaultMediaPixels is 12.5 MP: iPhone's 12 MP frame is 4032×3024
	// (12,192,768 pixels), which the old 12 MP cap rejected. The 12.5 MP
	// ceiling keeps a margin above that frame without allowing much larger
	// images.
	defaultMediaPixels   = 12_500_000
	defaultMediaDim      = 8000
	defaultFaceProbeCmd  = "python3 tools/face_probe.py"
	defaultFaceProbeTime = 8 * time.Second
	// WebP 衍生图：只在 cwebp 可用时生成/协商；缺失时静默回落 JPEG。
	defaultWebPQuality = 80
	defaultWebPBinary  = "cwebp"
	defaultWebPTimeout = 10 * time.Second
	// defaultTencentFaceTimeout 覆盖一次完整合规判定（标签 + 活体两次调用）。
	defaultTencentFaceTimeout = 8 * time.Second
	defaultTencentRegion      = "ap-guangzhou"
)

// Config holds every runtime setting. Secrets are never logged.
type Config struct {
	AppEnv              string
	HTTPAddr            string
	BaseURL             string
	DatabaseURL         string
	SessionSecret       string
	CSRFSecret          string
	PIISecret           string
	SessionCookieName   string
	SessionCookieSecure bool
	SessionTTL          time.Duration
	// AdminSessionTTL optionally caps the absolute age of a session used for
	// /admin routes. Zero (the default) disables the extra cap: admin access
	// follows the normal session lifetime and password-change revocation.
	AdminSessionTTL time.Duration
	DBMaxConns      int
	DBMinConns      int
	TrustedProxies  []string
	AutoMigrate     bool
	// ActivityRosterDisabled hides the signup roster behind a count-only view.
	// Default false (count-only) is the privacy-preserving behaviour; set
	// ACTIVITY_ROSTER_ENABLED=true to restore the v1 roster.
	ActivityRosterDisabled bool

	R2Endpoint        string
	R2Region          string
	R2AccessKeyID     string
	R2SecretAccessKey string
	R2Bucket          string
	R2Secure          bool

	MediaMaxBytes  int64
	MediaThumbSize int
	// MediaCacheDir 为空表示不做缩略图磁盘缓存；MediaCacheBytes 是缓存上限（字节）。
	MediaCacheDir   string
	MediaCacheBytes int64
	// ReadCacheTTL/Items 控制 /legacy/api/home、/cards 的进程内成功响应缓存
	// （批次9）。TTL<=0 关闭；Items 为 LRU 容量上限。
	ReadCacheEnabled bool
	ReadCacheTTL     time.Duration
	ReadCacheItems   int
	ReadCacheBytes   int64
	MediaMaxPixels   int64
	MediaMaxDim      int
	// WebP 衍生图：WEBP_ENABLED=false 或 cwebp 缺失时只服务 JPEG。
	// Quality 只影响衍生图，不影响原图；Timeout 限制单次 cwebp 子进程。
	WebPEnabled bool
	WebPQuality int
	WebPBinary  string
	WebPTimeout time.Duration
	// PPROFAddr 非空时在独立 listener 暴露 net/http/pprof；只允许 loopback。
	PPROFAddr string
	// HEIC/HEIF 通过 heif-convert 子进程转 PNG 后进入统一 JPEG 管线；
	// 关闭时保持旧的「请转 JPEG」提示。ConvertPath 默认 heif-convert。
	HEICEnabled     bool
	HEIFConvertPath string
	HEICTimeout     time.Duration
	MaxHashes       int
	MaxMedia        int
	ActivationTTL   time.Duration

	// PhotoDailyLimit 是每账号每自然日可上传的照片数（v1 PHOTO_DAILY_LIMIT 语义）；
	// 0 关闭限制。PhotoQuotaLocation 是判定自然日边界的时区（默认 Asia/Shanghai），
	// 不使用服务器本地时区。
	PhotoDailyLimit    int
	PhotoQuotaTZ       string
	PhotoQuotaLocation *time.Location

	// FaceProbeCmd 是本地人脸检测命令（空格分隔，图片路径追加在末尾）。
	// FaceProbeTimeout 是单张照片检测超时；失败只记录并放行上传。
	FaceProbeCmd     string
	FaceProbeTimeout time.Duration
	// FaceModelPath 是本地人脸检测脚本的模型路径覆盖（FACE_MODEL_PATH，可选）。
	FaceModelPath string

	// TencentFaceEnabled 打开腾讯云「照片合规判定」（图像标签 + 静默活体）。
	// TencentSecretID/Key 只从环境变量读；任一开关 true 但缺凭证时启动拒绝，
	// 运行期外部错误仍 fail-open。
	// TencentFaceBackfill 只对 cmd/facebackfill 生效：默认关闭，避免历史
	// 照片批量调用产生费用。
	TencentFaceEnabled  bool
	TencentFaceBackfill bool
	TencentSecretID     string
	TencentSecretKey    string
	TencentRegion       string
	TencentFaceTimeout  time.Duration

	LogLevel  slog.Level
	LogFormat string

	// AuditRetentionDays controls audit_log pruning. 0 disables pruning.
	AuditRetentionDays int
}

// Load reads configuration from the process environment.
func Load() (Config, error) { return LoadFrom(os.Getenv) }

// LoadFrom is Load with an injectable getter, used by tests.
func LoadFrom(getenv func(string) string) (Config, error) {
	get := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}

	var errs []error
	cfg := Config{
		AppEnv:            get("APP_ENV", "development"),
		HTTPAddr:          get("HTTP_ADDR", ":8080"),
		BaseURL:           get("BASE_URL", "http://localhost:8080"),
		DatabaseURL:       get("DATABASE_URL", ""),
		SessionSecret:     get("SESSION_SECRET", ""),
		CSRFSecret:        get("CSRF_SECRET", ""),
		PIISecret:         get("PII_SECRET", ""),
		SessionCookieName: get("SESSION_COOKIE_NAME", "yxq_session"),
		R2Endpoint:        get("R2_ENDPOINT", ""),
		R2Region:          get("R2_REGION", "auto"),
		R2AccessKeyID:     get("R2_ACCESS_KEY_ID", ""),
		R2SecretAccessKey: get("R2_SECRET_ACCESS_KEY", ""),
		R2Bucket:          get("R2_BUCKET", ""),
		LogFormat:         strings.ToLower(get("LOG_FORMAT", "json")),
		FaceProbeCmd:      get("FACE_PROBE_CMD", defaultFaceProbeCmd),
		FaceModelPath:     get("FACE_MODEL_PATH", ""),
	}

	if cfg.DatabaseURL == "" {
		errs = append(errs, errors.New("config: DATABASE_URL is required"))
	}
	if len(cfg.SessionSecret) < 32 {
		errs = append(errs, errors.New("config: SESSION_SECRET must be at least 32 characters"))
	}
	if cfg.CSRFSecret != "" && len(cfg.CSRFSecret) < 32 {
		errs = append(errs, errors.New("config: CSRF_SECRET must be at least 32 characters when set"))
	}
	if isPlaceholderSecret(cfg.SessionSecret) {
		errs = append(errs, errors.New("config: SESSION_SECRET still looks like a placeholder; generate with openssl rand -base64 48"))
	}
	if cfg.CSRFSecret != "" && isPlaceholderSecret(cfg.CSRFSecret) {
		errs = append(errs, errors.New("config: CSRF_SECRET still looks like a placeholder; generate with openssl rand -base64 48"))
	}
	if cfg.PIISecret != "" && len(cfg.PIISecret) < 32 {
		errs = append(errs, errors.New("config: PII_SECRET must be at least 32 characters when set"))
	}
	if cfg.PIISecret != "" && isPlaceholderSecret(cfg.PIISecret) {
		errs = append(errs, errors.New("config: PII_SECRET still looks like a placeholder; generate with openssl rand -base64 48"))
	}

	base, err := url.Parse(cfg.BaseURL)
	if err != nil || base.Scheme == "" || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") {
		errs = append(errs, fmt.Errorf("config: BASE_URL must be an absolute http(s) URL, got %q", cfg.BaseURL))
	} else if base.RawQuery != "" || base.Fragment != "" || (base.Path != "" && base.Path != "/") {
		errs = append(errs, errors.New("config: BASE_URL must be an origin without path, query or fragment"))
	} else {
		cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	}

	if err := validateCookieName(cfg.SessionCookieName); err != nil {
		errs = append(errs, err)
	}

	if v, err := parseBool(getenv("SESSION_COOKIE_SECURE"), true); err != nil {
		errs = append(errs, fmt.Errorf("config: SESSION_COOKIE_SECURE: %w", err))
	} else {
		cfg.SessionCookieSecure = v
	}
	if v, err := parseBool(getenv("AUTO_MIGRATE"), true); err != nil {
		errs = append(errs, fmt.Errorf("config: AUTO_MIGRATE: %w", err))
	} else {
		cfg.AutoMigrate = v
	}
	if v, err := parseBool(getenv("ACTIVITY_ROSTER_ENABLED"), false); err != nil {
		errs = append(errs, fmt.Errorf("config: ACTIVITY_ROSTER_ENABLED: %w", err))
	} else {
		cfg.ActivityRosterDisabled = !v
	}

	if v, err := parseDuration(getenv("SESSION_TTL"), defaultSessionTTL); err != nil {
		errs = append(errs, fmt.Errorf("config: SESSION_TTL: %w", err))
	} else {
		cfg.SessionTTL = v
	}
	if v, err := parseDuration(getenv("ACTIVATION_TTL"), defaultActivationTTL); err != nil {
		errs = append(errs, fmt.Errorf("config: ACTIVATION_TTL: %w", err))
	} else {
		cfg.ActivationTTL = v
	}
	if cfg.SessionTTL <= 0 || cfg.SessionTTL > 87600*time.Hour {
		errs = append(errs, errors.New("config: SESSION_TTL must be between 1s and 87600h"))
	}
	if v, err := parseDuration(getenv("ADMIN_SESSION_TTL"), defaultAdminSessionTTL); err != nil {
		errs = append(errs, fmt.Errorf("config: ADMIN_SESSION_TTL: %w", err))
	} else {
		cfg.AdminSessionTTL = v
	}
	if cfg.AdminSessionTTL < 0 || cfg.AdminSessionTTL > 24*time.Hour {
		errs = append(errs, errors.New("config: ADMIN_SESSION_TTL must be 0 (disabled) or between 1s and 24h"))
	}
	if cfg.ActivationTTL <= 0 || cfg.ActivationTTL > 30*24*time.Hour {
		errs = append(errs, errors.New("config: ACTIVATION_TTL must be between 1s and 720h"))
	}

	if v, err := parseInt64(getenv("DB_MAX_CONNS"), defaultDBMaxConns); err != nil {
		errs = append(errs, fmt.Errorf("config: DB_MAX_CONNS: %w", err))
	} else {
		cfg.DBMaxConns = int(v)
	}
	if cfg.DBMaxConns < 1 || cfg.DBMaxConns > 200 {
		errs = append(errs, errors.New("config: DB_MAX_CONNS must be between 1 and 200"))
	}
	if v, err := parseInt64(getenv("DB_MIN_CONNS"), defaultDBMinConns); err != nil {
		errs = append(errs, fmt.Errorf("config: DB_MIN_CONNS: %w", err))
	} else {
		cfg.DBMinConns = int(v)
	}
	if cfg.DBMinConns < 0 || cfg.DBMinConns > cfg.DBMaxConns {
		errs = append(errs, errors.New("config: DB_MIN_CONNS must be between 0 and DB_MAX_CONNS"))
	}

	if v, err := parseInt64(getenv("MEDIA_MAX_BYTES"), defaultMediaMaxBytes); err != nil {
		errs = append(errs, fmt.Errorf("config: MEDIA_MAX_BYTES: %w", err))
	} else {
		cfg.MediaMaxBytes = v
	}
	if cfg.MediaMaxBytes < 1<<20 || cfg.MediaMaxBytes > 64<<20 {
		errs = append(errs, errors.New("config: MEDIA_MAX_BYTES must be between 1 MiB and 64 MiB"))
	}
	if v, err := parseInt64(getenv("MEDIA_THUMB_SIZE"), defaultThumbSize); err != nil {
		errs = append(errs, fmt.Errorf("config: MEDIA_THUMB_SIZE: %w", err))
	} else {
		cfg.MediaThumbSize = int(v)
	}
	if cfg.MediaThumbSize < 32 || cfg.MediaThumbSize > 2048 {
		errs = append(errs, errors.New("config: MEDIA_THUMB_SIZE must be between 32 and 2048"))
	}
	if v, err := parseInt64(getenv("MEDIA_MAX_PIXELS"), defaultMediaPixels); err != nil {
		errs = append(errs, fmt.Errorf("config: MEDIA_MAX_PIXELS: %w", err))
	} else {
		cfg.MediaMaxPixels = v
	}
	if cfg.MediaMaxPixels < 1_000_000 || cfg.MediaMaxPixels > 24_000_000 {
		errs = append(errs, errors.New("config: MEDIA_MAX_PIXELS must be between 1000000 and 24000000"))
	}
	if v, err := parseInt64(getenv("MEDIA_MAX_DIMENSION"), defaultMediaDim); err != nil {
		errs = append(errs, fmt.Errorf("config: MEDIA_MAX_DIMENSION: %w", err))
	} else {
		cfg.MediaMaxDim = int(v)
	}
	if v, err := parseBool(getenv("HEIC_ENABLED"), true); err != nil {
		errs = append(errs, fmt.Errorf("config: HEIC_ENABLED: %w", err))
	} else {
		cfg.HEICEnabled = v
	}
	cfg.HEIFConvertPath = get("HEIF_CONVERT_PATH", "heif-convert")
	if v, err := parseDuration(getenv("HEIC_TIMEOUT"), 20*time.Second); err != nil {
		errs = append(errs, fmt.Errorf("config: HEIC_TIMEOUT: %w", err))
	} else {
		cfg.HEICTimeout = v
	}
	if cfg.HEICTimeout < time.Second || cfg.HEICTimeout > time.Minute {
		errs = append(errs, errors.New("config: HEIC_TIMEOUT must be between 1s and 60s"))
	}
	if cfg.MediaMaxDim < 1000 || cfg.MediaMaxDim > 12000 {
		errs = append(errs, errors.New("config: MEDIA_MAX_DIMENSION must be between 1000 and 12000"))
	}
	if v, err := parseBool(getenv("WEBP_ENABLED"), true); err != nil {
		errs = append(errs, fmt.Errorf("config: WEBP_ENABLED: %w", err))
	} else {
		cfg.WebPEnabled = v
	}
	if v, err := parseInt64(getenv("WEBP_QUALITY"), defaultWebPQuality); err != nil {
		errs = append(errs, fmt.Errorf("config: WEBP_QUALITY: %w", err))
	} else {
		cfg.WebPQuality = int(v)
	}
	if cfg.WebPQuality < 1 || cfg.WebPQuality > 100 {
		errs = append(errs, errors.New("config: WEBP_QUALITY must be between 1 and 100"))
	}
	cfg.WebPBinary = strings.TrimSpace(get("WEBP_BIN", defaultWebPBinary))
	if cfg.WebPBinary == "" {
		errs = append(errs, errors.New("config: WEBP_BIN must not be empty"))
	}
	if v, err := parseDuration(getenv("WEBP_TIMEOUT"), defaultWebPTimeout); err != nil {
		errs = append(errs, fmt.Errorf("config: WEBP_TIMEOUT: %w", err))
	} else {
		cfg.WebPTimeout = v
	}
	if cfg.WebPTimeout < time.Second || cfg.WebPTimeout > time.Minute {
		errs = append(errs, errors.New("config: WEBP_TIMEOUT must be between 1s and 60s"))
	}
	// pprof 只允许 loopback，避免把堆/协程快照暴露到公网。
	cfg.PPROFAddr = strings.TrimSpace(getenv("PPROF_ADDR"))
	if cfg.PPROFAddr != "" {
		host, _, err := net.SplitHostPort(cfg.PPROFAddr)
		if err != nil {
			errs = append(errs, fmt.Errorf("config: PPROF_ADDR: %w", err))
		} else if host != "127.0.0.1" && host != "localhost" && host != "::1" {
			errs = append(errs, errors.New("config: PPROF_ADDR must bind to loopback (127.0.0.1, localhost or ::1)"))
		}
	}
	// 缩略图磁盘缓存（只缓存 thumb，原图不落盘）：目录为空=关闭；上限默认 256MiB。
	cfg.MediaCacheDir = strings.TrimSpace(getenv("MEDIA_CACHE_DIR"))
	if v, err := parseInt64(getenv("MEDIA_CACHE_BYTES"), defaultMediaCacheBytes); err != nil {
		errs = append(errs, fmt.Errorf("config: MEDIA_CACHE_BYTES: %w", err))
	} else {
		cfg.MediaCacheBytes = v
	}
	if cfg.MediaCacheBytes < 16<<20 || cfg.MediaCacheBytes > 4<<30 {
		errs = append(errs, errors.New("config: MEDIA_CACHE_BYTES must be between 16 MiB and 4 GiB"))
	}
	if v, err := parseBool(getenv("READ_CACHE_ENABLED"), true); err != nil {
		errs = append(errs, fmt.Errorf("config: READ_CACHE_ENABLED: %w", err))
	} else {
		cfg.ReadCacheEnabled = v
	}
	if v, err := parseDuration(getenv("READ_CACHE_TTL"), 10*time.Second); err != nil {
		errs = append(errs, fmt.Errorf("config: READ_CACHE_TTL: %w", err))
	} else {
		cfg.ReadCacheTTL = v
	}
	if cfg.ReadCacheTTL < 0 || cfg.ReadCacheTTL > 60*time.Second {
		errs = append(errs, errors.New("config: READ_CACHE_TTL must be between 0 and 60s"))
	}
	if v, err := parseInt64(getenv("READ_CACHE_ITEMS"), 1024); err != nil {
		errs = append(errs, fmt.Errorf("config: READ_CACHE_ITEMS: %w", err))
	} else {
		cfg.ReadCacheItems = int(v)
	}
	if cfg.ReadCacheItems < 0 || cfg.ReadCacheItems > 100000 {
		errs = append(errs, errors.New("config: READ_CACHE_ITEMS must be between 0 and 100000"))
	}
	if v, err := parseInt64(getenv("READ_CACHE_BYTES"), 32<<20); err != nil {
		errs = append(errs, fmt.Errorf("config: READ_CACHE_BYTES: %w", err))
	} else {
		cfg.ReadCacheBytes = v
	}
	// 硬上限 64MiB：home+cards 共享这一份预算，配合 unit 768M 内存限制（含副本/GC 余量）。
	if cfg.ReadCacheBytes > 64<<20 {
		cfg.ReadCacheBytes = 64 << 20
	}
	if cfg.ReadCacheBytes < 0 {
		errs = append(errs, errors.New("config: READ_CACHE_BYTES must not be negative"))
	}
	if v, err := parseInt64(getenv("MAX_CONCURRENT_HASHES"), defaultMaxHashes); err != nil {
		errs = append(errs, fmt.Errorf("config: MAX_CONCURRENT_HASHES: %w", err))
	} else {
		cfg.MaxHashes = int(v)
	}
	if cfg.MaxHashes < 1 || cfg.MaxHashes > 16 {
		errs = append(errs, errors.New("config: MAX_CONCURRENT_HASHES must be between 1 and 16"))
	}
	if v, err := parseInt64(getenv("MAX_CONCURRENT_MEDIA"), defaultMaxMedia); err != nil {
		errs = append(errs, fmt.Errorf("config: MAX_CONCURRENT_MEDIA: %w", err))
	} else {
		cfg.MaxMedia = int(v)
	}
	if cfg.MaxMedia < 1 || cfg.MaxMedia > 4 {
		errs = append(errs, errors.New("config: MAX_CONCURRENT_MEDIA must be between 1 and 4"))
	}
	if v, err := parseDuration(getenv("FACE_PROBE_TIMEOUT"), defaultFaceProbeTime); err != nil {
		errs = append(errs, fmt.Errorf("config: FACE_PROBE_TIMEOUT: %w", err))
	} else {
		cfg.FaceProbeTimeout = v
	}
	if cfg.FaceProbeTimeout < time.Second || cfg.FaceProbeTimeout > time.Minute {
		errs = append(errs, errors.New("config: FACE_PROBE_TIMEOUT must be between 1s and 60s"))
	}

	// 照片每日上传配额（PM 2026-10-28，决策 44）：v1 语义，0 关闭。
	if v, err := parseInt64(getenv("PHOTO_DAILY_LIMIT"), 10); err != nil {
		errs = append(errs, fmt.Errorf("config: PHOTO_DAILY_LIMIT: %w", err))
	} else {
		cfg.PhotoDailyLimit = int(v)
	}
	if cfg.PhotoDailyLimit < 0 {
		errs = append(errs, errors.New("config: PHOTO_DAILY_LIMIT must be >= 0 (0 disables the limit)"))
	}
	cfg.PhotoQuotaTZ = get("PHOTO_QUOTA_TZ", "Asia/Shanghai")
	if loc, err := time.LoadLocation(cfg.PhotoQuotaTZ); err != nil {
		errs = append(errs, fmt.Errorf("config: PHOTO_QUOTA_TZ: %w", err))
	} else {
		cfg.PhotoQuotaLocation = loc
	}

	// 腾讯云照片合规判定（默认关闭）。凭证只从环境变量读，缺失时运行时
	// fail-open，不在启动阶段报错阻断服务。
	cfg.TencentSecretID = get("TENCENT_SECRET_ID", "")
	cfg.TencentSecretKey = get("TENCENT_SECRET_KEY", "")
	cfg.TencentRegion = get("TENCENT_REGION", defaultTencentRegion)
	if v, err := parseBool(getenv("TENCENT_FACE_ENABLED"), false); err != nil {
		errs = append(errs, fmt.Errorf("config: TENCENT_FACE_ENABLED: %w", err))
	} else {
		cfg.TencentFaceEnabled = v
	}
	if v, err := parseBool(getenv("TENCENT_FACE_BACKFILL"), false); err != nil {
		errs = append(errs, fmt.Errorf("config: TENCENT_FACE_BACKFILL: %w", err))
	} else {
		cfg.TencentFaceBackfill = v
	}
	if v, err := parseDuration(getenv("TENCENT_FACE_TIMEOUT"), defaultTencentFaceTimeout); err != nil {
		errs = append(errs, fmt.Errorf("config: TENCENT_FACE_TIMEOUT: %w", err))
	} else {
		cfg.TencentFaceTimeout = v
	}
	if cfg.TencentFaceTimeout < 500*time.Millisecond || cfg.TencentFaceTimeout > 30*time.Second {
		errs = append(errs, errors.New("config: TENCENT_FACE_TIMEOUT must be between 500ms and 30s"))
	}

	trusted, err := platform.ParseTrustedProxies(get("TRUSTED_PROXY", defaultTrustedProxy))
	if err != nil {
		errs = append(errs, fmt.Errorf("config: TRUSTED_PROXY: %w", err))
	} else {
		for _, p := range trusted {
			// 0.0.0.0/0 or ::/0 trusts every direct peer, which turns
			// X-Real-IP into an attacker-controlled rate-limit key.
			if p.Bits() == 0 {
				errs = append(errs, fmt.Errorf("config: TRUSTED_PROXY must not trust the whole internet (%s)", p))
				continue
			}
			cfg.TrustedProxies = append(cfg.TrustedProxies, p.String())
		}
	}

	if cfg.LogFormat != "json" && cfg.LogFormat != "text" {
		errs = append(errs, fmt.Errorf("config: LOG_FORMAT must be json or text, got %q", cfg.LogFormat))
	}
	level, err := platform.ParseLogLevel(get("LOG_LEVEL", "info"))
	if err != nil {
		errs = append(errs, fmt.Errorf("config: LOG_LEVEL: %w", err))
	}
	cfg.LogLevel = level
	if v, err := parseInt64(getenv("AUDIT_RETENTION_DAYS"), 180); err != nil {
		errs = append(errs, fmt.Errorf("config: AUDIT_RETENTION_DAYS: %w", err))
	} else {
		cfg.AuditRetentionDays = int(v)
	}
	if cfg.AuditRetentionDays < 0 || cfg.AuditRetentionDays > 3650 {
		errs = append(errs, errors.New("config: AUDIT_RETENTION_DAYS must be between 0 and 3650"))
	}

	// The endpoint may be given as https://host or bare host. R2_SECURE wins
	// when explicitly set; otherwise the scheme decides, defaulting to true.
	secureExplicit := strings.TrimSpace(getenv("R2_SECURE")) != ""
	secure, err := parseBool(getenv("R2_SECURE"), true)
	if err != nil {
		errs = append(errs, fmt.Errorf("config: R2_SECURE: %w", err))
	}
	if cfg.R2Endpoint != "" {
		host, fromScheme, schemeSecure, err := normalizeEndpoint(cfg.R2Endpoint)
		if err != nil {
			errs = append(errs, fmt.Errorf("config: R2_ENDPOINT: %w", err))
		} else {
			cfg.R2Endpoint = host
			if secureExplicit {
				cfg.R2Secure = secure
			} else if fromScheme {
				cfg.R2Secure = schemeSecure
			} else {
				cfg.R2Secure = secure
			}
		}
	}

	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return cfg, nil
}

// ValidateServer checks the additional settings required by cmd/server.
func (c Config) ValidateServer() error {
	var errs []error
	if c.IsProduction() && c.AutoMigrate {
		errs = append(errs, errors.New("config: AUTO_MIGRATE must be false in production; run cmd/migrate as a release step"))
	}
	if c.AppEnv != "development" && c.PIISecret == "" {
		errs = append(errs, errors.New("config: PII_SECRET is required outside development; run cmd/piirotate after setting it"))
	}
	if c.PIISecret != "" && c.PIISecret == c.SessionSecret {
		errs = append(errs, errors.New("config: PII_SECRET must differ from SESSION_SECRET"))
	}
	if c.R2Endpoint == "" {
		errs = append(errs, errors.New("config: R2_ENDPOINT is required for the server"))
	}
	if c.R2AccessKeyID == "" {
		errs = append(errs, errors.New("config: R2_ACCESS_KEY_ID is required for the server"))
	}
	if c.R2SecretAccessKey == "" {
		errs = append(errs, errors.New("config: R2_SECRET_ACCESS_KEY is required for the server"))
	}
	if c.R2Bucket == "" {
		errs = append(errs, errors.New("config: R2_BUCKET is required for the server"))
	}
	return errors.Join(errs...)
}

// TencentFaceConfigured 报告腾讯云凭证是否齐备。只返回布尔，不暴露值；
// 缺凭证时运行期 fail-open，不阻断启动。
func (c Config) TencentFaceConfigured() bool {
	return c.TencentSecretID != "" && c.TencentSecretKey != ""
}

// CSRFKey derives the fixed-size HMAC key. A dedicated secret is preferred;
// otherwise the session secret is domain-separated with SHA-256.
func (c Config) CSRFKey() []byte {
	raw := c.CSRFSecret
	if raw == "" {
		raw = "yixianqian/csrf/v1:" + c.SessionSecret
	}
	sum := sha256.Sum256([]byte(raw))
	return sum[:]
}

// PIIKey returns the root secret for ID-card encryption/hashing. A dedicated
// PII_SECRET is preferred; falling back to SESSION_SECRET keeps tests and
// pre-rotation installs working until cmd/piirotate has been run.
func (c Config) PIIKey() string {
	if c.PIISecret != "" {
		return c.PIISecret
	}
	return c.SessionSecret
}

// IsProduction reports whether production-only defaults should apply.
func (c Config) IsProduction() bool {
	return c.AppEnv == "production" || c.AppEnv == "prod"
}

// isPlaceholderSecret catches the values people copy from .env.example or
// scaffolding. Length checks alone accept them (the example is 35 chars).
func isPlaceholderSecret(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return false
	}
	for _, marker := range []string{
		"dev-only", "change-me", "changeme", "change_me",
		"replace-me", "your-secret", "example-secret", "placeholder",
	} {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

func normalizeEndpoint(raw string) (host string, fromScheme bool, secure bool, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false, true, errors.New("empty endpoint")
	}
	candidate := raw
	if !strings.Contains(raw, "://") {
		candidate = "https://" + raw
	}
	u, err := url.Parse(candidate)
	if err != nil {
		return "", false, true, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", false, true, fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	if u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", false, true, fmt.Errorf("endpoint must be scheme://host[:port], got %q", raw)
	}
	return u.Host, strings.Contains(raw, "://"), u.Scheme == "https", nil
}

func validateCookieName(name string) error {
	if name == "" {
		return errors.New("config: SESSION_COOKIE_NAME is required")
	}
	for _, r := range name {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			continue
		}
		return fmt.Errorf("config: SESSION_COOKIE_NAME contains invalid character %q", r)
	}
	return nil
}

func parseBool(raw string, def bool) (bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def, nil
	}
	return strconv.ParseBool(raw)
}

func parseDuration(raw string, def time.Duration) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def, nil
	}
	return time.ParseDuration(raw)
}

func parseInt64(raw string, def int64) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def, nil
	}
	return strconv.ParseInt(raw, 10, 64)
}
