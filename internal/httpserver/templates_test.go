package httpserver

import (
	"bytes"
	"io/fs"
	"reflect"
	"regexp"
	"strings"
	"testing"

	webassets "github.com/7310C7310C/yixianqian/web"
)

func TestPageDataHasNoPageSpecificRootFields(t *testing.T) {
	typ := reflect.TypeOf(PageData{})
	for _, name := range []string{"Next", "Token", "Phone", "MediaMaxMB"} {
		if _, ok := typ.FieldByName(name); ok {
			t.Fatalf("PageData still exposes page-specific field %q", name)
		}
	}
	for _, name := range []string{"Next", "Phone"} {
		if _, ok := reflect.TypeOf(homePageData{}).FieldByName(name); !ok {
			t.Fatalf("homePageData missing %q", name)
		}
	}
	for _, name := range []string{"Token", "Phone"} {
		if _, ok := reflect.TypeOf(activatePageData{}).FieldByName(name); !ok {
			t.Fatalf("activatePageData missing %q", name)
		}
	}
	if _, ok := reflect.TypeOf(adminActivityEditPageData{}).FieldByName("MediaMaxMB"); !ok {
		t.Fatal("adminActivityEditPageData missing MediaMaxMB")
	}
	if _, ok := reflect.TypeOf(adminActivityDetailPageData{}).FieldByName("MediaMaxMB"); !ok {
		t.Fatal("adminActivityDetailPageData missing MediaMaxMB")
	}
	if _, ok := reflect.TypeOf(adminBroadcastPageData{}).FieldByName("MediaMaxMB"); !ok {
		t.Fatal("adminBroadcastPageData missing MediaMaxMB")
	}
}

func TestHomeAndActivateRenderPageScopedFieldsViaData(t *testing.T) {
	tpl, err := LoadTemplates()
	if err != nil {
		t.Fatalf("load templates: %v", err)
	}
	var home bytes.Buffer
	if err := tpl.Render(&home, "home", PageData{
		Title: publicLandingTitle, PublicLanding: true, LoginOpen: true,
		Data: homePageData{Next: "/?admin=1", Phone: "138 0013 8000"},
	}); err != nil {
		t.Fatalf("render home: %v", err)
	}
	homeHTML := home.String()
	for _, want := range []string{
		`name="next" value="/?admin=1"`,
		`name="phone" type="tel" inputmode="tel" autocomplete="username"
             value="138 0013 8000"`,
	} {
		if !strings.Contains(homeHTML, want) {
			t.Fatalf("home template missing %q", want)
		}
	}
	var activate bytes.Buffer
	if err := tpl.Render(&activate, "activate", PageData{
		Title: "设定密码", ScanSafe: true, CopyPage: "activate",
		Data: activatePageData{NameHTML: asciiEntityText("测试用户"), Token: "tok", Phone: "138****06"},
	}); err != nil {
		t.Fatalf("render activate: %v", err)
	}
	activateHTML := activate.String()
	for _, want := range []string{`name="token" value="tok"`, "138****06"} {
		if !strings.Contains(activateHTML, want) {
			t.Fatalf("activate template missing %q", want)
		}
	}
}

