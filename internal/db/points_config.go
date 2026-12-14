package db

import (
	"context"
	"fmt"

	"github.com/7310C7310C/yixianqian/internal/points"
	"github.com/jackc/pgx/v5"
)

// PointsConfig re-exports the pure points config so existing db and httpserver
// call sites keep compiling while the defaults/specs live in internal/points.
type PointsConfig = points.Config

// PointsConfigItem re-exports the rules/admin view of one setting.
type PointsConfigItem = points.ConfigItem

// DefaultPointsConfig mirrors SPECS defaults from lib/points_config.py.
func DefaultPointsConfig() PointsConfig {
	return points.DefaultConfig()
}

type pointsRowQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// loadPointsConfig reads app_config overrides. Unreadable values fall back to
// defaults instead of failing the request, as the old config did.
func loadPointsConfig(ctx context.Context, q pointsRowQuerier) (PointsConfig, map[string]bool, error) {
	cfg := points.DefaultConfig()
	overridden := make(map[string]bool)
	rows, err := q.Query(ctx, `SELECT key, value FROM app_config`)
	if err != nil {
		return PointsConfig{}, nil, fmt.Errorf("db: read points config: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return PointsConfig{}, nil, fmt.Errorf("db: scan points config: %w", err)
		}
		var applied bool
		cfg, applied = points.ApplyOverride(key, raw, cfg)
		if applied {
			overridden[key] = true
		}
	}
	if err := rows.Err(); err != nil {
		return PointsConfig{}, nil, fmt.Errorf("db: iterate points config: %w", err)
	}
	return cfg, overridden, nil
}

// GetPointsConfig returns the effective values for the current request.
func (d *DB) GetPointsConfig(ctx context.Context) (PointsConfig, error) {
	cfg, _, err := loadPointsConfig(ctx, d.pool)
	return cfg, err
}

// DescribePointsConfig lists value/default/override state for rule pages.
func (d *DB) DescribePointsConfig(ctx context.Context) ([]PointsConfigItem, error) {
	cfg, overridden, err := loadPointsConfig(ctx, d.pool)
	if err != nil {
		return nil, err
	}
	return points.Describe(cfg, overridden), nil
}
