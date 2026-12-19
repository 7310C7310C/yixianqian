package db

import (
	"context"
	"errors"
	"testing"
	"time"
)

func createDueConfirmedInvite(t *testing.T, d *DB, ctx context.Context,
	inviterID, inviteeID int64, gender string) int64 {
	t.Helper()
	phone := pointsInvitePhone(t, d, ctx, inviteeID)
	id, status, err := d.RecordInviteFromForm(ctx, inviteeID, phone, gender, inviterID, "form")
	if err != nil || id == 0 || status != InviteStatusPending {
		t.Fatalf("record invite: id=%d status=%q err=%v", id, status, err)
	}
	startedID, startedStatus, err := d.StartInviteConfirmWindowForUser(ctx, inviteeID)
	if err != nil || startedID != id || startedStatus != InviteStatusConfirmed {
		t.Fatalf("start window: id=%d status=%q err=%v", startedID, startedStatus, err)
	}
	if _, err := d.pool.Exec(ctx,
		`UPDATE invites SET confirm_due_at = now() - interval '1 minute' WHERE id = $1`, id); err != nil {
		t.Fatalf("make invite due: %v", err)
	}
	return id
}

func inviteStatusByID(t *testing.T, d *DB, ctx context.Context, id int64) string {
	t.Helper()
	var status string
	if err := d.pool.QueryRow(ctx, `SELECT status FROM invites WHERE id = $1`, id).Scan(&status); err != nil {
		t.Fatalf("load invite %d status: %v", id, err)
	}
	return status
}

// TestIntegrationSettleDueInvitesCursorAndError covers the bad-row regression:
// a confirmed invite whose settlement fails (reward 0 -> ErrPointsInvalidDelta)
// must not block later invites, pagination must keep advancing by id cursor,
// counts must survive the returned error, and the inviter-scoped variant must
// not touch other inviters.
func TestIntegrationSettleDueInvitesCursorAndError(t *testing.T) {
	d, ctx := openSocialTestDB(t)
	if _, err := d.pool.Exec(ctx, `
		INSERT INTO app_config (key, value, updated_at)
		VALUES ('invite_reward_female', '0', now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`); err != nil {
		t.Fatalf("override invite reward: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = d.pool.Exec(cleanupCtx, `DELETE FROM app_config WHERE key = 'invite_reward_female'`)
	})

	inviterA := createSocialFixtureUser(t, d, ctx, socialFixtureOpts{Gender: GenderMale})
	inviterB := createSocialFixtureUser(t, d, ctx, socialFixtureOpts{Gender: GenderMale})
	badInvitee := createSocialFixtureUser(t, d, ctx, socialFixtureOpts{Gender: GenderFemale})
	good1 := createSocialFixtureUser(t, d, ctx, socialFixtureOpts{Gender: GenderMale})
	good2 := createSocialFixtureUser(t, d, ctx, socialFixtureOpts{Gender: GenderMale})
	bInvitee := createSocialFixtureUser(t, d, ctx, socialFixtureOpts{Gender: GenderMale})

	badID := createDueConfirmedInvite(t, d, ctx, inviterA, badInvitee, GenderFemale)
	good1ID := createDueConfirmedInvite(t, d, ctx, inviterA, good1, GenderMale)
	good2ID := createDueConfirmedInvite(t, d, ctx, inviterA, good2, GenderMale)
	// bID 必须在 badID 之后，且属于另一个 inviter，用来验证 inviter 过滤。
	bID := createDueConfirmedInvite(t, d, ctx, inviterB, bInvitee, GenderMale)

	finalized, clawedBack, err := d.SettleDueInvitesForInviter(ctx, inviterA, 1)
	if finalized != 2 || clawedBack != 0 {
		t.Fatalf("inviter settle counts finalized=%d clawed=%d err=%v, want 2/0", finalized, clawedBack, err)
	}
	if err == nil || !errors.Is(err, ErrPointsInvalidDelta) {
		t.Fatalf("inviter settle err = %v, want firstErr ErrPointsInvalidDelta", err)
	}
	if got := inviteStatusByID(t, d, ctx, badID); got != InviteStatusConfirmed {
		t.Fatalf("bad invite status = %q, want confirmed (left for repair)", got)
	}
	if got := inviteStatusByID(t, d, ctx, good1ID); got != InviteStatusFinalized {
		t.Fatalf("good1 status = %q, want finalized", got)
	}
	if got := inviteStatusByID(t, d, ctx, good2ID); got != InviteStatusFinalized {
		t.Fatalf("good2 status = %q, want finalized", got)
	}
	if got := inviteStatusByID(t, d, ctx, bID); got != InviteStatusConfirmed {
		t.Fatalf("other inviter invite status = %q, want untouched confirmed", got)
	}
	cfg, err := d.GetPointsConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantA := 2 * InviteRewardAmount(cfg, GenderMale)
	if balance, err := d.PointsBalance(ctx, inviterA); err != nil || balance != wantA {
		t.Fatalf("inviterA balance = %d err=%v, want %d", balance, err, wantA)
	}

	// 再次调用仍能推进到结束并返回错误，不会卡在第 0 页坏行上死循环。
	finalized, clawedBack, err = d.SettleDueInvitesForInviter(ctx, inviterA, 1)
	if finalized != 0 || clawedBack != 0 || err == nil || !errors.Is(err, ErrPointsInvalidDelta) {
		t.Fatalf("second inviter settle = %d/%d err=%v, want 0/0 + ErrPointsInvalidDelta",
			finalized, clawedBack, err)
	}

	// 全局入口同样跨过坏行继续结算后续邀请，并保留已结算计数。
	finalized, _, err = d.SettleDueInvites(ctx, 1)
	if err == nil || !errors.Is(err, ErrPointsInvalidDelta) {
		t.Fatalf("global settle err = %v, want ErrPointsInvalidDelta", err)
	}
	if finalized < 1 {
		t.Fatalf("global settle finalized = %d, want >= 1", finalized)
	}
	if got := inviteStatusByID(t, d, ctx, bID); got != InviteStatusFinalized {
		t.Fatalf("other inviter invite after global settle = %q, want finalized", got)
	}
	wantB := InviteRewardAmount(cfg, GenderMale)
	if balance, err := d.PointsBalance(ctx, inviterB); err != nil || balance != wantB {
		t.Fatalf("inviterB balance = %d err=%v, want %d", balance, err, wantB)
	}
}