func TestLoadTemplatesAndRenderPages(t *testing.T) {
	tpl, err := LoadTemplates()
	if err != nil {
		t.Fatalf("load templates: %v", err)
	}
	for _, page := range []string{"home", "activate", "error", "admin_site_assets"} {
		if !tpl.HasPage(page) {
			t.Fatalf("missing page %q", page)
		}
	}

	cases := []struct {
		name    string
		page    string
		data    PageData
		want    []string
		notWant []string
	}{
		{
			name: "home",
			page: "home",
			data: PageData{
				Title:         publicLandingTitle,
				PageCSS:       "register.css",
				FeishuURL:     publicFeishuAppURL,
				PublicLanding: true,
				Data:          homePageData{},
			},
			want: []string{
				"<!doctype html>", `lang="zh-CN"`, "<title>" + publicLandingTitle + "</title>",
				`class="shell-body public-landing home-pending"`,
				`/static/home.css`, `/static/home.js`,
				`href="/register?from=home"`, `data-login-open`, `data-login-modal`, `action="/login"`, `id="feishu"`,
				`data-home-text="hero.ctaRegister"`, `data-home-aria="features.label"`,
				publicFeishuAppURL, `target="_blank"`, `rel="noopener noreferrer"`,
			},
			notWant: []string{
				`id="app"`, `feishu-qr`, "跳至主要内容", "shell-header",
				"shell-account", "立即注册", "人工审核", "二维码",
				`/static/app.css`, `/static/shell.css`, `lang="en"`,
				"A trusted place", "Create account", "Used the Feishu version before?",
			},
		},
		{
			name: "activate",
			page: "activate",
			data: PageData{
				Title: "设定密码", CSRFToken: "csrf-value",
				ScanSafe: true, CopyPage: "activate",
				Data: activatePageData{
					NameHTML: asciiEntityText("测试用户"),
					Token:    "tok",
					Phone:    "138****06",
				},
			},
			want: []string{
				`name="token" value="tok"`, "138****06",
				`data-copy-page="activate"`, `data-copy-text="activate.title"`,
				"&#27979;&#35797;&#29992;&#25143;",
			},
			notWant: []string{"测试用户", `/static/app.css`, `/static/shell.css`},
		},
		{
			name: "password",
			page: "password",
			data: PageData{
				Title: "修改密码", CSRFToken: "csrf-value", ScanSafe: true, CopyPage: "password",
				Data: passwordPageData{Required: true},
			},
			want: []string{
				`data-copy-page="password"`, `data-copy-text="password.required"`,
				`action="/password"`, `name="current_password"`,
			},
			notWant: []string{"账号安全", `/static/app.css`, `/static/shell.css`},
		},
		{
			name: "register_done",
			page: "register_done",
			data: PageData{
				Title: "资料审核中", CSRFToken: "csrf-value", PageCSS: "register.css",
				ScanSafe: true, CopyPage: "register_done",
				Data: registerDoneData{CopyKey: "register_done.pending", LoggedIn: true, PhoneMasked: "138****00"},
			},
			want: []string{
				`data-copy-page="register_done"`, `data-copy-text="register_done.pending.heading"`,
				`data-copy-text="register_done.pending.message"`, "138****00", `action="/logout"`,
			},
			notWant: []string{"查看我的资料", `/static/app.css`, `/static/shell.css`},
		},
		{
			name: "public_error",
			page: "public_error",
			data: PageData{
				Title: "启用链接无效", ScanSafe: true, CopyPage: "public_error",
				ErrorCode: publicErrorActivateInvalid,
				Data:      publicErrorData{Code: publicErrorActivateInvalid},
			},
			want: []string{
				`data-copy-page="public_error"`, `data-error-code="activate_invalid"`,
				`data-copy-error="heading"`, `data-copy-error="message"`, `data-copy-error="action"`,
				`/static/auth.css`, `/static/public-copy.js`,
			},
			notWant: []string{`/static/app.css`, `/static/shell.css`, `class="shell-header"`},
		},
		{
			name: "not_found",
			page: "not_found",
			data: PageData{Title: "找不到页面", ScanSafe: true, CopyPage: "not_found"},
			want: []string{
				`data-copy-page="not_found"`, `data-copy-text="not_found.title"`,
				`href="/"`, `/static/public-copy.js`,
			},
			notWant: []string{`/static/app.css`, `/static/shell.css`},
		},
		{
			name: "error",
			page: "error",
			data: PageData{Title: "找不到页面", Error: "页面不存在"},
			want: []string{"找不到页面", "页面不存在"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := tpl.Render(&buf, tc.page, tc.data); err != nil {
				t.Fatalf("render: %v", err)
			}
			html := buf.String()
			for _, want := range tc.want {
				if !strings.Contains(html, want) {
					t.Fatalf("missing %q in output", want)
				}
			}
			for _, unwanted := range tc.notWant {
				if strings.Contains(html, unwanted) {
					t.Fatalf("unexpected %q in output", unwanted)
				}
			}
		})
	}
}

