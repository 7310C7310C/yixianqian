// Command thumbwarm 预热缩略图磁盘缓存：把 media 表里所有 thumb 从 R2 拉到
// MEDIA_CACHE_DIR。可一次性跑（默认并发 8），也可放 cron/部署后后台执行。
//
// 只读 R2 + 写本地缓存目录；不改数据库。缓存 key 与线上读取路径一致
// （media.ThumbCacheKey），因此预热过的条目会被直接命中。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/7310C7310C/yixianqian/internal/config"
	"github.com/7310C7310C/yixianqian/internal/db"
	"github.com/7310C7310C/yixianqian/internal/media"
	"github.com/7310C7310C/yixianqian/internal/platform"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "thumbwarm:", err)
		os.Exit(1)
	}
}

func run() error {
	workers := flag.Int("workers", 8, "并发拉取数（1-8）")
	limit := flag.Int("limit", 0, "最多处理多少张；0=全部")
	dryRun := flag.Bool("dry-run", false, "只统计待处理数量")
	variants := flag.Bool("variants", false, "生成 768/1024 JPEG 及 base/hero WebP 衍生图（默认只预热 512 缩略图）")
	flag.Parse()
	if *workers < 1 {
		*workers = 1
	}
	if *workers > 8 {
		*workers = 8
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.MediaCacheDir == "" {
		return fmt.Errorf("MEDIA_CACHE_DIR 未配置，无法预热")
	}
	logger := platform.NewLogger(cfg.LogLevel, "text", os.Stderr)
	if err := cfg.ValidateServer(); err != nil {
		return err
	}
	cache, err := media.NewThumbCache(cfg.MediaCacheDir, cfg.MediaCacheBytes)
	if err != nil {
		return err
	}
	if cache == nil {
		return fmt.Errorf("缩略图缓存未启用")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	database, err := db.OpenMaintenance(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer database.Close()
	if err := database.Ping(ctx); err != nil {
		return err
	}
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
	if *variants {
		// WebP 只是缩略图衍生图：缺 cwebp 时回填继续跑 JPEG 部分。
		var webpEncoder *media.WebPEncoder
		if cfg.WebPEnabled {
			webpEncoder = media.NewWebPEncoder(cfg.WebPBinary, cfg.WebPQuality, cfg.WebPTimeout)
			if !webpEncoder.Available() {
				logger.Warn("webp encoder unavailable; webp backfill disabled", "binary", cfg.WebPBinary)
				webpEncoder = nil
			}
		}
		return backfillVariants(ctx, database, store, logger, *workers, *limit, *dryRun, webpEncoder)
	}

	thumbs, err := database.ListThumbs(ctx, *limit)
	if err != nil {
		return err
	}
	entries, bytes := cache.Stats()
	logger.Info("thumb warm start", "candidates", len(thumbs), "workers", *workers,
		"cache_entries", entries, "cache_bytes", bytes, "limit_bytes", cfg.MediaCacheBytes)
	if *dryRun || len(thumbs) == 0 {
		return nil
	}

	var (
		warmed  atomic.Int64
		hit     atomic.Int64
		failed  atomic.Int64
		skipped atomic.Int64
	)
	jobs := make(chan db.ThumbRef)
	var wg sync.WaitGroup
	for i := 0; i < *workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ref := range jobs {
				key := media.ThumbCacheKey(ref.MediaID, ref.ThumbKey, ref.ThumbSize)
				if _, ok := cache.Get(key); ok {
					hit.Add(1)
					continue
				}
				data, err := fetch(ctx, store, ref.ThumbKey, ref.ThumbSize)
				if err != nil {
					failed.Add(1)
					logger.Warn("thumb warm fetch failed", "media_id", ref.MediaID, "error", err)
					continue
				}
				if err := cache.Put(key, data); err != nil {
					failed.Add(1)
					logger.Warn("thumb warm cache write failed", "media_id", ref.MediaID, "error", err)
					continue
				}
				if _, ok := cache.Get(key); !ok {
					// 超过缓存上限被淘汰（单条过大或容量不足），如实记录。
					skipped.Add(1)
					continue
				}
				warmed.Add(1)
			}
		}()
	}
send:
	for _, ref := range thumbs {
		select {
		case <-ctx.Done():
			logger.Info("thumb warm interrupted", "remaining", len(thumbs))
			break send
		case jobs <- ref:
		}
	}
	close(jobs)
	wg.Wait()

	entries, bytes = cache.Stats()
	logger.Info("thumb warm done", "candidates", len(thumbs), "warmed", warmed.Load(),
		"already_cached", hit.Load(), "evicted", skipped.Load(), "failed", failed.Load(),
		"cache_entries", entries, "cache_bytes", bytes)
	return nil
}

func fetch(ctx context.Context, store media.Store, key string, size int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	obj, err := store.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer obj.Close()
	return io.ReadAll(io.LimitReader(obj, size+1))
}

// backfillVariants generates the 768/1024 card variants plus the base, hero and
// width WebP derivatives for existing media. JPEG variants are resized once
// from the original; WebP is encoded from those JPEG bytes (and the stored 512
// thumb for base/hero), so no extra resize is needed. Safe to re-run; existing
// keys are overwritten.
func backfillVariants(ctx context.Context, database *db.DB, store media.Store, logger *slog.Logger, workers, limit int, dryRun bool, webp *media.WebPEncoder) error {
	sources, err := database.ListVariantSources(ctx, limit)
	if err != nil {
		return err
	}
	logger.Info("variant backfill start", "candidates", len(sources), "workers", workers, "webp", webp != nil)
	if dryRun || len(sources) == 0 {
		return nil
	}
	var done, failed, skipped, webpDone, webpFailed atomic.Int64
	jobs := make(chan db.VariantSource)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for src := range jobs {
				widths := make([]int, 0, 2)
				for _, width := range []int{768, 1024} {
					if src.Width > 0 && width*100 > src.Width*115 {
						continue
					}
					widths = append(widths, width)
				}
				// 没有可生成的宽度且未启用 WebP 时无事可做；启用 WebP 时仍要
				// base/hero（窄图的 768/1024 会跳过）。
				if len(widths) == 0 && webp == nil {
					skipped.Add(1)
					continue
				}
				original, err := fetch(ctx, store, src.ObjectKey, 32<<20)
				if err != nil {
					failed.Add(1)
					logger.Warn("variant backfill fetch failed", "media_id", src.MediaID, "error", err)
					continue
				}
				var variants map[int][]byte
				if len(widths) > 0 {
					variants, err = media.ResizeWidthsJPEG(original, widths, 82)
					if errors.Is(err, media.ErrVariantWidth) {
						variants = nil
					} else if err != nil {
						failed.Add(1)
						logger.Warn("variant backfill encode failed", "media_id", src.MediaID, "error", err)
						continue
					}
				}
				for width, data := range variants {
					if err := store.Put(ctx, media.ThumbVariantKey(src.ThumbKey, width), data, "image/jpeg"); err != nil {
						failed.Add(1)
						logger.Warn("variant backfill upload failed", "media_id", src.MediaID, "width", width, "error", err)
						continue
					}
					done.Add(1)
				}
				if webp == nil {
					continue
				}
				// 512 缩略图已在 R2；用它生成 base 与 hero，避免再解一次原图。
				thumb, err := fetch(ctx, store, src.ThumbKey, 8<<20)
				if err != nil {
					webpFailed.Add(1)
					logger.Warn("webp backfill thumb fetch failed", "media_id", src.MediaID, "error", err)
				} else {
					if err := encodeAndStoreWebP(ctx, store, webp, media.WebPBaseKey(src.ThumbKey), thumb); err != nil {
						webpFailed.Add(1)
						logger.Warn("webp backfill base failed", "media_id", src.MediaID, "error", err)
					} else {
						webpDone.Add(1)
					}
					if hero, err := media.HeroJPEG(thumb, 420, 70); err != nil {
						webpFailed.Add(1)
						logger.Warn("webp backfill hero resize failed", "media_id", src.MediaID, "error", err)
					} else if err := encodeAndStoreWebP(ctx, store, webp, media.WebPHeroKey(src.ThumbKey), hero); err != nil {
						webpFailed.Add(1)
						logger.Warn("webp backfill hero failed", "media_id", src.MediaID, "error", err)
					} else {
						webpDone.Add(1)
					}
				}
				for width, data := range variants {
					if err := encodeAndStoreWebP(ctx, store, webp, media.WebPVariantKey(src.ThumbKey, width), data); err != nil {
						webpFailed.Add(1)
						logger.Warn("webp backfill width failed", "media_id", src.MediaID, "width", width, "error", err)
						continue
					}
					webpDone.Add(1)
				}
			}
		}()
	}
send:
	for _, src := range sources {
		select {
		case <-ctx.Done():
			break send
		case jobs <- src:
		}
	}
	close(jobs)
	wg.Wait()
	logger.Info("variant backfill done", "candidates", len(sources), "variants", done.Load(),
		"webp_variants", webpDone.Load(), "webp_failed", webpFailed.Load(),
		"skipped_sources", skipped.Load(), "failed", failed.Load())
	return nil
}

func encodeAndStoreWebP(ctx context.Context, store media.Store, enc *media.WebPEncoder, key string, jpegData []byte) error {
	data, err := enc.Encode(ctx, jpegData)
	if err != nil {
		return err
	}
	return store.Put(ctx, key, data, "image/webp")
}
