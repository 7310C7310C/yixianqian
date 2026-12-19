package httpserver

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestIntegrationAdminRequestGuards covers the unified MaxBytesReader + CSRF
// guards: oversized bodies return 413 and missing CSRF is refused before any
// database work.
func TestIntegrationAdminRequestGuards(t *testing.T) {
	env := setupActivitiesHTTPEnv(t, nil)
	manager, managerClient := matchingManager(t, env, "请求守卫管理员")
	if resp := managerClient.get("/admin/matching"); resp.StatusCode != http.StatusOK {
		t.Fatalf("matching page status = %d", resp.StatusCode)
	}
	csrf := managerClient.csrfCookie()
	if csrf == "" {
		t.Fatal("csrf cookie missing")
	}

	// 推荐重跑走 adminFormPost：超大表单 413，不进入 DB。
	resp := managerClient.postForm("/admin/matching/recommend/run", url.Values{
		"csrf_token": {csrf},
		"pad":        {strings.Repeat("A", 70<<10)},
	})
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(body, "请求内容过大") {
		t.Fatalf("oversized recommend form status = %d body=%s", resp.StatusCode, body)
	}

	// 分组 run/reset 走统一守卫：缺 CSRF 403 既有错误码；超大 JSON 413。
	payload := map[string]any{
		"activity_id": "not-used", "round": 1,
		"male_per_group": 1, "female_per_group": 1,
		"pad": strings.Repeat("A", 70<<10),
	}
	resp = managerClient.postJSON("/api/admin/group/run", "", map[string]any{"activity_id": "1"})
	if resp.StatusCode != http.StatusForbidden || profileAPIErrorCode(t, resp) != "csrf_failed" {
		t.Fatalf("group run without csrf status = %d", resp.StatusCode)
	}
	for _, path := range []string{"/api/admin/group/run", "/api/admin/group/reset"} {
		resp = managerClient.postJSON(path, csrf, payload)
		body = readBody(t, resp)
		if resp.StatusCode != http.StatusRequestEntityTooLarge ||
			!strings.Contains(body, `"payload_too_large"`) {
			t.Fatalf("oversized %s status = %d body=%s", path, resp.StatusCode, body)
		}
	}
	_ = manager
}
