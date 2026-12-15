// Command mediaorphan deletes media rows that no feature references and their
// R2 objects. Non-owner photo deletion keeps the row for its owner, so without
// this offline pass those objects would stay in R2 forever.
//
// The command is deliberately manual and conservative: it only considers rows
// older than -min-age, re-checks references before each DELETE, and skips the
// row when any object removal fails so the next run can retry it.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/7310C7310C/yixianqian/internal/config"
	"github.com/7310C7310C/yixianqian/internal/db"
	"github.com/7310C7310C/yixianqian/internal/media"
	"github.com/7310C7310C/yixianqian/internal/platform"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "mediaorphan:", err)
		os.Exit(1)
	}
}

func run() error {
	dryRun := flag.Bool("dry-run", false, "只统计孤儿 media 数量与字节数；不访问 R2、不删行")
	minAge := flag.Duration("min-age", 24*time.Hour, "只处理创建时间早于 now-min-age 的 media")
	limit := flag.Int("limit", 0, "最多处理多少行（按 created_at,id 升序）；0=全部")
	flag.Parse()
	if *minAge < 0 {
		return fmt.Errorf("-min-age 不能为负数")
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

	olderThan := time.Now().Add(-*minAge)
	orphans, err := database.ListOrphanMedia(ctx, olderThan, *limit)
	if err != nil {
		return err
	}
	var bytes int64
	for _, m := range orphans {
		// Known object sizes: original + 512 thumb. Variants are not counted,
		// so the dry-run total is a lower bound.
		bytes += m.ByteSize + m.ThumbSize
	}
	logger.Info("media orphan cleanup start", "candidates", len(orphans),
		"bytes", bytes, "min_age", *minAge, "dry_run", *dryRun)
	if *dryRun {
		fmt.Printf("dry-run: orphan_media=%d bytes=%d min_age=%s\n",
			len(orphans), bytes, *minAge)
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

	var objectsRemoved, rowsDeleted, failures int
	for _, m := range orphans {
		if ctx.Err() != nil {
			break
		}
		removeFailed := false
		// Object keys are never logged. The raw R2 error may embed the signed
		// URL or object key, so log only a fixed category.
		for _, key := range media.MediaDeleteKeys(m.ObjectKey, m.ThumbKey) {
			err := store.Remove(ctx, key)
			if err == nil {
				objectsRemoved++
				continue
			}
			if media.IsObjectNotFound(err) {
				continue
			}
			removeFailed = true
			failures++
			logger.Warn("media orphan object remove failed", "media_id", m.ID, "error", "r2_remove_failed")
		}
		if removeFailed {
			// Keep the row so a later run retries the still-referenced key.
			continue
		}
		removed, err := database.DeleteOrphanMedia(ctx, m.ID)
		if err != nil {
			failures++
			logger.Warn("media orphan row delete failed", "media_id", m.ID, "error", err)
			continue
		}
		if removed {
			rowsDeleted++
		} else {
			// A profile or activity started referencing it after the listing.
			logger.Info("media orphan skipped; referenced again", "media_id", m.ID)
		}
	}

	logger.Info("media orphan cleanup done", "scanned", len(orphans),
		"objects_removed", objectsRemoved, "rows_deleted", rowsDeleted,
		"errors", failures)
	if err := ctx.Err(); err != nil {
		return err
	}
	if failures > 0 {
		return fmt.Errorf("%d cleanup errors", failures)
	}
	return nil
}
