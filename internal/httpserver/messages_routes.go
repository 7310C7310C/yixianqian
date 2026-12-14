package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/7310C7310C/yixianqian/internal/auth"
	"github.com/7310C7310C/yixianqian/internal/db"
)

const (
	maxMessageJSONBytes = 64 << 10
	contentModeratePerm = "content.moderate"
)

var (
	messageCreateLimiter = auth.NewLimiter(20, time.Minute)
	messageReportLimiter = auth.NewLimiter(5, time.Minute)
)

func init() { registerModule(registerMessageRoutes) }

func registerMessageRoutes(a *App, mux *http.ServeMux) {

}

func messageViewBlock(status string) (string, bool) {
	switch status {
	case "pending":
		return "资料审核中，通过后即可使用一线牵 App。", true
	case "rejected":
		return "很抱歉，你的资料未通过审核，如有疑问请联系管理员。", true
	case "left":
		return "你已暂时退出相亲市场，如需恢复请联系管理员。", true
	case "disabled":
		return "账号已停用，请联系管理员。", true
	default:
		return "", false
	}
}

func messagePostBlock(status string) (string, bool) {
	if status == "matched" {
		return "你目前处于已脱单状态，不能留言；请先在「我的」页恢复单身。", true
	}
	return messageViewBlock(status)
}

func (a *App) isModerator(ctx context.Context, user db.User) bool {
	ok, err := a.db.UserHasAdminPermission(ctx, user.ID, contentModeratePerm)
	if err != nil {
		a.log.Error("check moderator permission failed", "error", err, "user_id", user.ID)
		return false
	}
	if ok {
		return true
	}
	return false
}

func takeRateLimit(limiter *auth.Limiter, key string) (bool, int) {
	ok, retry := limiter.Allow(key)
	return ok, int(retry.Seconds()) + 1
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func (a *App) notifyMessageReport(ctx context.Context, reporter db.User, msg db.Message, reason string, reportID int64) {
	ids, err := a.db.ListAdminUserIDs(ctx, contentModeratePerm)
	if err != nil {
		a.log.Error("list moderators for report notification failed", "error", err)
		return
	}
	if len(ids) == 0 {
		return
	}
	reporterName, err := a.db.DisplayName(ctx, reporter.ID)
	if err != nil || reporterName == "" {
		reporterName = reporter.Name
	}
	content := truncateRunes(msg.Content, 200)
	body := fmt.Sprintf("举报人：%s；被举报人：%s；卡片主人：%s；内容：%s",
		reporterName, msg.AuthorName, msg.TargetName, content)
	if reason != "" {
		body += "；原因：" + truncateRunes(reason, 200)
	}
	link := "/messages?target=" + strconv.FormatInt(msg.TargetUserID, 10)
	for _, adminID := range ids {
		if _, err := a.db.CreateNotificationOnce(ctx, db.NotificationInput{
			UserID:    adminID,
			Kind:      "message_report",
			Title:     "收到留言举报",
			Body:      body,
			Link:      link,
			DedupeKey: fmt.Sprintf("message-report:%d:%d:%d", msg.ID, reportID, adminID),
		}); err != nil {
			a.log.Error("create report notification failed", "error", err, "admin_id", adminID, "message_id", msg.ID)
		}
	}
}

func truncateRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max]) + "…"
}

func parsePathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func parseOptionalIDString(raw string) (*int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return nil, fmt.Errorf("invalid id")
	}
	return &id, nil
}

func parseOptionalIDJSON(raw json.RawMessage) (*int64, error) {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" || string(raw) == `""` {
		return nil, nil
	}
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		return parseOptionalIDString(asString)
	}
	var asNumber json.Number
	if err := json.Unmarshal(raw, &asNumber); err == nil {
		id, err := strconv.ParseInt(asNumber.String(), 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("invalid id")
		}
		return &id, nil
	}
	return nil, fmt.Errorf("invalid id")
}
