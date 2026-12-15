package adminview

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/7310C7310C/yixianqian/internal/db"
)

// FilterRoster applies the server-side roster search and attendance filter.
// Query matching is case-insensitive across name, nickname, legacy id and the
// already-masked phone number.
func FilterRoster(roster []db.AdminActivityRosterEntry, query, attendance string) []db.AdminActivityRosterEntry {
	query = strings.ToLower(strings.TrimSpace(query))
	attendance = strings.TrimSpace(attendance)
	if query == "" && (attendance == "" || attendance == "all") {
		return roster
	}
	out := make([]db.AdminActivityRosterEntry, 0, len(roster))
	for _, entry := range roster {
		switch attendance {
		case "", "all":
		case "checked":
			if !entry.Attendance.CheckedIn() {
				continue
			}
		case "unchecked":
			if entry.Attendance != "" {
				continue
			}
		case "late":
			if entry.Attendance != db.AttendanceLate {
				continue
			}
		case "absent":
			if entry.Attendance != db.AttendanceAbsent {
				continue
			}
		}
		if query != "" {
			haystack := strings.ToLower(strings.Join([]string{
				entry.Name, entry.Nickname, entry.LegacyUserID, entry.PhoneMasked,
			}, "\n"))
			if !strings.Contains(haystack, query) {
				continue
			}
		}
		out = append(out, entry)
	}
	return out
}

// RosterReturnState is the filter context a roster action must preserve across
// its POST/redirect/get cycle.
type RosterReturnState struct {
	Query      string
	Attendance string
	Page       int
}

// ParseRosterReturnTo parses the hidden return_to field, accepting only paths
// that target the same activity's workbench URL.
func ParseRosterReturnTo(raw string, activityID int64) (RosterReturnState, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return RosterReturnState{}, false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" ||
		parsed.Path != fmt.Sprintf("/admin/activities/%d", activityID) {
		return RosterReturnState{}, false
	}
	values := parsed.Query()
	return RosterReturnState{
		Query:      strings.TrimSpace(values.Get("q")),
		Attendance: NormalizeRosterAttendance(values.Get("attendance")),
		Page:       ParseRosterPage(values.Get("page")),
	}, true
}
