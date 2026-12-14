package points

import "strings"

// Redemption items. Persisted values from v1; only add, never rename.
const (
	RedeemItemRealLike   = "real_like"
	RedeemItemPriority   = "priority_signup"
	RedeemItemWish       = "wish"
	RedeemItemMatchmaker = "matchmaker"
)

// ItemLabels maps persisted redemption items to their user-facing names.
var ItemLabels = map[string]string{
	RedeemItemRealLike:   "额外实名喜欢",
	RedeemItemPriority:   "活动优先报名",
	RedeemItemWish:       "心愿名额",
	RedeemItemMatchmaker: "红娘人工推荐",
}

// Redemption statuses. Persisted values from v1; only add, never rename.
const (
	RedeemStatusActive      = "active"
	RedeemStatusRefunded    = "refunded"
	RedeemStatusArranged    = "arranged"
	RedeemStatusPending     = "pending"
	RedeemStatusRecommended = "recommended"
	RedeemStatusDone        = "done"
	RedeemStatusCancelled   = "cancelled"
)

// StatusLabels maps persisted redemption statuses to their user-facing names.
var StatusLabels = map[string]string{
	RedeemStatusActive:      "生效中",
	RedeemStatusRefunded:    "已退穗",
	RedeemStatusArranged:    "已安排",
	RedeemStatusPending:     "待处理",
	RedeemStatusRecommended: "已推荐",
	RedeemStatusDone:        "已完成",
	RedeemStatusCancelled:   "已取消",
}

// ItemDescriptions explains each redemption item on the points page.
var ItemDescriptions = map[string]string{
	RedeemItemRealLike:   "免费实名喜欢用完后，多一次实名喜欢的机会，不过期。",
	RedeemItemPriority:   "如果活动需要优化男女比例、满员等，你可直接报名，不受规则限制。",
	RedeemItemWish:       "报名成功后，你可以指定一位想认识的人，组织方去邀请TA参加活动，并安排同桌。对方不会知道是你想认识TA。",
	RedeemItemMatchmaker: "填写你的择偶条件，红娘人工帮你物色并牵线。",
}

// ItemCost maps a redemption item to its configured price. The bool is false
// for an unknown item; callers add their own layer's error type.
func ItemCost(cfg Config, item string) (int, bool) {
	switch item {
	case RedeemItemRealLike:
		return cfg.RedeemRealLike, true
	case RedeemItemPriority:
		return cfg.RedeemPrioritySignup, true
	case RedeemItemWish:
		return cfg.RedeemWish, true
	case RedeemItemMatchmaker:
		return cfg.RedeemMatchmaker, true
	default:
		return 0, false
	}
}

// CanCancelPriority ports points_redeem.can_cancel_priority: a user cancelling
// at least PriorityCancelHours before the activity start gets a refund.
func CanCancelPriority(cfg Config, hoursToStart *float64) bool {
	if hoursToStart == nil {
		return false
	}
	return *hoursToStart >= float64(cfg.PriorityCancelHours)
}

// OppositeGender returns the gender a viewer may pick in wish flows.
func OppositeGender(viewerGender string) string {
	if strings.TrimSpace(viewerGender) == "男性" {
		return "女性"
	}
	return "男性"
}
