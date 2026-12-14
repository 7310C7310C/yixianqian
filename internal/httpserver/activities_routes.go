package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/7310C7310C/yixianqian/internal/auth"
	"github.com/7310C7310C/yixianqian/internal/db"
)

func init() { registerModule(registerActivities) }

// activitySigninLimiter limits failed and successful self sign-in attempts per
// user. Eight attempts per minute mirrors the v1 endpoint.
var activitySigninLimiter = auth.NewLimiter(8, time.Minute)

func registerActivities(a *App, mux *http.ServeMux) {
	mux.HandleFunc("GET /activities/{id}/poster", a.handleActivityPoster)

}

// activitiesViewGate applies the legacy browse gate: pending, rejected, left
// and disabled accounts are blocked; active, matched and observer may view.
func (a *App) activitiesViewGate(ctx context.Context, user db.User) (kind, status string, ok bool) {
	kind, status, err := a.db.GetAccountState(ctx, user.ID)
	if errors.Is(err, db.ErrNotFound) {
		return "", "", false
	}
	if err != nil {
		return "", "", false
	}
	switch status {
	case "active", "matched", "observer":
		return kind, status, true
	default:
		return kind, status, false
	}
}

func (a *App) requireActivityViewHTML(w http.ResponseWriter, r *http.Request, user db.User) bool {
	kind, status, ok := a.activitiesViewGate(r.Context(), user)
	if ok {
		return true
	}
	code := activityViewGateCode(kind, status)
	if code == "account_unavailable" && status == "" {
		a.renderError(w, r, http.StatusForbidden, "账号状态异常", "找不到账号状态，请联系管理员。")
		return false
	}
	a.renderError(w, r, http.StatusForbidden, "无法使用", activityGateMessage(kind, status))
	return false
}

func validSigninCode(raw string) bool {
	code := strings.TrimSpace(raw)
	if len(code) != 4 {
		return false
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// decodeSigninCode accepts {"code":"0123"} or {"code":1234} for API clients and
// preserves string leading zeros. Invalid types yield an empty value.
func decodeSigninCode(r *http.Request) string {
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		dec := json.NewDecoder(io.LimitReader(r.Body, 4<<10))
		dec.UseNumber()
		var payload struct {
			Code any `json:"code"`
		}
		if err := dec.Decode(&payload); err != nil {
			return ""
		}
		switch v := payload.Code.(type) {
		case string:
			return v
		case json.Number:
			return v.String()
		default:
			return ""
		}
	}
	if err := r.ParseForm(); err != nil {
		return ""
	}
	return r.PostFormValue("code")
}

func activityRefFromRequest(r *http.Request) string {
	return strings.TrimSpace(r.PathValue("id"))
}
