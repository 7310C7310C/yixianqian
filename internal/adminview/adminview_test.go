package adminview

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/7310C7310C/yixianqian/internal/db"
)

func TestActivityStatusesCoverDatabaseStatuses(t *testing.T) {
	for _, status := range []string{
		db.ActivityStatusOpen, db.ActivityStatusNotStarted, db.ActivityStatusFull,
		db.ActivityStatusFinished, db.ActivityStatusCancelled, ActivityStatusDraft,
	} {
		if !ActivityStatusKnown(status) {
			t.Fatalf("status %q missing from ActivityStatuses", status)
		}
	}
	if ActivityStatusKnown("历史状态") {
		t.Fatal("unknown status should not be treated as known")
	}
}

func TestRosterURLsAndReturnTo(t *testing.T) {
	if got, want := RosterHref(5, "张三", "checked", 2),
		"/admin/activities/5?attendance=checked&page=2&q=%E5%BC%A0%E4%B8%89#roster"; got != want {
		t.Fatalf("roster href = %q, want %q", got, want)
	}
	if got := RosterHref(5, "", "", 1); got != "/admin/activities/5#roster" {
		t.Fatalf("clear href = %q", got)
	}
	member := MemberHref(5, "签到状态已更新。", "张三", "unchecked", 2, 7)
	for _, want := range []string{"#member-7", "page=2", "attendance=unchecked", "q=%E5%BC%A0%E4%B8%89", "updated=7"} {
		if !strings.Contains(member, want) {
			t.Fatalf("member href = %q, missing %q", member, want)
		}
	}
	noticeHref := RosterNoticeHref(5, "已清除筛选。", "张三", "", 1)
	if !strings.HasSuffix(noticeHref, "#roster") || strings.Contains(noticeHref, "member-") ||
		!strings.Contains(noticeHref, "q=%E5%BC%A0%E4%B8%89") || strings.Contains(noticeHref, "attendance=") {
		t.Fatalf("notice href = %q", noticeHref)
	}
	if got := NormalizeRosterAttendance("all"); got != "" {
		t.Fatalf("normalize(all) = %q", got)
	}
	if got := NormalizeRosterAttendance("bogus"); got != "" {
		t.Fatalf("normalize(bogus) = %q", got)
	}
	if got, want := ActivityURL(5, "活动已保存。"), "/admin/activities/5?notice=%E6%B4%BB%E5%8A%A8%E5%B7%B2%E4%BF%9D%E5%AD%98%E3%80%82"; got != want {
		t.Fatalf("activity url = %q, want %q", got, want)
	}
	if got, want := BroadcastHref(5, "已发送。"), "/admin/activities/5?broadcast=sent&notice=%E5%B7%B2%E5%8F%91%E9%80%81%E3%80%82#broadcast"; got != want {
		t.Fatalf("broadcast href = %q, want %q", got, want)
	}
	for raw, want := range map[string]int{"": 1, "0": 1, "-2": 1, "bogus": 1, "3": 3, " 4 ": 4} {
		if got := ParseRosterPage(raw); got != want {
			t.Fatalf("ParseRosterPage(%q) = %d, want %d", raw, got, want)
		}
	}
	state, ok := ParseRosterReturnTo("/admin/activities/5?q=%E5%BC%A0%E4%B8%89&attendance=late&page=2#roster", 5)
	if !ok || state.Query != "张三" || state.Attendance != "late" || state.Page != 2 {
		t.Fatalf("ParseRosterReturnTo valid = %+v, %v", state, ok)
	}
	for _, raw := range []string{"", "/admin/activities/6?q=x", "https://evil.example/admin/activities/5", "/other"} {
		if _, ok := ParseRosterReturnTo(raw, 5); ok {
			t.Fatalf("ParseRosterReturnTo(%q) accepted", raw)
		}
	}
}

func TestFilterRoster(t *testing.T) {
	roster := []db.AdminActivityRosterEntry{
		{UserID: 1, Name: "张三", Nickname: "小张", LegacyUserID: "U-0001", PhoneMasked: "138****1111", Attendance: db.AttendanceOnTime},
		{UserID: 2, Name: "李四", LegacyUserID: "U-0002", PhoneMasked: "139****2222", Attendance: db.AttendanceLate},
		{UserID: 3, Name: "王五", LegacyUserID: "U-0003", PhoneMasked: "137****3333", Attendance: db.AttendanceAbsent},
		{UserID: 4, Name: "赵六", LegacyUserID: "U-0004", PhoneMasked: "136****4444"},
	}
	cases := []struct {
		name       string
		query      string
		attendance string
		wantIDs    []int64
	}{
		{"all", "", "", []int64{1, 2, 3, 4}},
		{"name", "张", "", []int64{1}},
		{"legacy id", "u-0004", "", []int64{4}},
		{"checked", "", "checked", []int64{1, 2}},
		{"unchecked", "", "unchecked", []int64{4}},
		{"late", "", "late", []int64{2}},
		{"absent", "", "absent", []int64{3}},
		{"query and filter", "张", "checked", []int64{1}},
		{"no match", "不存在", "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := FilterRoster(roster, tc.query, tc.attendance)
			if len(got) != len(tc.wantIDs) {
				t.Fatalf("filter(%q, %q) len = %d, want %d", tc.query, tc.attendance, len(got), len(tc.wantIDs))
			}
			for i, want := range tc.wantIDs {
				if got[i].UserID != want {
					t.Fatalf("filter(%q, %q)[%d] = %d, want %d", tc.query, tc.attendance, i, got[i].UserID, want)
				}
			}
		})
	}
}

