package httpserver

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/7310C7310C/yixianqian/internal/db"
)

func TestIntegrationAdminReportAPIHandleNotifiesReporter(t *testing.T) {
	database, pool, server, ctx := newMessagesHTTPEnv(t)
	moderator := createMessageUser(t, ctx, database, pool, "API举报管理员")
	reporter := createMessageUser(t, ctx, database, pool, "API举报人")
	author := createMessageUser(t, ctx, database, pool, "API留言作者")
	target := createMessageUser(t, ctx, database, pool, "API对象")
	if _, err := database.AssignAdminRole(ctx, moderator.ID, "content_moderator", true); err != nil {
		t.Fatalf("assign role: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = ANY($1)`,
			[]int64{moderator.ID, reporter.ID, author.ID, target.ID})
	})

	var messageID, reportID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO messages (target_user_id, author_id, author_name, content, status)
		VALUES ($1, $2, $3, $4, '正常') RETURNING id`,
		target.ID, author.ID, author.Name, "API 待举报留言").Scan(&messageID); err != nil {
		t.Fatalf("insert message: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO reports (reporter_id, target_user_id, target_message_id,
		                     reporter_name, target_name, reason, status)
		VALUES ($1, $2, $3, $4, $5, $6, '待处理') RETURNING id`,
		reporter.ID, target.ID, messageID, reporter.Name, target.Name, "API 举报原因").
		Scan(&reportID); err != nil {
		t.Fatalf("insert report: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM notifications WHERE user_id = ANY($1)`,
			[]int64{reporter.ID, author.ID})
		_, _ = pool.Exec(ctx, `DELETE FROM reports WHERE id = $1`, reportID)
		_, _ = pool.Exec(ctx, `DELETE FROM messages WHERE id = $1`, messageID)
	})

	client := adminSessionClient(t, database, server, moderator)
	if resp := client.get("/admin/reports?status=pending"); resp.StatusCode != http.StatusOK {
		t.Fatalf("reports page status = %d", resp.StatusCode)
	}
	csrf := client.csrfCookie()
	if csrf == "" {
		t.Fatal("csrf cookie missing")
	}

	// 统一守卫：缺 CSRF 403；超大请求体 413。
	resp := client.postJSON(fmt.Sprintf("/api/admin/reports/%d/handle", reportID), "",
		map[string]any{"action": "delete"})
	if resp.StatusCode != http.StatusForbidden || profileAPIErrorCode(t, resp) != "csrf_invalid" {
		t.Fatalf("report api without csrf status = %d", resp.StatusCode)
	}
	resp = client.postJSON(fmt.Sprintf("/api/admin/reports/%d/handle", reportID), csrf,
		map[string]any{"action": "delete", "note": strings.Repeat("A", 70<<10)})
	if resp.StatusCode != http.StatusRequestEntityTooLarge || profileAPIErrorCode(t, resp) != "payload_too_large" {
		t.Fatalf("oversized report api status = %d body=%s", resp.StatusCode, readBody(t, resp))
	}

	resp = client.postJSON(fmt.Sprintf("/api/admin/reports/%d/handle", reportID), csrf,
		map[string]any{"action": "delete", "note": "API 删除并受理"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("report api handle status = %d body=%s", resp.StatusCode, readBody(t, resp))
	}
	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM reports WHERE id = $1`, reportID).Scan(&status); err != nil {
		t.Fatalf("load report: %v", err)
	}
	if status != db.ReportStatusApproved {
		t.Fatalf("report status = %q, want approved", status)
	}
	var reporterCount, authorCount int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM notifications
		 WHERE user_id = $1 AND kind = 'report' AND title = '举报已处理'
		   AND payload->>'dedupe_key' = $2`,
		reporter.ID, fmt.Sprintf("report-handled:%d:reporter", reportID)).Scan(&reporterCount); err != nil {
		t.Fatalf("count reporter notification: %v", err)
	}
	if reporterCount != 1 {
		t.Fatalf("reporter notifications = %d, want 1", reporterCount)
	}
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM notifications
		 WHERE user_id = $1 AND kind = 'message_moderation' AND title = '你的留言已被删除'
		   AND payload->>'dedupe_key' = $2`,
		author.ID, fmt.Sprintf("report-handled:%d:author", reportID)).Scan(&authorCount); err != nil {
		t.Fatalf("count author notification: %v", err)
	}
	if authorCount != 1 {
		t.Fatalf("author notifications = %d, want 1", authorCount)
	}
}
