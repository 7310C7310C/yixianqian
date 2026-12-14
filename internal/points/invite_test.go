package points

import "testing"

func TestNormalizePhone(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"plain", "13800001234", "13800001234"},
		{"spaces", "138 0000 1234", "13800001234"},
		{"plus86", "+86 138-0000-1234", "13800001234"},
		{"plus86 compact", "+8613800001234", "13800001234"},
		{"0086 prefix", "008613800001234", "13800001234"},
		{"0086 spaced", "0086 138 0000 1234", "13800001234"},
		{"86 prefix", "8613800001234", "13800001234"},
		{"too short", "1380000123", ""},
		{"wrong leading digit", "23800001234", ""},
		{"empty", "", ""},
		{"landline", "010-12345678", ""},
		{"only 0086", "0086", ""},
		{"86 without long tail", "8612345678", ""},
		{"too long", "138000012345", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizePhone(tc.raw); got != tc.want {
				t.Fatalf("NormalizePhone(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestMaskPhone(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"valid", "13800001234", "138****1234"},
		{"short", "1380000123", ""},
		{"empty", "", ""},
		{"with formatting", "138-0000-1234", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MaskPhone(tc.raw); got != tc.want {
				t.Fatalf("MaskPhone(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestLast4(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"valid", "13800001234", "1234"},
		{"exactly four", "1234", "1234"},
		{"short", "123", "****"},
		{"empty", "", "****"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Last4(tc.raw); got != tc.want {
				t.Fatalf("Last4(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestInviteRewardAmount(t *testing.T) {
	cfg := Config{InviteRewardFemale: 88, InviteRewardMale: 66}
	cases := []struct {
		name   string
		gender string
		want   int
	}{
		{"female", "女性", 88},
		{"female with padding", " 女性 ", 88},
		{"male", "男性", 66},
		{"blank", "", 66},
		{"unknown", "其他", 66},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := InviteRewardAmount(cfg, tc.gender); got != tc.want {
				t.Fatalf("InviteRewardAmount(%q) = %d, want %d", tc.gender, got, tc.want)
			}
		})
	}
	if got := InviteRewardAmount(DefaultConfig(), "女性"); got != 20 {
		t.Fatalf("default female reward = %d, want 20", got)
	}
	if got := InviteRewardAmount(DefaultConfig(), "男性"); got != 15 {
		t.Fatalf("default male reward = %d, want 15", got)
	}
}

func TestInviteBanned(t *testing.T) {
	cases := []struct {
		name          string
		loginStatus   string
		accountStatus string
		want          bool
	}{
		{"login disabled", "disabled", "active", true},
		{"account disabled", "active", "disabled", true},
		{"both disabled", "disabled", "disabled", true},
		{"both active", "active", "active", false},
		{"voluntary leave", "left", "active", false},
		{"empty", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := InviteBanned(tc.loginStatus, tc.accountStatus); got != tc.want {
				t.Fatalf("InviteBanned(%q,%q) = %v, want %v",
					tc.loginStatus, tc.accountStatus, got, tc.want)
			}
		})
	}
}

func TestInviteStatusLabels(t *testing.T) {
	cases := []struct {
		status string
		want   string
	}{
		{InviteStatusPending, "待确认"},
		{InviteStatusConfirmed, "待确认"},
		{InviteStatusFinalized, "已到账"},
		{InviteStatusClawedBack, "已收回"},
		{InviteStatusRejected, "无效邀请"},
	}
	if len(InviteStatusLabels) != len(cases) {
		t.Fatalf("InviteStatusLabels has %d entries, want %d", len(InviteStatusLabels), len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.status, func(t *testing.T) {
			if got := InviteStatusLabels[tc.status]; got != tc.want {
				t.Fatalf("label for %q = %q, want %q", tc.status, got, tc.want)
			}
		})
	}
}