func TestBroadcastRecipientsAndKey(t *testing.T) {
	audience := db.AdminActivityBroadcastAudience{
		SignupUserIDs:   []int64{1, 2, 3},
		ObserverUserIDs: []int64{3, 4},
		SingleUserIDs:   []int64{2, 5, 1},
	}
	got := BroadcastRecipients(audience, true, true, true)
	want := []int64{1, 2, 3, 4, 5}
	if len(got) != len(want) {
		t.Fatalf("union = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("union = %v, want %v", got, want)
		}
	}
	if got := BroadcastRecipients(audience, false, false, true); len(got) != 3 || got[0] != 2 || got[1] != 5 || got[2] != 1 {
		t.Fatalf("singles only = %v", got)
	}
	if got := BroadcastRecipients(audience, false, false, false); len(got) != 0 {
		t.Fatalf("empty selection = %v", got)
	}
	for _, key := range []string{"123e4567-e89b-42d3-a456-426614174000", "ABCDEF01-2345-4678-9ABC-DEF012345678"} {
		if !ValidBroadcastKey(key) {
			t.Fatalf("ValidBroadcastKey(%q) = false", key)
		}
	}
	for _, key := range []string{"", "123e4567e89b42d3a456426614174000", "123g4567-e89b-42d3-a456-426614174000"} {
		if ValidBroadcastKey(key) {
			t.Fatalf("ValidBroadcastKey(%q) = true", key)
		}
	}
}

func TestBroadcastPreviewToken(t *testing.T) {
	secret := strings.Repeat("s", 32)
	now := time.Unix(1_800_000_000, 0)
	claims := BroadcastPreviewClaims{
		Version:          BroadcastPreviewVersion,
		ActivityID:       5,
		Key:              "123e4567-e89b-42d3-a456-426614174000",
		IncludeSignups:   true,
		IncludeObservers: false,
		IncludeSingles:   true,
		Count:            2,
		Fingerprint:      BroadcastFingerprint([]int64{7, 9}),
		IssuedAt:         now.Unix(),
	}
	token, err := SignBroadcastPreview(secret, claims)
	if err != nil {
		t.Fatalf("sign preview: %v", err)
	}
	const wantToken = "eyJ2IjoxLCJhIjo1LCJrIjoiMTIzZTQ1NjctZTg5Yi00MmQzLWE0NTYtNDI2NjE0MTc0MDAwIiwicyI6dHJ1ZSwibyI6ZmFsc2UsImciOnRydWUsImMiOjIsImYiOiIwZGU5MzViYzllMjFmOGI2Mjk5NTNjNDU4OTMxNGJlZWRlYTcxNTVhMzI1Mjc4YTE2YmQ2YTI0MmNlNWViYjFkIiwidCI6MTgwMDAwMDAwMH0.wUfvsDXgjtjUI75STIwOiUG9CktZaQB3pzTqBjsU9xk"
	if token != wantToken {
		t.Fatalf("signed token = %q, want %q", token, wantToken)
	}
	got, err := VerifyBroadcastPreview(secret, token, now)
	if err != nil {
		t.Fatalf("verify preview: %v", err)
	}
	if got != claims {
		t.Fatalf("verified claims = %+v, want %+v", got, claims)
	}
	if _, err := VerifyBroadcastPreview(strings.Repeat("t", 32), token, now); !errors.Is(err, ErrBroadcastPreviewInvalid) {
		t.Fatalf("wrong secret error = %v", err)
	}
	if _, err := VerifyBroadcastPreview(secret, "A"+token, now); !errors.Is(err, ErrBroadcastPreviewInvalid) {
		t.Fatalf("tampered token error = %v", err)
	}
	expired := claims
	expired.IssuedAt = now.Add(-BroadcastPreviewTTL - time.Minute).Unix()
	expiredToken, err := SignBroadcastPreview(secret, expired)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBroadcastPreview(secret, expiredToken, now); !errors.Is(err, ErrBroadcastPreviewInvalid) {
		t.Fatalf("expired token error = %v", err)
	}
	if BroadcastFingerprint([]int64{7, 9}) == BroadcastFingerprint([]int64{7, 10}) {
		t.Fatal("fingerprint did not change with the recipient set")
	}
	if got, want := BroadcastFingerprint([]int64{7, 9}), "0de935bc9e21f8b629953c4589314beedea7155a325278a16bd6a242ce5ebb1d"; got != want {
		t.Fatalf("fingerprint = %q, want %q", got, want)
	}
}

func TestParseAdminActivityTime(t *testing.T) {
	if got, err := ParseAdminActivityTime("  "); err != nil || got != nil {
		t.Fatalf("empty parse = %v, %v", got, err)
	}
	got, err := ParseAdminActivityTime("2026-12-15T09:30")
	if err != nil || got == nil {
		t.Fatalf("valid parse = %v, %v", got, err)
	}
	want := time.Date(2026, 12, 15, 9, 30, 0, 0, time.Local)
	if !got.Equal(want) {
		t.Fatalf("parsed time = %v, want %v", *got, want)
	}
	if _, err := ParseAdminActivityTime("2026/12/15 09:30"); err == nil {
		t.Fatal("invalid time accepted")
	}
}
