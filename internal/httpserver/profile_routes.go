package httpserver

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/7310C7310C/yixianqian/internal/db"
)

func init() { registerModule(registerProfile) }

func registerProfile(a *App, mux *http.ServeMux) {
	mux.HandleFunc("GET /profile/photo/{id}", a.handleProfilePhotoServe)

}

func profileIsObserver(p db.Profile) bool {
	return p.AccountKind == "observer" || p.AccountStatus == "observer"
}

func profileAccountCanBrowse(status string) bool {
	switch status {
	case "active", "matched", "observer":
		return true
	}
	return false
}

func profileCanBrowse(p db.Profile) bool {
	return profileAccountCanBrowse(p.AccountStatus)
}

func profilePubliclyVisible(p db.Profile) bool {
	return profileAccountCanBrowse(p.AccountStatus)
}

func profileCanEdit(p db.Profile) bool {
	if profileIsObserver(p) {
		return false
	}
	return p.AccountStatus == "active" || p.AccountStatus == "matched"
}

func profileGateMessage(p db.Profile) string {
	if profileIsObserver(p) {
		return "观察员账号仅可浏览，无法修改资料。"
	}
	switch p.AccountStatus {
	case "pending":
		return "资料审核中，通过后即可修改。"
	case "rejected":
		return "很抱歉，你的资料未通过审核，如有疑问请联系管理员。"
	case "left":
		return "你已暂时退出相亲市场，如需恢复请联系管理员。"
	case "disabled":
		return "账号已停用，请联系管理员。"
	}
	return "目前账号状态无法使用此功能。"
}

var errInvalidProfileRef = errors.New("httpserver: invalid profile reference")

func (a *App) resolveProfile(ctx context.Context, raw string) (db.Profile, error) {
	ref := strings.TrimSpace(raw)
	if ref == "" || len(ref) > 64 {
		return db.Profile{}, errInvalidProfileRef
	}
	for _, c := range ref {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' {
			continue
		}
		return db.Profile{}, errInvalidProfileRef
	}
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil && id > 0 {
		p, err := a.db.GetProfile(ctx, id)
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, db.ErrNotFound) {
			return db.Profile{}, err
		}
	}
	return a.db.GetProfileByLegacyID(ctx, ref)
}

func (a *App) handleProfilePhotoServe(w http.ResponseWriter, r *http.Request) {
	user, ok := currentUser(r)
	if !ok {
		http.Error(w, "需要登录", http.StatusUnauthorized)
		return
	}
	mediaID := r.PathValue("id")
	if !validMediaID(mediaID) {
		http.NotFound(w, r)
		return
	}
	// /profile/photo 与 /cards/photo 共用同一套授权：本人、短时牌堆/详情 owner grant、
	// 或持久关系（任一方向有效喜欢/同活动/消息/管理员）。旧实现只校验「双方可浏览」，
	// 任何登录用户拿到 UUID 就能取跨用户照片，属同类越权，批次10 一并收口。
	viewer, err := a.db.GetSocialViewer(r.Context(), user.ID)
	if errors.Is(err, db.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		a.logger(r).Error("load profile photo viewer failed", "error", err, "user_id", user.ID)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if _, _, allowed := socialAccountState(viewer, false); !allowed {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var photo db.Media
	base, err := a.db.GetCardPhotoBase(r.Context(), mediaID, user.ID)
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
			photo = base.Media
		} else {
			photo, err = a.db.GetCardPhotoForViewer(r.Context(), mediaID, user.ID)
		}
	}
	if errors.Is(err, db.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		a.logger(r).Error("load profile photo failed", "error", err, "media_id", mediaID)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	switch r.URL.Query().Get("size") {
	case "hero":
		a.serveMediaHero(w, r, mediaObject{
			ID:         mediaID,
			ObjectKey:  photo.ObjectKey,
			ObjectSize: photo.ByteSize,
			ObjectType: photo.ContentType,
			ThumbKey:   photo.ThumbKey,
			ThumbSize:  photo.ThumbSize,
			Width:      photo.Width,
		})
	case "thumb":
		a.serveThumbRequest(w, r, mediaObject{
			ID:         mediaID,
			ObjectKey:  photo.ObjectKey,
			ObjectSize: photo.ByteSize,
			ObjectType: photo.ContentType,
			ThumbKey:   photo.ThumbKey,
			ThumbSize:  photo.ThumbSize,
			Width:      photo.Width,
		})
	default:
		a.serveMediaObject(w, r, mediaObject{
			ID:         mediaID,
			ObjectKey:  photo.ObjectKey,
			ObjectSize: photo.ByteSize,
			ObjectType: photo.ContentType,
			ThumbKey:   photo.ThumbKey,
			ThumbSize:  photo.ThumbSize,
			Width:      photo.Width,
		}, false)
	}
}
