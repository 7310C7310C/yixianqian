package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/7310C7310C/yixianqian/internal/config"
	"github.com/7310C7310C/yixianqian/internal/db"
	"github.com/7310C7310C/yixianqian/internal/httpserver"
	"github.com/7310C7310C/yixianqian/internal/media"
	"github.com/7310C7310C/yixianqian/internal/platform"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server stopped with error", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger := platform.NewLogger(cfg.LogLevel, cfg.LogFormat, os.Stdout)
	slog.SetDefault(logger)

	if err := cfg.ValidateServer(); err != nil {
		return err
	}
	if cfg.IsProduction() && !cfg.SessionCookieSecure {
		logger.Warn("session cookie is not marked Secure; production traffic must be HTTPS")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	openCtx, cancelOpen := context.WithTimeout(ctx, 10*time.Second)
	database, err := db.Open(openCtx, cfg.DatabaseURL,
		db.WithPoolSize(cfg.DBMaxConns, cfg.DBMinConns))
	cancelOpen()
	if err != nil {
		return err
	}
	defer database.Close()

	pingCtx, cancelPing := context.WithTimeout(ctx, 5*time.Second)
	err = database.Ping(pingCtx)
	cancelPing()
	if err != nil {
		return err
	}

	if cfg.AutoMigrate {
		migrateCtx, cancelMigrate := context.WithTimeout(ctx, 60*time.Second)
		err = database.Migrate(migrateCtx, logger)
		cancelMigrate()
		if err != nil {
			return err
		}
	}

	// 活动结束以 end_at 为准：启动先补一次，之后由 cleanupLoop 的整点任务
	// 继续落库；用户端读取另有时间派生兜底，不依赖这次更新。
	closeCtx, cancelClose := context.WithTimeout(ctx, 30*time.Second)
	closeEndedActivities(closeCtx, database, logger)
	cancelClose()

	store, err := media.NewR2(media.R2Config{
		Endpoint:        cfg.R2Endpoint,
		Region:          cfg.R2Region,
		AccessKeyID:     cfg.R2AccessKeyID,
		SecretAccessKey: cfg.R2SecretAccessKey,
		Bucket:          cfg.R2Bucket,
		Secure:          cfg.R2Secure,
	})
	if err != nil {
		return err
	}
	bucketCtx, cancelBucket := context.WithTimeout(ctx, 10*time.Second)
	err = store.EnsureBucket(bucketCtx)
	cancelBucket()
	if err != nil {
		return err
	}

	app, err := httpserver.New(cfg, database, store, logger)
	if err != nil {
		return err
	}
	defer app.Close()

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       120 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	// pprof 挂在独立 listener 上（config 已强制 loopback）；为空 = 关闭。
	// 主 mux 不注册任何 /debug/pprof 路由，公网 nginx 也看不到它。
	pprofSrv := newPprofServer(cfg.PPROFAddr, logger)
	if pprofSrv != nil {
		go func() {
			logger.Info("pprof listening", "addr", cfg.PPROFAddr)
			// 观测端口绑定失败不应影响主服务：只记错误。
			if err := pprofSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Error("pprof listener stopped", "addr", cfg.PPROFAddr, "error", err)
			}
		}()
	}

	go cleanupLoop(ctx, database, logger, cfg)
	go inviteLoop(ctx, database, logger)
	go recommendLoop(ctx, database, logger)
	go mutualWechatLoop(ctx, database, logger)

	serveErr := make(chan error, 1)
	go func() {
		logger.Info("server listening", "addr", cfg.HTTPAddr, "env", cfg.AppEnv,
			"base_url", cfg.BaseURL, "bucket", cfg.R2Bucket)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
		close(serveErr)
	}()

	select {
	case err := <-serveErr:
		if err != nil {
			return err
		}
		return nil
	case <-ctx.Done():
	}

	logger.Info("shutting down")
	app.ShutdownSSE()
	if pprofSrv != nil {
		pprofCtx, cancelPprof := context.WithTimeout(context.Background(), 5*time.Second)
		if err := pprofSrv.Shutdown(pprofCtx); err != nil {
			logger.Warn("pprof shutdown failed", "error", err)
		}
		cancelPprof()
	}
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelShutdown()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	return nil
}

// newPprofServer builds the optional loopback-only pprof listener. Empty addr
// means disabled (the default): callers get nil and must not start anything.
func newPprofServer(addr string, logger *slog.Logger) *http.Server {
	if addr == "" {
		return nil
	}
	return &http.Server{
		Addr:              addr,
		Handler:           pprofHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       120 * time.Second,
		// 一次 CPU profile 默认 30s；放宽到 120s，和主服务一致。
		WriteTimeout:   120 * time.Second,
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 1 << 20,
		ErrorLog:       slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}
}

