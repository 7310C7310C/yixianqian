package httpserver

import (
	"errors"
	"net/http"
	"time"

	"github.com/7310C7310C/yixianqian/internal/auth"
	"github.com/7310C7310C/yixianqian/internal/db"
)

func init() { registerModule(registerSocial) }

// social-rate limits mirror the v1 handler limits. They are process-wide and
// keyed by user id, which is enough for the current single-process deployment.
var (
	socialLikeLimiter   = auth.NewLimiter(10, time.Minute)
	socialPraiseLimiter = auth.NewLimiter(20, time.Minute)
)

func registerSocial(a *App, mux *http.ServeMux) {
	mux.HandleFunc("GET /cards/photo/{id}", a.handleCardPhoto)

}

// socialAccountState applies the v1 account gates. active=true is the stricter
// "single user may interact" gate; active=false is the browse gate.
func socialAccountState(u db.SocialViewer, active bool) (code, message string, ok bool) {
	if u.Status != "active" {
		return "account_disabled", "账号已停用，请联络管理员。", false
	}
	if u.AccountKind == "observer" || u.AccountStatus == "observer" {
		if active {
			return "observer_readonly", "观察员账号仅可浏览，不能进行此操作。", false
		}
		return "", "", true
	}
	switch u.AccountStatus {
	case "active":
		return "", "", true
	case "matched":
		if active {
			return "account_matched", "你目前为已脱单状态，请先在「我的」页恢复单身。", false
		}
		return "", "", true
	case "pending":
		return "account_pending", "资料审核中，通过后即可使用一线牵。", false
	case "rejected":
		return "account_rejected", "很抱歉，你的资料未通过审核，如有疑问请联络管理员。", false
	case "left":
		return "account_left", "你已暂时退出相亲市场，如需恢复请联络管理员。", false
	default:
		return "account_unavailable", "账号目前无法使用，请联络管理员。", false
	}
}

func (a *App) handleCardPhoto(w http.ResponseWriter, r *http.Request) {
	user, ok := currentUser(r)
	if !ok {
		http.Error(w, "需要登录", http.StatusUnauthorized)
		return
	}
	viewer, err := a.db.GetSocialViewer(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if _, _, allowed := socialAccountState(viewer, false); !allowed {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	if !validMediaID(id) {
		http.NotFound(w, r)
		return
	}
	// 默认拒绝：只有本进程刚下发给该 viewer 的牌堆/详情照片（短时 grant）或
	// 本人/管理员/点赞/同活动/消息对手方等持久关系才放行；不存在与无权都回 404。
	var m db.Media
	base, err := a.db.GetCardPhotoBase(r.Context(), id, user.ID)
	if err == nil {
		granted := false
		if a.photoGrants != nil {
			for _, ownerID := range base.GalleryUserIDs {
				if a.photoGrants.AllowedOwner(user.ID, ownerID) {
					granted = true
					break
				}
			}
		}
		if granted {
			m = base.Media
		} else {
			m, err = a.db.GetCardPhotoForViewer(r.Context(), id, user.ID)
		}
	}
	if errors.Is(err, db.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		a.logger(r).Error("load card photo failed", "error", err, "media_id", id)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	switch r.URL.Query().Get("size") {
	case "hero":
		a.serveMediaHero(w, r, mediaObject{
			ID:         m.ID,
			ObjectKey:  m.ObjectKey,
			ObjectSize: m.ByteSize,
			ObjectType: m.ContentType,
			ThumbKey:   m.ThumbKey,
			ThumbSize:  m.ThumbSize,
			Width:      m.Width,
		})
	case "thumb":
		a.serveThumbRequest(w, r, mediaObject{
			ID:         m.ID,
			ObjectKey:  m.ObjectKey,
			ObjectSize: m.ByteSize,
			ObjectType: m.ContentType,
			ThumbKey:   m.ThumbKey,
			ThumbSize:  m.ThumbSize,
			Width:      m.Width,
		})
	default:
		a.serveMediaObject(w, r, mediaObject{
			ID:         m.ID,
			ObjectKey:  m.ObjectKey,
			ObjectSize: m.ByteSize,
			ObjectType: m.ContentType,
			ThumbKey:   m.ThumbKey,
			ThumbSize:  m.ThumbSize,
			Width:      m.Width,
		}, false)
	}
}
