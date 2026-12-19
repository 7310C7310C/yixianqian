package httpserver

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// TestIntegrationAdminReportsPagination covers reports/suggestions lists over
// 100 rows: page size 50, visible totals, previous/next links and clamped pages.
func TestIntegrationAdminReportsPagination(t *testing.T) {
	database, pool, server, ctx := newMessagesHTTPEnv(t)
	admin := createMessageUser(t, ctx, database, pool, "列表分页管理员")
	if _, err := database.AssignAdminRole(ctx, admin.ID, "super_admin", true); err != nil {
		t.Fatalf("assign role: %v", err)
	}
	client := adminSessionClient(t, database, server, admin)
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, admin.ID) })

	token := "ADMPAGE" + randomHTTPDigits(t, 10)
	reasonPrefix := token + "-R-"
	contentPrefix := token + "-S-"
	if _, err := pool.Exec(ctx, `
		INSERT INTO reports (reporter_name, target_name, reason, status, created_at)
		SELECT '分页举报人', '分页对象', $1 || lpad(g::text, 3, '0'), '待处理',
		       now() + interval '1000 seconds' - (g * interval '1 second')
		  FROM generate_series(0, 104) g`, reasonPrefix); err != nil {
		t.Fatalf("insert reports: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO suggestions (author_name, type, content, status, created_at)
		SELECT '分页反馈人', '功能建议', $1 || lpad(g::text, 3, '0'), '待处理',
		       now() + interval '1000 seconds' - (g * interval '1 second')
		  FROM generate_series(0, 104) g`, contentPrefix); err != nil {
		t.Fatalf("insert suggestions: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM reports WHERE reason LIKE $1`, reasonPrefix+"%")
		_, _ = pool.Exec(ctx, `DELETE FROM suggestions WHERE content LIKE $1`, contentPrefix+"%")
	})

	// 其他集成测试可能遗留待处理行：按真实总数断言分页展示与页数，
	// 新插入行用未来时间戳确保排在最前 105 个位置。
	var reportTotal, suggestionTotal int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM reports WHERE status = '待处理'`).Scan(&reportTotal); err != nil {
		t.Fatalf("count pending reports: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM suggestions WHERE status = '待处理'`).Scan(&suggestionTotal); err != nil {
		t.Fatalf("count pending suggestions: %v", err)
	}

	paginationExpect := func(total int) (shown, totalPages int, totalText string) {
		shown = total
		if shown > 500 {
			shown = 500
		}
		if shown == 0 {
			return shown, 0, "共 0 条"
		}
		totalPages = (shown + 49) / 50
		totalText = fmt.Sprintf("共 %d 条", shown)
		if total >= 500 {
			totalText = "共 500+ 条"
		}
		return shown, totalPages, totalText
	}

	checkList := func(base, filter string, total int, prefix string, page int, pageParam string,
		wantPresent, wantAbsent []string, wantPrev, wantNext bool) {
		t.Helper()
		shown, totalPages, totalText := paginationExpect(total)
		path := fmt.Sprintf("%s?status=%s", base, filter)
		if pageParam != "" {
			path += "&page=" + pageParam
		}
		resp := client.get(path)
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status = %d body=%s", path, resp.StatusCode, body)
		}
		if page > totalPages {
			page = totalPages
		}
		wantRecords := 50
		if page == totalPages {
			wantRecords = shown - (totalPages-1)*50
		}
		if got := strings.Count(body, `<article class="admin-record"`); got != wantRecords {
			t.Fatalf("%s record count = %d, want %d", path, got, wantRecords)
		}
		for _, want := range append([]string{
			fmt.Sprintf("第 %d / %d 页", page, totalPages), totalText,
		}, wantPresent...) {
			if !strings.Contains(body, want) {
				t.Fatalf("%s missing %q", path, want)
			}
		}
		for _, unwanted := range wantAbsent {
			if strings.Contains(body, unwanted) {
				t.Fatalf("%s unexpectedly contains %q", path, unwanted)
			}
		}
		if got := strings.Contains(body, `rel="prev"`); got != wantPrev {
			t.Fatalf("%s prev link = %v, want %v", path, got, wantPrev)
		}
		if got := strings.Contains(body, `rel="next"`); got != wantNext {
			t.Fatalf("%s next link = %v, want %v", path, got, wantNext)
		}
		if pageParam == "" && totalPages > 1 {
			if !strings.Contains(body, "page=2") || !strings.Contains(body, "status="+filter) {
				t.Fatalf("%s next link lost filter/page", path)
			}
		}
	}

	_, reportPages, _ := paginationExpect(reportTotal)
	_, suggestionPages, _ := paginationExpect(suggestionTotal)
	// 自己插入 105 条，至少 3 页；第 2 页必须出现后半段而不是第 1 条。
	if reportPages < 3 || suggestionPages < 3 {
		t.Fatalf("unexpected pages reports=%d suggestions=%d", reportPages, suggestionPages)
	}
	checkList("/admin/reports", "pending", reportTotal, reasonPrefix, 1, "",
		[]string{reasonPrefix + "000"}, []string{reasonPrefix + "050"}, false, true)
	checkList("/admin/reports", "pending", reportTotal, reasonPrefix, 2, "2",
		[]string{reasonPrefix + "050"}, []string{reasonPrefix + "000"}, true, true)
	checkList("/admin/reports", "pending", reportTotal, reasonPrefix, 3, "3",
		[]string{reasonPrefix + "104"}, nil, true, reportPages > 3)
	checkList("/admin/reports", "pending", reportTotal, reasonPrefix, reportPages, "999",
		nil, nil, reportPages > 1, false)

	checkList("/admin/suggestions", "pending", suggestionTotal, contentPrefix, 1, "",
		[]string{contentPrefix + "000"}, []string{contentPrefix + "050"}, false, true)
	checkList("/admin/suggestions", "pending", suggestionTotal, contentPrefix, 2, "2",
		[]string{contentPrefix + "050"}, []string{contentPrefix + "000"}, true, true)
	checkList("/admin/suggestions", "pending", suggestionTotal, contentPrefix, 3, "3",
		[]string{contentPrefix + "104"}, nil, true, suggestionPages > 3)
	checkList("/admin/suggestions", "pending", suggestionTotal, contentPrefix, suggestionPages, "999",
		nil, nil, suggestionPages > 1, false)
}
