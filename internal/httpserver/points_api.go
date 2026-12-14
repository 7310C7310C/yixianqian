package httpserver

import (
	"errors"
	"net/url"
	"strings"

	"github.com/7310C7310C/yixianqian/internal/db"
)

const pointsInviteShareText = "我在一线牵脱单ing，实名认证的单身青年，你来看看有没有眼缘～"

var pointsItemDescriptions = map[string]string{
	db.RedeemItemRealLike:   "免费实名喜欢用完后，多一次实名喜欢的机会，不过期。",
	db.RedeemItemPriority:   "如果活动需要优化男女比例、满员等，你可直接报名，不受规则限制。",
	db.RedeemItemWish:       "报名成功后，你可以指定一位想认识的人，组织方去邀请TA参加活动，并安排同桌。对方不会知道是你想认识TA。",
	db.RedeemItemMatchmaker: "填写你的择偶条件，红娘人工帮你物色并牵线。",
}

var pointsRuleNotes = []string{
	"麦穗不过期、不能转赠、不能提现。",
	"邀请奖励在被邀请人账号正常满确认期后到账；到账前显示「待确认」，不可使用。",
	"被邀请人须是新人：没注册过 App、也没参加过以往活动。",
	"同一笔兑换的麦穗，只有在活动取消、或按规则允许退出的情况下才会退回原账户。",
}

var pointsItemOrder = []string{
	db.RedeemItemRealLike,
	db.RedeemItemPriority,
	db.RedeemItemWish,
	db.RedeemItemMatchmaker,
}

func pointsItemCostJSON(cfg db.PointsConfig, item string) (int, error) {
	switch item {
	case db.RedeemItemRealLike:
		return cfg.RedeemRealLike, nil
	case db.RedeemItemPriority:
		return cfg.RedeemPrioritySignup, nil
	case db.RedeemItemWish:
		return cfg.RedeemWish, nil
	case db.RedeemItemMatchmaker:
		return cfg.RedeemMatchmaker, nil
	default:
		return 0, errors.New("unknown item")
	}
}

func (a *App) pointsRegisterURL(code string) string {
	if strings.TrimSpace(code) == "" {
		return ""
	}
	base := strings.TrimRight(a.cfg.BaseURL, "/")
	if base == "" {
		return "/register?inviter=" + url.QueryEscape(code)
	}
	return base + "/register?inviter=" + url.QueryEscape(code)
}
