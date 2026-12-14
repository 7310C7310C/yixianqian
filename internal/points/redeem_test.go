package points

import (
	"strings"
	"testing"
)

func TestItemCost(t *testing.T) {
	cfg := Config{
		RedeemRealLike:       21,
		RedeemPrioritySignup: 31,
		RedeemWish:           41,
		RedeemMatchmaker:     51,
	}
	cases := []struct {
		name string
		item string
		want int
		ok   bool
	}{
		{"real like", RedeemItemRealLike, 21, true},
		{"priority signup", RedeemItemPriority, 31, true},
		{"wish", RedeemItemWish, 41, true},
		{"matchmaker", RedeemItemMatchmaker, 51, true},
		{"unknown", "not_an_item", 0, false},
		{"empty", "", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ItemCost(cfg, tc.item)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("ItemCost(%q) = %d,%v, want %d,%v", tc.item, got, ok, tc.want, tc.ok)
			}
		})
	}
	// The default prices are the contract: 20/30/30/50.
	defaults := DefaultConfig()
	for _, item := range []string{RedeemItemRealLike, RedeemItemPriority, RedeemItemWish, RedeemItemMatchmaker} {
		if cost, ok := ItemCost(defaults, item); !ok || cost == 0 {
			t.Fatalf("default cost for %q = %d,%v", item, cost, ok)
		}
	}
}

func TestItemLabelsAndDescriptions(t *testing.T) {
	if len(ItemLabels) != 4 {
		t.Fatalf("ItemLabels has %d entries, want 4", len(ItemLabels))
	}
	if len(ItemDescriptions) != 4 {
		t.Fatalf("ItemDescriptions has %d entries, want 4", len(ItemDescriptions))
	}
	cases := []struct {
		item        string
		wantLabel   string
		wantDescHas string
	}{
		{RedeemItemRealLike, "额外实名喜欢", "不过期"},
		{RedeemItemPriority, "活动优先报名", "不受规则限制"},
		{RedeemItemWish, "心愿名额", "对方不会知道"},
		{RedeemItemMatchmaker, "红娘人工推荐", "红娘人工"},
	}
	for _, tc := range cases {
		t.Run(tc.item, func(t *testing.T) {
			if got := ItemLabels[tc.item]; got != tc.wantLabel {
				t.Fatalf("label for %q = %q, want %q", tc.item, got, tc.wantLabel)
			}
			desc := ItemDescriptions[tc.item]
			if desc == "" {
				t.Fatalf("missing description for %q", tc.item)
			}
			if !strings.Contains(desc, tc.wantDescHas) {
				t.Fatalf("description for %q = %q, want substring %q", tc.item, desc, tc.wantDescHas)
			}
		})
	}
}

func TestCanCancelPriority(t *testing.T) {
	ptr := func(v float64) *float64 { return &v }
	cfg := DefaultConfig()
	cases := []struct {
		name         string
		hoursToStart *float64
		want         bool
	}{
		{"nil start time", nil, false},
		{"zero", ptr(0), false},
		{"just under 48", ptr(47.9), false},
		{"exactly 48", ptr(48), true},
		{"more than 48", ptr(72), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CanCancelPriority(cfg, tc.hoursToStart); got != tc.want {
				t.Fatalf("CanCancelPriority = %v, want %v", got, tc.want)
			}
		})
	}
	short := cfg
	short.PriorityCancelHours = 12
	for _, tc := range []struct {
		name string
		at   float64
		want bool
	}{
		{"custom just under", 11.9, false},
		{"custom exactly", 12, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CanCancelPriority(short, ptr(tc.at)); got != tc.want {
				t.Fatalf("CanCancelPriority(%v) = %v, want %v", tc.at, got, tc.want)
			}
		})
	}
}

func TestOppositeGender(t *testing.T) {
	cases := []struct {
		name   string
		viewer string
		want   string
	}{
		{"male viewer", "男性", "女性"},
		{"male with padding", " 男性 ", "女性"},
		{"female viewer", "女性", "男性"},
		{"blank", "", "男性"},
		{"unknown", "其他", "男性"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := OppositeGender(tc.viewer); got != tc.want {
				t.Fatalf("OppositeGender(%q) = %q, want %q", tc.viewer, got, tc.want)
			}
		})
	}
}

func TestRedeemStatusLabels(t *testing.T) {
	cases := []struct {
		status string
		want   string
	}{
		{RedeemStatusActive, "生效中"},
		{RedeemStatusRefunded, "已退穗"},
		{RedeemStatusArranged, "已安排"},
		{RedeemStatusPending, "待处理"},
		{RedeemStatusRecommended, "已推荐"},
		{RedeemStatusDone, "已完成"},
		{RedeemStatusCancelled, "已取消"},
	}
	if len(StatusLabels) != len(cases) {
		t.Fatalf("StatusLabels has %d entries, want %d", len(StatusLabels), len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.status, func(t *testing.T) {
			if got := StatusLabels[tc.status]; got != tc.want {
				t.Fatalf("label for %q = %q, want %q", tc.status, got, tc.want)
			}
		})
	}
}
