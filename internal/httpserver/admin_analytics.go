package httpserver

import (
	"net/http"
)

// handleAdminAnalyticsPage 渲染运营看板：只读聚合统计与近 14 天埋点趋势。
// 权限复用 audit.view（与审计日志一致），页面与 DB 查询都不返回个人明细。
func (a *App) handleAdminAnalyticsPage(w http.ResponseWriter, r *http.Request, access adminAccess) {
	analytics, err := a.db.AdminAnalytics(r.Context(), a.clock.Now())
	if err != nil {
		a.logger(r).Error("load admin analytics failed", "error", err)
		a.renderError(w, r, http.StatusInternalServerError, "系统暂时无法处理", "请稍后再试。")
		return
	}
	a.render(w, r, http.StatusOK, "admin_analytics", PageData{
		Title:     "运营看板",
		User:      &access.User,
		Data:      analytics,
		PageCSS:   "admin.css",
		ActiveNav: "audit",
	})
}
