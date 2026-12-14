package httpserver

import (
	"net/http"
	"time"

	"github.com/7310C7310C/yixianqian/internal/auth"
)

// pointsRedeemLimiter mirrors the v1 H5 limit: 20 redemption attempts/minute.
var pointsRedeemLimiter = auth.NewLimiter(20, time.Minute)

// settlePointsForViewer credits due invite rewards before rendering balances.
// A future cron/worker should also call db.SettleDueInvites globally so users
// who never open the points pages still settle on time.
func (a *App) settlePointsForViewer(r *http.Request, userID int64) {
	if _, _, err := a.db.SettleDueInvitesForInviter(r.Context(), userID, 200); err != nil {
		a.logger(r).Warn("settle viewer invites failed", "error", err, "user_id", userID)
	}
}
