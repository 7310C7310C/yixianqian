package httpserver

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// TestIntegrationObserverReadOnlyWrites 覆盖观察员只读承诺：留言、建议、反馈
// （含 legacy JSON 与 HTML /feedback 表单）都返回 403；普通用户不受影响。
func TestIntegrationObserverReadOnlyWrites(t *testing.T) {
	env := setupProfileHTTPEnv(t)
	obsKind, obsKindClient := env.createUser(t, "U-OBSKIND", "观察员类型", "active", "observer")
	obsStatus, obsStatusClient := env.createUser(t, "U-OBSSTAT", "观察员状态", "observer", "user")
	target, _ := env.createUser(t, "U-OBSTARGET", "观察目标", "active", "user")
	plain, plainClient := env.createUser(t, "U-OBSPLAIN", "普通留言者", "active", "user")
	cleanupHTTPUsers(t, env, obsKind.ID, obsStatus.ID, target.ID, plain.ID)
	if _, err := env.pool.Exec(env.ctx,
		`UPDATE users SET id_card_valid = true WHERE id = ANY($1)`,
		[]int64{obsKind.ID, obsStatus.ID}); err != nil {
		t.Fatalf("verify observer id cards: %v", err)
	}
	targetRef := *target.LegacyUserID

	for _, tc := range []struct {
		name   string
		userID int64
		client *wsClient
	}{
		{"account_kind_observer", obsKind.ID, obsKindClient},
		{"account_status_observer", obsStatus.ID, obsStatusClient},
	} {
		t.Run(tc.name, func(t *testing.T) {
			csrf := tc.client.csrfCookie()
			if csrf == "" {
				t.Fatal("observer client missing csrf cookie")
			}

			resp := profileJSONRequest(t, tc.client, http.MethodPost, "/legacy/api/messages", csrf,
				map[string]any{"target_openid": targetRef, "content": "观察员不应能留言"})
			body := readBody(t, resp)
			if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "观察员") {
				t.Fatalf("observer message status=%d body=%s", resp.StatusCode, body)
			}

			resp = profileJSONRequest(t, tc.client, http.MethodPost, "/legacy/api/suggestions", csrf,
				map[string]any{"type": "功能建议", "content": "观察员不应能建议"})
			body = readBody(t, resp)
			if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "观察员") {
				t.Fatalf("observer suggestion status=%d body=%s", resp.StatusCode, body)
			}

			resp = profileJSONRequest(t, tc.client, http.MethodPost, "/legacy/api/feedback", csrf,
				map[string]any{"target_openid": targetRef, "reason": "观察员不应能反馈"})
			body = readBody(t, resp)
			if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "观察员") {
				t.Fatalf("observer legacy feedback status=%d body=%s", resp.StatusCode, body)
			}

			resp = tc.client.postForm("/feedback", url.Values{
				"csrf_token": {csrf},
				"kind":       {"意见反馈"},
				"reason":     {"测试"},
				"content":    {"观察员不应能提交 HTML 反馈"},
			})
			body = readBody(t, resp)
			if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "观察员") {
				t.Fatalf("observer form feedback status=%d body=%s", resp.StatusCode, body)
			}

			// 点赞/喜欢由 socialCanInteract 拦截，确认观察员仍被拒。
			resp = profileJSONRequest(t, tc.client, http.MethodPost, "/legacy/api/like", csrf,
				map[string]any{"target_openid": targetRef, "like_type": "匿名", "message": "观察员喜欢的附言内容"})
			body = readBody(t, resp)
			if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "观察员") {
				t.Fatalf("observer like status=%d body=%s", resp.StatusCode, body)
			}

			// 观察员也不能删除或举报自己卡上的留言（写入口）。
			var obsRef string
			if err := env.pool.QueryRow(env.ctx,
				`SELECT legacy_user_id FROM users WHERE id = $1`, tc.userID).Scan(&obsRef); err != nil {
				t.Fatalf("load observer legacy id: %v", err)
			}
			resp = profileJSONRequest(t, plainClient, http.MethodPost, "/legacy/api/messages", plainClient.csrfCookie(),
				map[string]any{"target_openid": obsRef, "content": "给观察员卡上的留言"})
			body = readBody(t, resp)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("plain message to observer status=%d body=%s", resp.StatusCode, body)
			}
			var msgID int64
			if err := env.pool.QueryRow(env.ctx,
				`SELECT id FROM messages WHERE author_id = $1 AND target_user_id = $2 ORDER BY id DESC LIMIT 1`,
				plain.ID, tc.userID).Scan(&msgID); err != nil {
				t.Fatalf("load message id: %v", err)
			}
			msgPath := "/legacy/api/messages/" + strconv.FormatInt(msgID, 10)
			resp = profileJSONRequest(t, tc.client, http.MethodDelete, msgPath, csrf, nil)
			body = readBody(t, resp)
			if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "观察员") {
				t.Fatalf("observer delete status=%d body=%s", resp.StatusCode, body)
			}
			resp = profileJSONRequest(t, tc.client, http.MethodPost, msgPath+"/report", csrf,
				map[string]any{"reason": "观察员不应能举报"})
			body = readBody(t, resp)
			if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "观察员") {
				t.Fatalf("observer report status=%d body=%s", resp.StatusCode, body)
			}
			var msgStatus string
			if err := env.pool.QueryRow(env.ctx,
				`SELECT status FROM messages WHERE id = $1`, msgID).Scan(&msgStatus); err != nil {
				t.Fatalf("reload message status: %v", err)
			}
			if msgStatus != "正常" {
				t.Fatalf("observer write changed message status to %q", msgStatus)
			}

			var messages, suggestions int
			if err := env.pool.QueryRow(env.ctx,
				`SELECT count(*) FROM messages WHERE author_id = $1`, tc.userID).Scan(&messages); err != nil {
				t.Fatal(err)
			}
			if err := env.pool.QueryRow(env.ctx,
				`SELECT count(*) FROM suggestions WHERE author_id = $1`, tc.userID).Scan(&suggestions); err != nil {
				t.Fatal(err)
			}
			if messages != 0 || suggestions != 0 {
				t.Fatalf("observer writes persisted: messages=%d suggestions=%d", messages, suggestions)
			}
		})
	}

	// 普通用户不受影响。
	csrf := plainClient.csrfCookie()
	resp := profileJSONRequest(t, plainClient, http.MethodPost, "/legacy/api/messages", csrf,
		map[string]any{"target_openid": targetRef, "content": "普通用户正常留言"})
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("plain message status=%d body=%s", resp.StatusCode, body)
	}
	resp = profileJSONRequest(t, plainClient, http.MethodPost, "/legacy/api/suggestions", csrf,
		map[string]any{"type": "功能建议", "content": "普通用户正常建议"})
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("plain suggestion status=%d body=%s", resp.StatusCode, body)
	}
}
