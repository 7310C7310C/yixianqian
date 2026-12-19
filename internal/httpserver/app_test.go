package httpserver

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/7310C7310C/yixianqian/internal/config"
)

func TestNewRejectsTencentFlagsWithoutCredentials(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cases := []struct {
		name   string
		mutate func(*config.Config)
	}{
		{"enabled", func(cfg *config.Config) { cfg.TencentFaceEnabled = true }},
		{"backfill", func(cfg *config.Config) { cfg.TencentFaceBackfill = true }},
		{"both", func(cfg *config.Config) {
			cfg.TencentFaceEnabled = true
			cfg.TencentFaceBackfill = true
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			tc.mutate(&cfg)
			_, err := New(cfg, nil, nil, logger)
			if err == nil {
				t.Fatalf("New succeeded without Tencent credentials for %s", tc.name)
			}
			if !strings.Contains(err.Error(), "TENCENT_SECRET_ID") ||
				!strings.Contains(err.Error(), "TENCENT_SECRET_KEY") {
				t.Fatalf("error should name the missing env vars, got %v", err)
			}
		})
	}
}

func TestNewAllowsTencentFaceWithCredentials(t *testing.T) {
	cfg := testConfig()
	cfg.TencentFaceEnabled = true
	cfg.TencentSecretID = "AKIDtest"
	cfg.TencentSecretKey = "test-secret-key"
	cfg.TencentRegion = "ap-guangzhou"
	cfg.TencentFaceTimeout = time.Second
	app, err := New(cfg, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("New with credentials: %v", err)
	}
	defer app.Close()
	if app.faceCompliance == nil {
		t.Fatal("faceCompliance checker not configured")
	}
}
