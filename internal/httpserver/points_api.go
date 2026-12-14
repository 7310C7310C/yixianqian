package httpserver

import (
	"errors"
	"net/url"
	"strings"

	"github.com/7310C7310C/yixianqian/internal/db"
	"github.com/7310C7310C/yixianqian/internal/points"
)

const pointsInviteShareText = "我在一线牵脱单ing，实名认证的单身青年，你来看看有没有眼缘～"

// pointsItemDescriptions is the HTTP-layer name for the copy owned by
// internal/points.
var pointsItemDescriptions = points.ItemDescriptions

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
	cost, ok := points.ItemCost(cfg, item)
	if !ok {
		return 0, errors.New("unknown item")
	}
	return cost, nil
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
