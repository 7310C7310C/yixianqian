package httpserver

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/7310C7310C/yixianqian/internal/db"
)

// TestIntegrationAdminPointsInvitesGETIsReadOnly 可证伪断言：打开管理台“邀请”
// 标签不会触发 SettleDueInvites 写库（到期邀请保持不变、不生成奖励流水），
// 结算仍由 cmd/server 的启动补跑/整点任务或显式 DB 调用完成。
func TestIntegrationAdminPointsInvitesGETIsReadOnly(t *testing.T) {
	env := setupProfileHTTPEnv(t)
	adminUser, adminClient := env.createUser(t, "U-ADMPTS-RO", "只读邀请管理员", "active", "user")
	inviter, _ := env.createUser(t, "U-ADMPTS-INV", "邀请人只读测试", "active", "user")
	invitee, _ := env.createUser(t, "U-ADMPTS-INE", "被邀请人只读测试", "active", "user")
	cleanupHTTPUsers(t, env, adminUser.ID, inviter.ID, invitee.ID)
	if changed, err := env.database.AssignAdminRole(env.ctx, adminUser.ID, "points_manager", true); err != nil || !changed {
		t.Fatalf("assign points_manager: changed=%v err=%v", changed, err)
	}
	inviteID := int64(0)
	t.Cleanup(func() {
		ctx := context.Background()
		if inviteID > 0 {
			_, _ = env.pool.Exec(ctx, `DELETE FROM invites WHERE id = $1`, inviteID)
		}
		_, _ = env.pool.Exec(ctx, `DELETE FROM points_ledger WHERE user_id = ANY($1)`,
			[]int64{inviter.ID, invitee.ID, adminUser.ID})
	})

	if err := env.pool.QueryRow(env.ctx,
		`INSERT INTO invites (inviter_id, invitee_phone, invitee_id, status, gender, source,
		                      confirm_due_at, confirmed_at)
		 VALUES ($1, $2, $3, $4, '女性', 'form', now() - interval '1 minute', now() - interval '8 days')
		 RETURNING id`,
		inviter.ID, randomHTTPPhone(t), invitee.ID, db.InviteStatusConfirmed).Scan(&inviteID); err != nil {
		t.Fatalf("insert due invite: %v", err)
	}

	resp := adminClient.get("/admin/points?tab=invites")
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("invites tab status=%d body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "待确认（已绑定）") && !strings.Contains(body, "邀请") {
		t.Fatalf("invites tab did not render: %s", body)
	}

	var status string
	var reward *int64
	if err := env.pool.QueryRow(env.ctx,
		`SELECT status, reward_ledger_id FROM invites WHERE id = $1`, inviteID).
		Scan(&status, &reward); err != nil {
		t.Fatal(err)
	}
	if status != db.InviteStatusConfirmed || reward != nil {
		t.Fatalf("GET mutated due invite: status=%q reward=%v", status, reward)
	}
	var ledgerRows int
	if err := env.pool.QueryRow(env.ctx,
		`SELECT count(*) FROM points_ledger WHERE user_id = $1 AND kind = $2`,
		inviter.ID, db.PointsKindInvite).Scan(&ledgerRows); err != nil {
		t.Fatal(err)
	}
	if ledgerRows != 0 {
		t.Fatalf("GET created %d invite ledger rows, want 0", ledgerRows)
	}

	// 显式调用 DB 结算方法（启动补跑/整点任务路径）仍能正常发放。
	finalized, _, err := env.database.SettleDueInvites(env.ctx, 100)
	if err != nil || finalized == 0 {
		t.Fatalf("SettleDueInvites finalized=%d err=%v", finalized, err)
	}
	if err := env.pool.QueryRow(env.ctx,
		`SELECT status, reward_ledger_id FROM invites WHERE id = $1`, inviteID).
		Scan(&status, &reward); err != nil {
		t.Fatal(err)
	}
	if status != db.InviteStatusFinalized || reward == nil {
		t.Fatalf("settled invite = %q reward=%v", status, reward)
	}
	if err := env.pool.QueryRow(env.ctx,
		`SELECT count(*) FROM points_ledger WHERE user_id = $1 AND kind = $2`,
		inviter.ID, db.PointsKindInvite).Scan(&ledgerRows); err != nil {
		t.Fatal(err)
	}
	if ledgerRows != 1 {
		t.Fatalf("invite ledger rows after settle = %d, want 1", ledgerRows)
	}
}