// TestTemplatesVersionStaticAssets 防止静态资源引用漏掉 cache-busting 参数：
// 静态文件以 public, max-age=3600 下发，版本参数缺失会让部署后仍用旧样式。
func TestTemplatesVersionStaticAssets(t *testing.T) {
	tpl, err := LoadTemplates()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	data := PageData{Title: "错误", PageCSS: "admin.css", ActiveNav: "admin"}
	if err := tpl.Render(&buf, "error", data); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	for _, want := range []string{
		`/static/app.css?v=`,
		`/static/shell.css?v=`,
		`/static/admin.css?v=`,
		`/static/admin.js?v=`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("layout missing cache-busted %q", want)
		}
	}
	for _, unwanted := range []string{
		`/static/app.css"`,
		`/static/shell.css"`,
		`/static/admin.css"`,
		`/static/admin.js"`,
	} {
		if strings.Contains(html, unwanted) {
			t.Fatalf("layout still references unversioned %q", unwanted)
		}
	}

	for name, want := range map[string]string{
		"templates/pages/admin_matching_group.tmpl":    `/static/admin_matching.js?v={{assetVersion}}`,
		"templates/pages/admin_matching_onetoone.tmpl": `/static/admin_matching.js?v={{assetVersion}}`,
	} {
		body, err := fs.ReadFile(webassets.FS, name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), want) {
			t.Fatalf("%s missing %q", name, want)
		}
	}
}

// TestLayoutLoadsAdminCSSOnce 覆盖管理台公共样式的唯一加载点：PageCSS 不是
// admin.css 的页面（如麦穗/用户详情）由 layout 补 admin.css，已经是 admin.css
// 的页面不得重复；模块 CSS 不再用 @import 版本参数耦合。
func TestLayoutLoadsAdminCSSOnce(t *testing.T) {
	tpl, err := LoadTemplates()
	if err != nil {
		t.Fatal(err)
	}
	adminLink := `/static/admin.css?v=` + assetVersion + `"`
	for _, tc := range []struct {
		name    string
		pageCSS string
		wantCSS string
	}{
		{name: "admin", pageCSS: "admin.css", wantCSS: `/static/admin.css?v=`},
		{name: "points", pageCSS: "admin_points.css", wantCSS: `/static/admin_points.css?v=`},
		{name: "user detail", pageCSS: "admin_user_detail.css", wantCSS: `/static/admin_user_detail.css?v=`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			data := PageData{Title: "管理", PageCSS: tc.pageCSS, ActiveNav: "admin"}
			if err := tpl.Render(&buf, "error", data); err != nil {
				t.Fatal(err)
			}
			html := buf.String()
			if got := strings.Count(html, adminLink); got != 1 {
				t.Fatalf("admin.css link count = %d, want 1", got)
			}
			if !strings.Contains(html, tc.wantCSS) {
				t.Fatalf("layout missing page stylesheet %q", tc.wantCSS)
			}
		})
	}
}

// TestPublicHomeAndCSSModulesDoNotLoadAdminCSS guards the single admin.css
// load point: the public landing page never links it, and module CSS must not
// reintroduce @import coupling (layout injects admin.css for admin pages).
func TestPublicHomeAndCSSModulesDoNotLoadAdminCSS(t *testing.T) {
	tpl, err := LoadTemplates()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := tpl.Render(&buf, "home", PageData{
		Title: publicLandingTitle, PublicLanding: true, LoginOpen: true,
		Data: homePageData{},
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "/static/admin.css") {
		t.Fatal("public home render references /static/admin.css")
	}

	commentRE := regexp.MustCompile(`(?s)/\*.*?\*/`)
	importRE := regexp.MustCompile(`(?i)@import\s+[^;]*admin\.css`)
	cssCount := 0
	err = fs.WalkDir(webassets.FS, "static", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(path, ".gz") || strings.HasSuffix(path, ".br") || !strings.HasSuffix(path, ".css") {
			return nil
		}
		body, err := fs.ReadFile(webassets.FS, path)
		if err != nil {
			return err
		}
		cssCount++
		css := commentRE.ReplaceAllString(string(body), "")
		if loc := importRE.FindString(css); loc != "" {
			t.Errorf("%s has duplicate admin.css @import: %q", path, loc)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if cssCount == 0 {
		t.Fatal("no embedded CSS files found under static/")
	}
}

func TestTemplatesEscapeUserData(t *testing.T) {
	tpl, err := LoadTemplates()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	phone := `<script>alert(1)</script>`
	if err := tpl.Render(&buf, "home", PageData{
		Title: publicLandingTitle, PublicLanding: true, LoginOpen: true,
		Data: homePageData{Phone: phone},
	}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Contains(out, phone) {
		t.Fatal("user data was not escaped")
	}
	if !strings.Contains(out, "&lt;script&gt;") {
		t.Fatal("expected escaped phone")
	}
}
