package httpserver

import (
	"encoding/csv"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestIntegrationAdminAuditViewExportAuditedAndFormulaSafe(t *testing.T) {
	env := setupActivitiesHTTPEnv(t, nil)
	reviewer, reviewerClient := env.createUser(t, "U-AUDSEC-REV", "审计安全审核员", "active", "user")
	actor, _ := env.createUser(t, "U-AUDSEC-ACT", "公式操作人", "active", "user")
	cleanupHTTPUsers(t, env, reviewer.ID, actor.ID)
	if changed, err := env.database.AssignAdminRole(env.ctx, reviewer.ID, "reviewer", true); err != nil || !changed {
		t.Fatalf("assign reviewer: changed=%v err=%v", changed, err)
	}
	marker := "AUDSEC" + randomHTTPDigits(t, 8)
	targetType := "-formula-" + marker
	sensitiveFilter := actor.Phone
	t.Cleanup(func() {
		_, _ = env.pool.Exec(env.ctx,
			`DELETE FROM audit_log WHERE action LIKE $1 OR (actor_user_id = $2 AND action IN ('admin.audit.view','admin.audit.export'))`,
			marker+"%", reviewer.ID)
	})

	// 准备一行包含公式注入字符的审计记录：演员名/action/target_type/target_id/legacy id。
	if _, err := env.pool.Exec(env.ctx,
		`UPDATE users SET name = '=SUM(A1)', legacy_user_id = $2 WHERE id = $1`,
		actor.ID, "-legacy-"+marker); err != nil {
		t.Fatalf("prepare actor: %v", err)
	}
	if _, err := env.pool.Exec(env.ctx,
		`INSERT INTO audit_log (actor_user_id, action, target_type, target_id, metadata)
		 VALUES ($1, '@cmd', $2, '+1+1', '{"note":"ok"}'::jsonb)`,
		actor.ID, targetType); err != nil {
		t.Fatalf("insert formula audit row: %v", err)
	}

	// 查看审计页会写 admin.audit.view，metadata 只放筛选键摘要，不带筛选值（PII）。
	resp := reviewerClient.get("/admin/audit?actor=" + url.QueryEscape(sensitiveFilter) +
		"&action=" + url.QueryEscape("no-such-action-"+marker))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("audit page status=%d body=%s", resp.StatusCode, readBody(t, resp))
	}
	resp.Body.Close()
	var viewMeta, viewAction string
	if err := env.pool.QueryRow(env.ctx,
		`SELECT COALESCE(metadata->>'filter_keys', ''), action
		 FROM audit_log
		 WHERE actor_user_id = $1 AND action = 'admin.audit.view'
		 ORDER BY id DESC LIMIT 1`, reviewer.ID).Scan(&viewMeta, &viewAction); err != nil {
		t.Fatalf("query view audit: %v", err)
	}
	if viewAction != "admin.audit.view" || !strings.Contains(viewMeta, "actor") || !strings.Contains(viewMeta, "action") {
		t.Fatalf("view audit meta=%q action=%q", viewMeta, viewAction)
	}
	var viewMetaRaw string
	if err := env.pool.QueryRow(env.ctx,
		`SELECT metadata::text FROM audit_log
		 WHERE actor_user_id = $1 AND action = 'admin.audit.view'
		 ORDER BY id DESC LIMIT 1`, reviewer.ID).Scan(&viewMetaRaw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(viewMetaRaw, sensitiveFilter) {
		t.Fatalf("view audit metadata leaked filter value: %s", viewMetaRaw)
	}
	var viewCount int
	if err := env.pool.QueryRow(env.ctx,
		`SELECT count(*) FROM audit_log WHERE actor_user_id = $1 AND action = 'admin.audit.view'`,
		reviewer.ID).Scan(&viewCount); err != nil {
		t.Fatal(err)
	}
	if viewCount != 1 {
		t.Fatalf("view audit rows = %d, want 1 (must not recurse)", viewCount)
	}

	// 导出 CSV 会写 admin.audit.export；同时验证公式注入转义。
	resp = reviewerClient.get("/admin/audit.csv?target_type=" + url.QueryEscape(targetType) +
		"&actor=" + url.QueryEscape(sensitiveFilter))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("csv status=%d body=%s", resp.StatusCode, readBody(t, resp))
	}
	if got := resp.Header.Get("X-Audit-Truncated"); got != "" {
		t.Fatalf("unexpected truncation header %q", got)
	}
	csvBody := readBody(t, resp)
	rows := parseCSVResponse(t, csvBody)
	if len(rows) != 2 {
		t.Fatalf("csv rows = %d, want header + 1 formula row: %v", len(rows), rows)
	}
	row := rows[1]
	wantCells := map[int]string{
		3: "'-legacy-" + marker,
		4: "'=SUM(A1)",
		5: "'@cmd",
		6: "'" + targetType,
		7: "'+1+1",
	}
	for idx, want := range wantCells {
		if row[idx] != want {
			t.Fatalf("csv column %d = %q, want %q (row=%v)", idx, row[idx], want, row)
		}
	}
	if row[9] != `{"note": "ok"}` && row[9] != `{"note":"ok"}` {
		t.Fatalf("csv metadata unexpectedly altered: %q", row[9])
	}

	var exportAction string
	var exportMeta string
	if err := env.pool.QueryRow(env.ctx,
		`SELECT action, metadata::text FROM audit_log
		 WHERE actor_user_id = $1 AND action = 'admin.audit.export'
		 ORDER BY id DESC LIMIT 1`, reviewer.ID).Scan(&exportAction, &exportMeta); err != nil {
		t.Fatalf("query export audit: %v", err)
	}
	if exportAction != "admin.audit.export" || !strings.Contains(exportMeta, `"exported"`) ||
		!strings.Contains(exportMeta, "target_type") {
		t.Fatalf("export audit action=%q meta=%s", exportAction, exportMeta)
	}
	if strings.Contains(exportMeta, sensitiveFilter) {
		t.Fatalf("export audit metadata leaked filter value: %s", exportMeta)
	}
}

