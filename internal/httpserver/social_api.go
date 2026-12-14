package httpserver

import (
	"github.com/7310C7310C/yixianqian/internal/db"
)

func uniqueMutualPairs(o db.SocialOverview) []db.LikePair {
	seen := make(map[int64]bool)
	out := make([]db.LikePair, 0, len(o.LikesMe))
	for _, pair := range o.LikesMe {
		if !pair.Mutual || pair.Other.ID == 0 || seen[pair.Other.ID] {
			continue
		}
		seen[pair.Other.ID] = true
		out = append(out, pair)
	}
	for _, pair := range o.MyLikes {
		if !pair.Mutual || pair.Other.ID == 0 || seen[pair.Other.ID] {
			continue
		}
		seen[pair.Other.ID] = true
		out = append(out, pair)
	}
	return out
}
