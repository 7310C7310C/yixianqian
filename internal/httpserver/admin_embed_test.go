package httpserver

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/7310C7310C/yixianqian/internal/auth"
	"github.com/7310C7310C/yixianqian/internal/config"
)

func newAdminRenderTestApp(t *testing.T) *App {
	t.Helper()
	tpl, err := LoadTemplates()
	if err != nil {
		t.Fatalf("load templates: %v", err)
	}
	return &App{
		tpl:  tpl,
		log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		csrf: auth.NewCSRF([]byte(strings.Repeat("k", 32)), time.Hour),
		cfg:  config.Config{},
	}
}

// 管理台只有 SPA 一个入口：浏览器顶层 document 导航（含 /admin?embed=1、POST）
// 一律 303 回 /?admin=1，且在鉴权之前返回——不渲染管理台、不跳登录页。
func TestAdminHTMLRedirectsTopLevelDocument(t *testing.T) {
	app := &App{}
	handler := app.adminHTML("", func(http.ResponseWriter, *http.Request, adminAccess) {
		t.Fatal("document 请求不应进入管理台 handler")
	})

	documentCases := []struct {
		method string
		target string
	}{
		{http.MethodGet, "/admin"},
		{http.MethodGet, "/admin/users?status=pending"},
		{http.MethodGet, "/admin/activities"}, // 活动列表同样先回 SPA，不进 handler
		{http.MethodGet, "/admin?embed=1"},    // document 优先于 embed=1，顶层一律回 SPA
		{http.MethodPost, "/admin/users/1/approve"},
	}
	for _, tc := range documentCases {
		req := httptest.NewRequest(tc.method, tc.target, nil)
		req.Header.Set("Sec-Fetch-Dest", "document")
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("%s %s: status = %d, want 303", tc.method, tc.target, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "/?admin=1" {
			t.Fatalf("%s %s: location = %q, want /?admin=1", tc.method, tc.target, loc)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("%s %s: cache-control = %q, want no-store", tc.method, tc.target, cc)
		}
		if vary := rec.Header().Get("Vary"); !strings.Contains(vary, "Sec-Fetch-Dest") {
			t.Fatalf("%s %s: vary = %q, want Sec-Fetch-Dest", tc.method, tc.target, vary)
		}
		if body := rec.Body.String(); strings.Contains(body, "admin-nav") {
			t.Fatalf("%s %s: 303 响应不应渲染管理台", tc.method, tc.target)
		}
	}
}

// 管理台 iframe 打开 /admin/activities 时不再渲染 SSR 列表，303 到 v1 原版活动管理；
// 顶层 document 仍由 adminHTML 包装层 303 到 /?admin=1（现有测试覆盖）。
// iframe 之外的无 header 请求（CLI/测试）拿到同一个 303：SSR 列表已不可达。
func TestAdminActivitiesAlwaysRedirectsToNativeConsole(t *testing.T) {
	app := &App{}
	cases := []struct {
		name string
		dest string
	}{
		{"iframe", "iframe"},
		{"fetch", "empty"},
		{"no header (tests/api)", ""},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/admin/activities?notice=ignored", nil)
		if tc.dest != "" {
			req.Header.Set("Sec-Fetch-Dest", tc.dest)
		}
		rec := httptest.NewRecorder()
		// &App{} has no DB or renderer: reaching any SSR/list path would panic.
		app.handleAdminActivitiesPage(rec, req, adminAccess{})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: status = %d, want 303", tc.name, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "/app?native_admin=1&p=group_admin" {
			t.Fatalf("%s: location = %q", tc.name, loc)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("%s: cache-control = %q, want no-store", tc.name, cc)
		}
		if body := rec.Body.String(); strings.Contains(body, `class="admin-`) ||
			strings.Contains(body, "活动列表") {
			t.Fatalf("%s: redirect body still renders the SSR list: %q", tc.name, body)
		}
	}
}

// 管理台受权媒体串流（照片原图、活动海报）允许顶层 document 打开：管理台用
// target="_blank" 在新窗口看原图时，浏览器发的是 Sec-Fetch-Dest: document，
// 媒体路由不能落进页面路由的 303；鉴权仍先于一切。
func TestAdminHTMLMediaAllowsDocumentNavigation(t *testing.T) {
	app := &App{}
	handler := app.adminHTMLMedia("", func(http.ResponseWriter, *http.Request, adminAccess) {
		t.Fatal("文档请求匿名访问时不应进入媒体 handler")
	})

	req := httptest.NewRequest(http.MethodGet,
		"/admin/users/1/photos/11111111-1111-4111-8111-111111111111", nil)
	req.Header.Set("Sec-Fetch-Dest", "document")
	rec := httptest.NewRecorder()
	handler(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("document media: status = %d, want login redirect (auth first, never 303 to SPA)", rec.Code)
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/?login=1&next=") || loc == "/?admin=1" {
		t.Fatalf("document media: location = %q, want /?login=1&next=...", loc)
	}
}

