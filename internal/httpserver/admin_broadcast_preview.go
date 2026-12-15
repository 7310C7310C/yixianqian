package httpserver

import (
	"time"

	"github.com/7310C7310C/yixianqian/internal/adminview"
)

// Compatibility aliases/wrappers for the broadcast preview token helpers moved
// to internal/adminview. New code should call adminview directly.

const (
	adminBroadcastPreviewVersion = adminview.BroadcastPreviewVersion
	adminBroadcastPreviewTTL     = adminview.BroadcastPreviewTTL
)

type adminBroadcastPreviewClaims = adminview.BroadcastPreviewClaims

func signAdminBroadcastPreview(secret string, claims adminBroadcastPreviewClaims) (string, error) {
	return adminview.SignBroadcastPreview(secret, claims)
}

func verifyAdminBroadcastPreview(secret, token string, now time.Time) (adminBroadcastPreviewClaims, error) {
	return adminview.VerifyBroadcastPreview(secret, token, now)
}

func adminBroadcastFingerprint(recipients []int64) string {
	return adminview.BroadcastFingerprint(recipients)
}
