package adminview

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// ActivityURL builds the workbench detail URL with an optional notice query.
func ActivityURL(activityID int64, notice string) string {
	return fmt.Sprintf("/admin/activities/%d?notice=%s", activityID, url.QueryEscape(notice))
}

// NormalizeRosterAttendance accepts only the filter values the roster
// supports; anything else is treated as "all".
func NormalizeRosterAttendance(raw string) string {
	switch strings.TrimSpace(raw) {
	case "checked", "unchecked", "late", "absent":
		return strings.TrimSpace(raw)
	default:
		return ""
	}
}

// RosterHref keeps the roster filter and page in the URL so the browser can
// return to the list (and the #roster anchor) after a redirect.
func RosterHref(activityID int64, query, attendance string, page int) string {
	values := url.Values{}
	if query != "" {
		values.Set("q", query)
	}
	if attendance = NormalizeRosterAttendance(attendance); attendance != "" {
		values.Set("attendance", attendance)
	}
	if page > 1 {
		values.Set("page", strconv.Itoa(page))
	}
	target := fmt.Sprintf("/admin/activities/%d", activityID)
	if encoded := values.Encode(); encoded != "" {
		target += "?" + encoded
	}
	return target + "#roster"
}

// MemberHref redirects to the exact roster row while preserving the search,
// attendance filter and page the admin was looking at.
func MemberHref(activityID int64, notice, query, attendance string, page int, userID int64) string {
	values := url.Values{}
	values.Set("notice", notice)
	values.Set("roster", "attendance")
	if query != "" {
		values.Set("q", query)
	}
	if attendance = NormalizeRosterAttendance(attendance); attendance != "" {
		values.Set("attendance", attendance)
	}
	if page > 1 {
		values.Set("page", strconv.Itoa(page))
	}
	if userID > 0 {
		values.Set("updated", strconv.FormatInt(userID, 10))
	}
	target := fmt.Sprintf("/admin/activities/%d?%s", activityID, values.Encode())
	if userID > 0 {
		target += fmt.Sprintf("#member-%d", userID)
	}
	return target
}

// RosterNoticeHref puts the notice next to the roster when the updated member
// no longer matches the active filter.
func RosterNoticeHref(activityID int64, notice, query, attendance string, page int) string {
	values := url.Values{}
	values.Set("notice", notice)
	values.Set("roster", "attendance")
	if query != "" {
		values.Set("q", query)
	}
	if attendance = NormalizeRosterAttendance(attendance); attendance != "" {
		values.Set("attendance", attendance)
	}
	if page > 1 {
		values.Set("page", strconv.Itoa(page))
	}
	return fmt.Sprintf("/admin/activities/%d?%s#roster", activityID, values.Encode())
}

// BroadcastHref pins the send result to the broadcast card.
func BroadcastHref(activityID int64, notice string) string {
	values := url.Values{}
	values.Set("notice", notice)
	values.Set("broadcast", "sent")
	return fmt.Sprintf("/admin/activities/%d?%s#broadcast", activityID, values.Encode())
}

// ParseRosterPage parses a 1-based roster page; invalid values fall back to 1.
func ParseRosterPage(raw string) int {
	page, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || page < 1 {
		return 1
	}
	return page
}