// iframe 内未登录（含缺 cookie）：渲染管理台错误页并给出 Relogin 链接，
// 不能 303 到 /?login=1（会被 frame-ancestors 'none' 拒绝成空白）。
// 无 header（测试/API/CLI）与 ?embed=1 无 header 保持登录跳转且 next 保留原路径。
func TestAdminHTMLIframeAndHeaderlessRenderSSR(t *testing.T) {
	app := newAdminRenderTestApp(t)
	handler := app.adminHTML("", func(w http.ResponseWriter, _ *http.Request, _ adminAccess) {
		w.WriteHeader(http.StatusOK)
	})

	iframeCases := []struct {
		name   string
		target string
	}{
		{"iframe", "/admin/users"},
		{"iframe embed", "/admin?embed=1"},
	}
	for _, tc := range iframeCases {
		req := httptest.NewRequest(http.MethodGet, tc.target, nil)
		req.Header.Set("Sec-Fetch-Dest", "iframe")
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 401 admin error page", tc.name, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "" {
			t.Fatalf("%s: unexpected redirect %q", tc.name, loc)
		}
		body := rec.Body.String()
		for _, want := range []string{`class="admin-topbar"`, "需要登录", "重新登录", `target="_top"`} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s: admin error page missing %q: %s", tc.name, want, body)
			}
		}
		if got := strings.Count(body, "请先登录后再打开管理台。"); got != 1 {
			t.Fatalf("%s: error message repeated %d times, want 1", tc.name, got)
		}
	}

	redirectCases := []struct {
		name   string
		target string
		dest   string
	}{
		{"embed without header", "/admin?embed=1", ""},
		{"no header (tests/api)", "/admin", ""},
	}
	for _, tc := range redirectCases {
		req := httptest.NewRequest(http.MethodGet, tc.target, nil)
		if tc.dest != "" {
			req.Header.Set("Sec-Fetch-Dest", tc.dest)
		}
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: status = %d, want login redirect", tc.name, rec.Code)
		}
		loc := rec.Header().Get("Location")
		if loc == "/?admin=1" {
			t.Fatalf("%s: unexpectedly redirected to SPA (%q)", tc.name, loc)
		}
		if want := "/?login=1&next=" + url.QueryEscape(tc.target); loc != want {
			t.Fatalf("%s: location = %q, want %q", tc.name, loc, want)
		}
	}
}

// native_admin 的 framing 放宽必须由服务端在验证管理员角色后授予：
// 匿名走登录跳转且不 SAMEORIGIN；普通登录用户 303 回 / 且无放宽；
// 有管理角色的用户 iframe 请求仍 200 + SAMEORIGIN/frame-ancestors 'self'。
func TestIntegrationNativeAdminRequiresAdminRole(t *testing.T) {
	env := setupProfileHTTPEnv(t)
	plain, plainClient := env.createUser(t, "U-NATPLAIN", "普通视角用户", "active", "user")
	adminUser, adminClient := env.createUser(t, "U-NATADMIN", "活动管理用户", "active", "user")
	cleanupHTTPUsers(t, env, plain.ID, adminUser.ID)
	if changed, err := env.database.AssignAdminRole(env.ctx, adminUser.ID, "activity_manager", true); err != nil || !changed {
		t.Fatalf("assign activity_manager: changed=%v err=%v", changed, err)
	}
	path := "/app?native_admin=1&p=group_admin"

	assertStrictFraming := func(name string, resp *http.Response) {
		t.Helper()
		if got := resp.Header.Get("X-Frame-Options"); got != "DENY" {
			t.Fatalf("%s X-Frame-Options = %q, want DENY", name, got)
		}
		if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Fatalf("%s CSP = %q, want frame-ancestors 'none'", name, csp)
		}
	}

	// 匿名：仍走现有登录跳转，且不得拿到放宽的 frame 头。
	anon := newWSClient(t, env.server.URL)
	resp := anon.get(path)
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("anonymous status = %d, want 303 body=%s", resp.StatusCode, body)
	}
	if loc := resp.Header.Get("Location"); loc != "/?login=1&next=/" {
		t.Fatalf("anonymous location = %q, want /?login=1&next=/", loc)
	}
	assertStrictFraming("anonymous", resp)

	// 普通登录用户：直接 303 回 /，不得拿到 SAMEORIGIN/CSP 放宽。
	req, err := http.NewRequest(http.MethodGet, plainClient.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Sec-Fetch-Dest", "iframe")
	resp = plainClient.do(req)
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("plain user status = %d, want 303 body=%s", resp.StatusCode, body)
	}
	if loc := resp.Header.Get("Location"); loc != "/" {
		t.Fatalf("plain user location = %q, want /", loc)
	}
	assertStrictFraming("plain user", resp)

	// 管理员 iframe：200 且保持 SAMEORIGIN / frame-ancestors 'self'。
	req, err = http.NewRequest(http.MethodGet, adminClient.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Sec-Fetch-Dest", "iframe")
	resp = adminClient.do(req)
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin status = %d, want 200 body=%s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("X-Frame-Options"); got != "SAMEORIGIN" {
		t.Fatalf("admin X-Frame-Options = %q, want SAMEORIGIN", got)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'self'") {
		t.Fatalf("admin CSP = %q, want frame-ancestors 'self'", csp)
	}
	if !strings.Contains(body, `window.__YXQ_AUTHENTICATED__=true;`) {
		t.Fatal("admin /app body missing authenticated shell flag")
	}
}
