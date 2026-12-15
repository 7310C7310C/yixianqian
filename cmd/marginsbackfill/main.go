// Command marginsbackfill 为已检测且有人脸几何的旧照片补齐黑边边距。
//
// 迁移 0016 为 profile_photos 增加可空 face_margin_* 列；新上传与
// facebackfill 会直接写入。本工具只处理 face_checked=true、face_margin_top
// 为 NULL 且人脸几何非空的媒体（按 media_id 去重），下载 R2 原图检测边距并
// 按存储的中心/框应用 v1 的人脸边界上限，只更新边距列。日志只输出 media_id
// 与计数，不输出对象键、临时文件路径或凭证。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/7310C7310C/yixianqian/internal/config"
	"github.com/7310C7310C/yixianqian/internal/db"
	"github.com/7310C7310C/yixianqian/internal/face"
	"github.com/7310C7310C/yixianqian/internal/media"
	"github.com/7310C7310C/yixianqian/internal/platform"
)

// errSkipCandidate 表示该行在下载/写库前已不存在（R2 对象或 profile_photos
// 行被删除）；按行忽略，不计入失败。
var errSkipCandidate = errors.New("margin backfill: skip candidate")

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "marginsbackfill:", err)
		os.Exit(1)
	}
}

func run() error {
	limit := flag.Int("limit", 0, "最多处理多少张照片（按 media_id 去重）；0=全部")
	workers := flag.Int("workers", 2, "并发处理数（1-8）")
	dryRun := flag.Bool("dry-run", false, "只统计待回填数量，不访问 R2、不写库")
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
	logger := platform.NewLogger(cfg.LogLevel, "text", os.Stderr)
	if err := cfg.ValidateServer(); err != nil {
		return err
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

	candidates, err := database.ListMarginBackfillCandidates(ctx, *limit)
	if err != nil {
		return err
	}
	logger.Info("margins backfill candidates", "count", len(candidates), "dry_run", *dryRun)
	if *dryRun || len(candidates) == 0 {
		return nil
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

	tmpDir, err := os.MkdirTemp("", "yxq-marginsbackfill-")
	if err != nil {
		return errors.New("create temp dir failed")
	}
	defer os.RemoveAll(tmpDir)

	var (
		done    int64
		updated int64
		skipped int64
		failed  int64
	)
	jobs := make(chan db.MarginBackfillCandidate)
	var wg sync.WaitGroup
	for i := 0; i < *workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range jobs {
				err := processCandidate(ctx, store, database, tmpDir, item, cfg.MediaMaxBytes)
				switch {
				case err == nil:
					atomic.AddInt64(&updated, 1)
				case errors.Is(err, errSkipCandidate):
					atomic.AddInt64(&skipped, 1)
				default:
					atomic.AddInt64(&failed, 1)
					logger.Warn("margins backfill photo failed", "media_id", item.MediaID, "error", err)
				}
				current := atomic.AddInt64(&done, 1)
				if current%25 == 0 || current == int64(len(candidates)) {
					logger.Info("margins backfill progress", "done", current,
						"total", len(candidates),
						"updated", atomic.LoadInt64(&updated),
						"skipped", atomic.LoadInt64(&skipped),
						"failed", atomic.LoadInt64(&failed))
				}
			}
		}()
	}
	for _, item := range candidates {
		select {
		case jobs <- item:
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			return ctx.Err()
		}
	}
	close(jobs)
	wg.Wait()

	logger.Info("margins backfill finished", "updated", updated, "skipped", skipped, "failed", failed)
	if err := ctx.Err(); err != nil {
		return err
	}
	if failed > 0 {
		return fmt.Errorf("%d 张照片边距回填失败；未写入边距，可重跑补齐", failed)
	}
	return nil
}

// marginWriter 只暴露写边距列的方法，便于单测替换；*db.DB 实现该接口。
type marginWriter interface {
	SetProfilePhotoMargins(ctx context.Context, mediaID string, margins db.ProfilePhotoMargins) error
}

func processCandidate(
	ctx context.Context,
	store media.Store,
	writer marginWriter,
	tmpDir string,
	item db.MarginBackfillCandidate,
	maxBytes int64,
) error {
	if maxBytes <= 0 {
		maxBytes = 16 << 20
	}
	photoCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	obj, err := store.Get(photoCtx, item.ObjectKey)
	if err != nil {
		if media.IsObjectNotFound(err) {
			return errSkipCandidate
		}
		// 不包装原始错误，避免对象键进入日志。
		return errors.New("object unavailable")
	}
	defer obj.Close()

	tmp, err := os.CreateTemp(tmpDir, "photo-*"+objectExt(item.ContentType))
	if err != nil {
		return errors.New("create temp file failed")
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	written, copyErr := io.Copy(tmp, io.LimitReader(obj, maxBytes+1))
	closeErr := tmp.Close()
	if copyErr != nil || closeErr != nil || written > maxBytes {
		if media.IsObjectNotFound(copyErr) {
			return errSkipCandidate
		}
		return errors.New("read object failed")
	}

	margins, err := face.DetectMarginsFromFile(tmpName)
	if err != nil {
		return err
	}
	margins = face.ApplyFaceBounds(margins,
		[]float64{item.CenterX, item.CenterY},
		[]float64{item.BoxW, item.BoxH})
	if err := writer.SetProfilePhotoMargins(ctx, item.MediaID, db.ProfilePhotoMargins{
		Top:    margins.Top,
		Bottom: margins.Bottom,
		Left:   margins.Left,
		Right:  margins.Right,
	}); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return errSkipCandidate
		}
		return err
	}
	return nil
}

func objectExt(contentType string) string {
	if strings.Contains(strings.ToLower(contentType), "png") {
		return ".png"
	}
	return ".jpg"
}