// pprofHandler registers net/http/pprof on a private mux so the public
// application mux never exposes /debug/pprof. config.Load rejects non-loopback
// PPROF_ADDR, so this listener is only reachable from the host itself.
func pprofHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return mux
}

// inviteLoop settles invite confirmation windows. It runs once at startup (so
// already-due invites do not wait an hour) and then hourly. Settlement is
// idempotent: every invite is locked and its reward ledger key is unique.
func inviteLoop(ctx context.Context, database *db.DB, logger *slog.Logger) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()

	run := func() {
		runCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		started, err := database.StartPendingInviteWindows(runCtx, 500)
		if err != nil {
			logger.Warn("pending invite window backfill failed", "error", err)
		} else if started > 0 {
			logger.Info("pending invite windows started", "count", started)
		}
		finalized, clawedBack, err := database.SettleDueInvites(runCtx, 500)
		if err != nil {
			logger.Warn("invite settlement failed", "error", err)
			return
		}
		if finalized > 0 || clawedBack > 0 {
			logger.Info("invites settled", "finalized", finalized, "clawed_back", clawedBack)
		}
	}

	run()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

// recommendLoop 刷新牵线页「每周推荐位」。生成器本身幂等：ISO 周切换时换批，
// 同周重跑只剔除失效并补空位。启动时先跑一次，补上「本周缺失」的名单；
// 之后整点检查一次，不新增常驻进程。
func recommendLoop(ctx context.Context, database *db.DB, logger *slog.Logger) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()

	run := func() {
		runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		result, err := database.GenerateWeeklyRecommendations(runCtx, db.SocialNow())
		if err != nil {
			logger.Warn("weekly recommendations failed", "error", err)
			return
		}
		if result.Changed || result.Pruned > 0 {
			logger.Info("weekly recommendations generated", "week", result.Week,
				"viewers", result.Viewers, "entries", result.Entries, "rotated", result.Rotated,
				"pruned", result.Pruned)
		}
	}

	run()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

// mutualWechatLoop 是微信号交换通知的兜底：写入路径（互相喜欢、同意交换、
// 资料改微信号）会即时补发；这里启动补跑一次并每小时扫一遍，保证漏触发也
// 不会丢通知。CreateNotificationOnce 去重，重复执行不会重复发。
func mutualWechatLoop(ctx context.Context, database *db.DB, logger *slog.Logger) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()

	run := func() {
		runCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		created, err := database.BackfillMutualWechatNotifications(runCtx, 500)
		if err != nil {
			logger.Warn("mutual wechat backfill failed", "error", err)
			return
		}
		if created > 0 {
			logger.Info("mutual wechat notifications backfilled", "created", created)
		}
	}

	run()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

func cleanupLoop(ctx context.Context, database *db.DB, logger *slog.Logger, cfg config.Config) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()

	run := func() {
		cleanupCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		closeEndedActivities(cleanupCtx, database, logger)
		// 照片配额只保留今天+昨天（v1 prune_days 语义，决策 44）。
		cutoff := photoQuotaCutoff(time.Now(), cfg.PhotoQuotaLocation)
		if rows, err := database.PrunePhotoQuota(cleanupCtx, cutoff); err != nil {
			logger.Warn("photo quota prune failed", "error", err)
		} else if rows > 0 {
			logger.Info("photo quota pruned", "rows", rows)
		}
		if cfg.AuditRetentionDays > 0 {
			cutoff := time.Now().AddDate(0, 0, -cfg.AuditRetentionDays)
			if rows, err := database.PruneAuditLog(cleanupCtx, cutoff); err != nil {
				logger.Warn("audit log prune failed", "error", err)
			} else if rows > 0 {
				logger.Info("audit log pruned", "rows", rows)
			}
		}
		sessions, tokens, err := database.CleanupExpired(cleanupCtx)
		if err != nil {
			logger.Warn("expired row cleanup failed", "error", err)
			return
		}
		if sessions > 0 || tokens > 0 {
			logger.Info("expired rows cleaned", "sessions", sessions, "activation_tokens", tokens)
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

// photoQuotaCutoff returns yesterday's local midnight in the quota timezone, so
// pruning keeps today and yesterday exactly like v1's prune_days.
func photoQuotaCutoff(now time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	t := now.In(loc)
	today := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
	return today.AddDate(0, 0, -1)
}

// closeEndedActivities 把已过 end_at 的「报名中/已满员」活动落库为「已结束」。
// 幂等：没有命中时返回 0，日志只在有变更时记录 count。
func closeEndedActivities(ctx context.Context, database *db.DB, logger *slog.Logger) {
	closed, err := database.CloseEndedActivities(ctx)
	if err != nil {
		logger.Warn("close ended activities failed", "error", err)
		return
	}
	if closed > 0 {
		logger.Info("ended activities closed", "count", closed)
	}
}
