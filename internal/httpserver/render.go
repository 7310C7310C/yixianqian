package httpserver

import (
	"net/http"
	"strings"
)

// render writes a complete HTML page. Output is buffered first; template
// failures become a plain 500 without leaking internals.
func (a *App) render(w http.ResponseWriter, r *http.Request, status int, page string, data PageData) {
	data.ActiveNav = canonicalNav(data.ActiveNav)
	if data.ActiveNav == "" {
		data.ActiveNav = navForPage(page)
	}
	if data.FeishuURL == "" {
		data.FeishuURL = publicFeishuAppURL
	}
	if data.PublicLanding {
		if css, js, err := loadLandingInlineAssets(); err == nil {
			data.LandingCSS, data.LandingJS = css, js
		} else {
			a.logger(r).Warn("load landing inline assets failed", "error", err)
		}
		// The anonymous landing page is cacheable at the edge (s-maxage=15) but
		// browsers must revalidate every time (max-age=0) so a tab logged in
		// later never reuses cached anonymous HTML from the same context.
		// Its login form fetches the per-user CSRF token from /api/csrf instead
		// of embedding it in the HTML. POST re-renders and responses that set
		// cookies (invalid session cleared by withSession) stay no-store.
		// (No Vary: Cookie: max-age=0 is what fixes browser reuse; Vary would
		// fragment the edge cache by each visitor's yxq_csrf cookie.)
		cacheable := (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			len(w.Header().Values("Set-Cookie")) == 0
		if cacheable {
			// max-age=0 forces browser revalidation after login; s-maxage keeps
			// the 15s edge micro-cache. No Vary: Cookie so nginx's shared cache
			// is not fragmented by the per-user yxq_csrf cookie.
			w.Header().Set("Cache-Control", "public, max-age=0, s-maxage=15")
		} else {
			w.Header().Set("Cache-Control", "no-store")
		}
	} else {
		data.CSRFToken = a.ensureCSRF(w, r)
		w.Header().Set("Cache-Control", "no-store")
	}
	body := a.renderPage(w, page, data)
	if body == nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if data.PublicLanding {
		// /login POST error pages re-render the landing template; use the same
		// public policy (style-src allows the inlined CSS) and add the inline
		// script hashes for the inlined home.js.
		policy := securityPolicyForPath("/", "'none'")
		w.Header().Set("Content-Security-Policy", addInlineScriptHashes(policy, inlineScriptHashes(body)))
	} else if hashes := inlineScriptHashes(body); len(hashes) > 0 {
		w.Header().Set("Content-Security-Policy", addInlineScriptHashes(w.Header().Get("Content-Security-Policy"), hashes))
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if _, err := w.Write(body); err != nil {
		a.logger(r).Debug("write html response failed", "error", err)
	}
}

func (a *App) renderError(w http.ResponseWriter, r *http.Request, status int, title, message string) {
	// 管理台在用户端同源 iframe 内使用：错误页若落到用户端模板，唯一的
	// 「回到首页」链接会被 frame-ancestors 'none' 拒绝，iframe 变空白。
	// 管理路径统一渲染管理台外壳，提供「返回管理台 / 重新登录」。
	if isAdminPagePath(r.URL.Path) {
		a.renderAdminError(w, r, status, title, message)
		return
	}
	a.render(w, r, status, "error", PageData{
		Title: title,
		Error: message,
	})
}

// isAdminPagePath reports whether the request belongs to the admin console.
func isAdminPagePath(path string) bool {
	return path == "/admin" || strings.HasPrefix(path, "/admin/")
}

// adminErrorData carries error-page state to the admin_error template.
type adminErrorData struct {
	Relogin bool
}

// renderAdminError renders an error page inside the admin shell so iframe
// users keep navigation and never hit a user-facing page that refuses framing.
func (a *App) renderAdminError(w http.ResponseWriter, r *http.Request, status int, title, message string) {
	data := PageData{
		Title:     title,
		Error:     message,
		Data:      adminErrorData{Relogin: status == http.StatusUnauthorized},
		PageCSS:   "admin.css",
		ActiveNav: "admin",
	}
	if user, ok := currentUser(r); ok {
		data.User = &user
	}
	a.render(w, r, status, "admin_error", data)
}

// canonicalNav keeps the admin navigation names used by admin_nav.tmpl.
func canonicalNav(name string) string {
	switch name {
	case "admin", "users", "activities", "matching", "points", "reports", "suggestions", "roles", "audit", "admin-site-assets", "admin-broadcasts":
		return name
	default:
		return ""
	}
}

// navForPage maps an SSR page template to its admin navigation entry.
func navForPage(page string) string {
	switch page {
	case "admin":
		return "admin"
	case "admin_users", "admin_user_detail":
		return "users"
	case "admin_activity_edit", "admin_activity_detail":
		return "activities"
	case "admin_matching", "admin_matching_group", "admin_matching_onetoone":
		return "matching"
	case "admin_points":
		return "points"
	case "admin_reports":
		return "reports"
	case "admin_suggestions":
		return "suggestions"
	case "admin_roles":
		return "roles"
	case "admin_audit":
		return "audit"
	case "admin_site_assets":
		return "admin-site-assets"
	case "admin_broadcast":
		return "admin-broadcasts"
	default:
		return ""
	}
}
