package httpserver

import (
	"github.com/7310C7310C/yixianqian/internal/adminview"
	"github.com/7310C7310C/yixianqian/internal/db"
)

// Compatibility aliases/wrappers keep historical httpserver tests compiling
// after the pure admin activity workbench helpers moved to internal/adminview.
// New code should call adminview directly.

const adminActivityStatusDraft = adminview.ActivityStatusDraft

var adminActivityStatuses = adminview.ActivityStatuses

type adminRosterReturnState = adminview.RosterReturnState

func adminActivityStatusKnown(status string) bool {
	return adminview.ActivityStatusKnown(status)
}

func normalizeAdminRosterAttendance(raw string) string {
	return adminview.NormalizeRosterAttendance(raw)
}

func adminActivityRosterHref(activityID int64, query, attendance string, page int) string {
	return adminview.RosterHref(activityID, query, attendance, page)
}

func adminActivityMemberHref(activityID int64, notice, query, attendance string, page int, userID int64) string {
	return adminview.MemberHref(activityID, notice, query, attendance, page, userID)
}

func adminActivityRosterNoticeHref(activityID int64, notice, query, attendance string, page int) string {
	return adminview.RosterNoticeHref(activityID, notice, query, attendance, page)
}

func filterAdminRoster(roster []db.AdminActivityRosterEntry, query, attendance string) []db.AdminActivityRosterEntry {
	return adminview.FilterRoster(roster, query, attendance)
}

func adminBroadcastRecipients(audience db.AdminActivityBroadcastAudience, includeSignups, includeObservers, includeSingles bool) []int64 {
	return adminview.BroadcastRecipients(audience, includeSignups, includeObservers, includeSingles)
}

func validBroadcastKey(key string) bool {
	return adminview.ValidBroadcastKey(key)
}
