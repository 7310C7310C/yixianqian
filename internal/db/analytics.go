package db

import (
	"context"
	"fmt"
	"time"
)

// AdminAnalytics 是运营看板的只读聚合结果：只含计数与汇总，不返回任何
// 用户明细、联系方式或留言内容。
type AdminAnalytics struct {
	Users      AdminAnalyticsUsers
	Photos     AdminAnalyticsPhotos
	Social     AdminAnalyticsSocial
	Activities AdminAnalyticsActivities
	Points     AdminAnalyticsPoints
	Events     []AdminAnalyticsEvent
	EventsFrom string
	EventsTo   string
}

// AdminAnalyticsUsers 汇总账号状态与新增数；新增按 Asia/Shanghai 自然日，
// 含今日在内分别回看 7 / 30 天。
type AdminAnalyticsUsers struct {
	Total    int64
	Active   int64
	Pending  int64
	Rejected int64
	Disabled int64
	// Observer 同时覆盖旧 observer 账号（account_kind/account_status）与
	// v1 双身份账号上保留的 observer_enabled 能力标记。
	Observer  int64
	New7Days  int64
	New30Days int64
}

// AdminAnalyticsPhotos 汇总照片总数与已判定含人脸的照片数。
type AdminAnalyticsPhotos struct {
	Total   int64
	HasFace int64
}

// AdminAnalyticsLikeStatus 是 likes 按 status 枚举值分组的一行。
type AdminAnalyticsLikeStatus struct {
	Status string
	Count  int64
}

// AdminAnalyticsSocial 汇总喜欢状态分布与正常状态的留言数。
type AdminAnalyticsSocial struct {
	LikesTotal     int64
	LikesByStatus  []AdminAnalyticsLikeStatus
	MessagesNormal int64
}

// AdminAnalyticsActivities 汇总活动数、有效报名数（不含已取消）与已签到数。
type AdminAnalyticsActivities struct {
	Total      int64
	Signups    int64
	CheckedIns int64
}

// AdminAnalyticsPoints 汇总麦穗账本发放、消耗与流水条数。
type AdminAnalyticsPoints struct {
	Granted int64
	Spent   int64
	Entries int64
}

// AdminAnalyticsEvent 是某天某个埋点事件的计数；Day 为 Asia/Shanghai 日期。
type AdminAnalyticsEvent struct {
	Day   string
	Event string
	Count int64
}

// AdminAnalytics 加载运营看板所需的全部聚合数据。固定用 3 条只读查询
// （汇总标量、喜欢状态分组、近 14 天埋点分组），避免按行 N+1。
// now 由调用方传入，日界与埋点窗口统一按 Asia/Shanghai 计算。
func (d *DB) AdminAnalytics(ctx context.Context, now time.Time) (AdminAnalytics, error) {
	local := now.In(shanghai)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, shanghai)
	tomorrow := today.AddDate(0, 0, 1)
	new7Start := today.AddDate(0, 0, -6)
	new30Start := today.AddDate(0, 0, -29)
	eventsFrom := today.AddDate(0, 0, -13)

	out := AdminAnalytics{
		Events:     make([]AdminAnalyticsEvent, 0),
		EventsFrom: eventsFrom.Format("2006-01-02"),
		EventsTo:   today.Format("2006-01-02"),
	}

	err := d.pool.QueryRow(ctx, `
		SELECT
		  (SELECT count(*) FROM users),
		  (SELECT count(*) FROM users WHERE account_status = 'active' AND status = 'active'),
		  (SELECT count(*) FROM users WHERE account_status = 'pending'),
		  (SELECT count(*) FROM users WHERE account_status = 'rejected'),
		  (SELECT count(*) FROM users WHERE status = 'disabled'),
		  (SELECT count(*) FROM users
		    WHERE account_kind = 'observer' OR account_status = 'observer' OR observer_enabled),
		  (SELECT count(*) FROM users WHERE created_at >= $1 AND created_at < $3),
		  (SELECT count(*) FROM users WHERE created_at >= $2 AND created_at < $3),
		  (SELECT count(*) FROM profile_photos),
		  (SELECT count(*) FROM profile_photos WHERE has_face),
		  (SELECT count(*) FROM messages WHERE status = $4),
		  (SELECT count(*) FROM activities),
		  (SELECT count(*) FROM signups WHERE status <> $5),
		  (SELECT count(*) FROM signups
		    WHERE status <> $5 AND attendance IN ($6, $7)),
		  COALESCE((SELECT sum(delta) FROM points_ledger WHERE delta > 0), 0),
		  COALESCE((SELECT sum(-delta) FROM points_ledger WHERE delta < 0), 0),
		  (SELECT count(*) FROM points_ledger)`,
		new7Start, new30Start, tomorrow, MessageStatusNormal, SignupStatusCancelled,
		string(AttendanceOnTime), string(AttendanceLate),
	).Scan(
		&out.Users.Total, &out.Users.Active, &out.Users.Pending, &out.Users.Rejected,
		&out.Users.Disabled, &out.Users.Observer, &out.Users.New7Days, &out.Users.New30Days,
		&out.Photos.Total, &out.Photos.HasFace,
		&out.Social.MessagesNormal,
		&out.Activities.Total, &out.Activities.Signups, &out.Activities.CheckedIns,
		&out.Points.Granted, &out.Points.Spent, &out.Points.Entries,
	)
	if err != nil {
		return AdminAnalytics{}, fmt.Errorf("db: load admin analytics summary: %w", err)
	}

	likeRows, err := d.pool.Query(ctx, `
		SELECT status, count(*)
		  FROM likes
		 GROUP BY status
		 ORDER BY count(*) DESC, status ASC`)
	if err != nil {
		return AdminAnalytics{}, fmt.Errorf("db: load admin analytics likes: %w", err)
	}
	defer likeRows.Close()
	out.Social.LikesByStatus = make([]AdminAnalyticsLikeStatus, 0)
	for likeRows.Next() {
		var row AdminAnalyticsLikeStatus
		if err := likeRows.Scan(&row.Status, &row.Count); err != nil {
			return AdminAnalytics{}, fmt.Errorf("db: scan admin analytics likes: %w", err)
		}
		out.Social.LikesTotal += row.Count
		out.Social.LikesByStatus = append(out.Social.LikesByStatus, row)
	}
	if err := likeRows.Err(); err != nil {
		return AdminAnalytics{}, fmt.Errorf("db: iterate admin analytics likes: %w", err)
	}

	eventRows, err := d.pool.Query(ctx, `
		SELECT to_char(created_at AT TIME ZONE 'Asia/Shanghai', 'YYYY-MM-DD') AS day,
		       event,
		       count(*)
		  FROM track_events
		 WHERE created_at >= $1 AND created_at < $2
		 GROUP BY 1, 2
		 ORDER BY 1 DESC, 2 ASC`, eventsFrom, tomorrow)
	if err != nil {
		return AdminAnalytics{}, fmt.Errorf("db: load admin analytics events: %w", err)
	}
	defer eventRows.Close()
	for eventRows.Next() {
		var row AdminAnalyticsEvent
		if err := eventRows.Scan(&row.Day, &row.Event, &row.Count); err != nil {
			return AdminAnalytics{}, fmt.Errorf("db: scan admin analytics events: %w", err)
		}
		out.Events = append(out.Events, row)
	}
	if err := eventRows.Err(); err != nil {
		return AdminAnalytics{}, fmt.Errorf("db: iterate admin analytics events: %w", err)
	}
	return out, nil
}