func TestIntegrationAdminAuditExportTruncationHeader(t *testing.T) {
	env := setupActivitiesHTTPEnv(t, nil)
	reviewer, reviewerClient := env.createUser(t, "U-AUDTRUNC", "截断审核员", "active", "user")
	cleanupHTTPUsers(t, env, reviewer.ID)
	if changed, err := env.database.AssignAdminRole(env.ctx, reviewer.ID, "reviewer", true); err != nil || !changed {
		t.Fatalf("assign reviewer: changed=%v err=%v", changed, err)
	}
	marker := "AUDTRUNC" + randomHTTPDigits(t, 8)
	t.Cleanup(func() {
		_, _ = env.pool.Exec(env.ctx,
			`DELETE FROM audit_log WHERE action LIKE $1 OR (actor_user_id = $2 AND action IN ('admin.audit.export'))`,
			marker+"%", reviewer.ID)
	})
	for i := 0; i < 4; i++ {
		if _, err := env.pool.Exec(env.ctx,
			`INSERT INTO audit_log (actor_user_id, action, target_type, target_id, metadata)
			 VALUES ($1, $2, 'test', $3, '{}'::jsonb)`,
			reviewer.ID, marker+".row", marker); err != nil {
			t.Fatalf("insert trunc fixture: %v", err)
		}
	}

	env.app.auditExportMax = 3
	resp := reviewerClient.get("/admin/audit.csv?action=" + url.QueryEscape(marker))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("truncated csv status=%d body=%s", resp.StatusCode, readBody(t, resp))
	}
	if got := resp.Header.Get("X-Audit-Truncated"); got != "1" {
		t.Fatalf("X-Audit-Truncated = %q, want 1", got)
	}
	rows := parseCSVResponse(t, readBody(t, resp))
	if len(rows) != 4 {
		t.Fatalf("truncated csv rows = %d, want header + 3", len(rows))
	}

	env.app.auditExportMax = 4
	resp = reviewerClient.get("/admin/audit.csv?action=" + url.QueryEscape(marker))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("exact csv status=%d body=%s", resp.StatusCode, readBody(t, resp))
	}
	if got := resp.Header.Get("X-Audit-Truncated"); got != "" {
		t.Fatalf("exact-limit X-Audit-Truncated = %q, want empty", got)
	}
	rows = parseCSVResponse(t, readBody(t, resp))
	if len(rows) != 5 {
		t.Fatalf("exact csv rows = %d, want header + 4", len(rows))
	}
}

func parseCSVResponse(t *testing.T, body string) [][]string {
	t.Helper()
	body = strings.TrimPrefix(body, "\ufeff")
	rows, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v\n%s", err, body)
	}
	return rows
}
