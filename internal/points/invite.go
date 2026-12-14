package points

import (
	"regexp"
	"strings"
)

// Invite lifecycle. These strings are persisted; only add, never rename.
const (
	InviteStatusPending    = "pending"     // phone registered, invitee not active yet
	InviteStatusConfirmed  = "confirmed"   // active account, 7-day confirmation running
	InviteStatusFinalized  = "finalized"   // due date passed, reward credited
	InviteStatusClawedBack = "clawed_back" // banned during confirmation window
	InviteStatusRejected   = "rejected"    // self-invite / invalid at registration
)

// InviteStatusLabels maps persisted invite statuses to the labels shown on user
// and admin pages.
var InviteStatusLabels = map[string]string{
	InviteStatusPending:    "待确认",
	InviteStatusConfirmed:  "待确认",
	InviteStatusFinalized:  "已到账",
	InviteStatusClawedBack: "已收回",
	InviteStatusRejected:   "无效邀请",
}

var phoneNonDigit = regexp.MustCompile(`\D`)

// NormalizePhone ports points_invite.normalize_phone exactly: strip
// non-digits, strip +86/0086, require an 11-digit mainland mobile number.
func NormalizePhone(raw string) string {
	s := phoneNonDigit.ReplaceAllString(raw, "")
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "0086") {
		s = s[4:]
	} else if strings.HasPrefix(s, "86") && len(s) > 11 {
		s = s[2:]
	}
	if len(s) != 11 || !strings.HasPrefix(s, "1") {
		return ""
	}
	return s
}

// MaskPhone masks the middle digits of an 11-digit mainland mobile number.
// Anything else is hidden entirely so a malformed value never leaks.
func MaskPhone(phone string) string {
	if len(phone) != 11 {
		return ""
	}
	return phone[:3] + "****" + phone[7:]
}

// Last4 returns the last four digits for ledger reasons; short input is
// replaced entirely rather than partially exposed.
func Last4(phone string) string {
	if len(phone) < 4 {
		return "****"
	}
	return phone[len(phone)-4:]
}

// InviteRewardAmount returns 20 for female invitees and 15 for everyone else.
// Missing/unrecognised gender deliberately pays the lower amount: overpaying
// is much harder to reverse after the points have been spent.
func InviteRewardAmount(cfg Config, gender string) int {
	if strings.TrimSpace(gender) == "女性" {
		return cfg.InviteRewardFemale
	}
	return cfg.InviteRewardMale
}

// InviteBanned treats an explicit administrator disable as the v2 equivalent
// of the old "封禁" status. "left" is deliberately not included: it is a
// voluntary pause and withdrawing an invite reward for it would be surprising
// and hard to explain.
func InviteBanned(loginStatus, accountStatus string) bool {
	return loginStatus == "disabled" || accountStatus == "disabled"
}
