package httpserver

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/7310C7310C/yixianqian/internal/db"
	"github.com/7310C7310C/yixianqian/internal/platform"
)

func TestIntegrationReadyz(t *testing.T) {
	env := setupProfileHTTPEnv(t)
	latest, err := db.LatestMigrationVersion()
	if err != nil || latest <= 0 {
		t.Fatalf("LatestMigrationVersion = %d err=%v", latest, err)
	}
	applied, err := env.database.SchemaVersion(env.ctx)
	if err != nil || applied != latest {
		t.Fatalf("SchemaVersion = %d err=%v, want %d", applied, err, latest)
	}
	anon := newWSClient(t, env.server.URL)

	decode := func(resp *http.Response) map[string]string {
		t.Helper()
		body := readBody(t, resp)
		var payload map[string]string
		if err := json.Unmarshal([]byte(body), &payload); err != nil {
			t.Fatalf("decode readyz %q: %v", body, err)
		}
		return payload
	}

	resp := anon.get("/readyz")
	payload := decode(resp)
	if resp.StatusCode != http.StatusOK || payload["status"] != "ok" ||
		payload["db"] != "ok" || payload["schema"] != "ok" {
		t.Fatalf("readyz healthy = %d %v", resp.StatusCode, payload)
	}
	if payload["version"] != platform.Version {
		t.Fatalf("local readyz version = %q, want %q", payload["version"], platform.Version)
	}

	// 可替换最大 migration 版本，模拟 binary 领先数据库 schema。
	env.app.latestMigrationVersion = func() (int64, error) { return latest + 1, nil }
	resp = anon.get("/readyz")
	payload = decode(resp)
	if resp.StatusCode != http.StatusServiceUnavailable || payload["status"] != "degraded" ||
		payload["schema"] != "behind" {
		t.Fatalf("readyz schema behind = %d %v, want 503 degraded/behind", resp.StatusCode, payload)
	}
	env.app.latestMigrationVersion = nil

	// 经 nginx（带 X-Real-IP）不返回构建版本。
	req, err := http.NewRequest(http.MethodGet, anon.base+"/readyz", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Real-IP", "203.0.113.5")
	resp = anon.do(req)
	payload = decode(resp)
	if resp.StatusCode != http.StatusOK || payload["status"] != "ok" {
		t.Fatalf("proxied readyz = %d %v", resp.StatusCode, payload)
	}
	if _, ok := payload["version"]; ok {
		t.Fatalf("proxied readyz leaked version: %v", payload)
	}
}
