package httpserver

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/7310C7310C/yixianqian/internal/db"
)

func adminAnalyticsStatText(t *testing.T, html, key string) string {
	t.Helper()
	re := regexp.MustCompile(`(?s)data-analytics="` + regexp.QuoteMeta(key) + `".*?class="admin-stat-number[^"]*">([0-9]+)<`)
	match := re.FindStringSubmatch(html)
	if len(match) != 2 {
		t.Fatalf("analytics stat %q missing from page", key)
	}
	return match[1]
}

func analyticsEventRowRE(day, event string, count int64) *regexp.Regexp {
	return regexp.MustCompile(`(?s)<tr>\s*` +
		`<td data-label="日期"><time datetime="` + regexp.QuoteMeta(day) + `">` + regexp.QuoteMeta(day) + `</time></td>\s*` +
		`<td data-label="事件"><code>` + regexp.QuoteMeta(event) + `</code></td>\s*` +
		`<td data-label="次数"><strong>` + strconv.FormatInt(count, 10) + `</strong></td>\s*</tr>`)
}

func TestAdminAnalyticsTemplate(t *testing.T) {
	data := db.AdminAnalytics{
		Users: db.AdminAnalyticsUsers{
			Total: 1234, Active: 1001, Pending: 7, Rejected: 11, Disabled: 13,
			Observer: 17, New7Days: 21, New30Days: 55,
		},
		Photos: db.AdminAnalyticsPhotos{Total: 222, HasFace: 111},
		Social: db.AdminAnalyticsSocial{
			LikesTotal: 333,
			LikesByStatus: []db.AdminAnalyticsLikeStatus{
				{Status: db.LikeStatusMutual, Count: 200},
				{Status: db.LikeStatusSingle, Count: 133},
			},
			MessagesNormal: 444,
		},
		Activities: db.AdminAnalyticsActivities{Total: 9, Signups: 88, CheckedIns: 77},
		Points:     db.AdminAnalyticsPoints{Granted: 5000, Spent: 1200, Entries: 66},
		Events: []db.AdminAnalyticsEvent{
			{Day: "2026-12-19", Event: "page_view", Count: 42},
			{Day: "2026-12-18", Event: "join_click", Count: 6},
		},
		EventsFrom: "2026-12-06",
		EventsTo:   "2026-12-19",
	}

	html := renderAdminPage(t, "admin_analytics", PageData{
		Title: "运营看板", ActiveNav: "audit", Data: data,
	})
	for _, want := range []string{
		`class="admin-topbar"`, `<span>返回</span>`, `href="/admin"`,
		`class="admin-page-head"`, "运营看板",
		`class="admin-stat-grid"`, `class="admin-table-wrap"`,
		`class="admin-table admin-table--stack"`,
		"用户", "总人数", "已通过", "待审核", "已拒绝", "已停用", "Observer 账号",
		"近 7 天新增", "近 30 天新增",
		"资料、照片与社交", "照片总数", "含人脸照片", "喜欢记录（行）", "正常留言",
		"喜欢按状态分布", "相互喜欢 · 200", "单向喜欢 · 133",
		"活动", "活动总数", "报名总数（不含已取消）", "已签到",
		"麦穗", "累计发放", "累计消耗", "流水条数",
		"近 14 天埋点趋势", "2026-12-06 至 2026-12-19（Asia/Shanghai）",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("analytics template missing %q", want)
		}
	}
	for key, want := range map[string]string{
		"users-total":           "1234",
		"users-active":          "1001",
		"users-pending":         "7",
		"users-rejected":        "11",
		"users-disabled":        "13",
		"users-observer":        "17",
		"users-new-7d":          "21",
		"users-new-30d":         "55",
		"photos-total":          "222",
		"photos-face":           "111",
		"likes-total":           "333",
		"messages-normal":       "444",
		"activities-total":      "9",
		"activities-signups":    "88",
		"activities-checked-in": "77",
		"points-granted":        "5000",
		"points-spent":          "1200",
		"points-entries":        "66",
	} {
		if got := adminAnalyticsStatText(t, html, key); got != want {
			t.Fatalf("analytics stat %s = %s, want %s", key, got, want)
		}
	}
	if !analyticsEventRowRE("2026-12-19", "page_view", 42).MatchString(html) {
		t.Fatalf("analytics template missing page_view event row")
	}
	if !analyticsEventRowRE("2026-12-18", "join_click", 6).MatchString(html) {
		t.Fatalf("analytics template missing join_click event row")
	}

	// 空态：没有埋点 / 没有喜欢记录时仍渲染页面骨架与 0 值。
	empty := data
	empty.Social.LikesByStatus = nil
	empty.Social.LikesTotal = 0
	empty.Events = nil
	emptyHTML := renderAdminPage(t, "admin_analytics", PageData{
		Title: "运营看板", ActiveNav: "audit", Data: empty,
	})
	for _, want := range []string{
		"最近 14 天还没有埋点", "暂无喜欢记录", `class="admin-empty"`,
	} {
		if !strings.Contains(emptyHTML, want) {
			t.Fatalf("empty analytics template missing %q", want)
		}
	}
	if strings.Contains(emptyHTML, `class="admin-table`) {
		t.Fatal("empty analytics template still renders event table")
	}
}

func TestAdminAnalyticsTemplateDashboardEntry(t *testing.T) {
	// 入口与审计日志同组（内容与安全），按 audit.view 权限显示。
	html := renderAdminPage(t, "admin", PageData{
		Title: "管理台", ActiveNav: "admin",
		Data: adminHomeData{
			Roles: []string{"super_admin"}, SuperAdmin: true,
			CanModerate: true, CanAudit: true,
		},
	})
	for _, want := range []string{
		`href="/admin/analytics"`, "运营看板", "6 项",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("admin dashboard missing %q", want)
		}
	}

	reviewer := renderAdminPage(t, "admin", PageData{
		Title: "管理台", ActiveNav: "admin",
		Data: adminHomeData{Roles: []string{"reviewer"}, CanAudit: true},
	})
	if !strings.Contains(reviewer, `href="/admin/analytics"`) || !strings.Contains(reviewer, "2 项") {
		t.Fatal("reviewer dashboard (audit.view) should show analytics entry and 2 safety items")
	}

	moderator := renderAdminPage(t, "admin", PageData{
		Title: "管理台", ActiveNav: "admin",
		Data: adminHomeData{Roles: []string{"content_moderator"}, CanModerate: true},
	})
	if strings.Contains(moderator, `href="/admin/analytics"`) {
		t.Fatal("moderator without audit.view should not see analytics entry")
	}
	if !strings.Contains(moderator, "4 项") {
		t.Fatal("moderator safety group count should stay 4 items")
	}
}

func TestIntegrationAdminAnalytics(t *testing.T) {
	env := setupActivitiesHTTPEnv(t, nil)
	ctx := env.ctx
	pool := env.pool

	if _, err := pool.Exec(ctx, `DELETE FROM users WHERE legacy_user_id LIKE 'U-ANALYTICS-%'`); err != nil {
		t.Fatalf("clean stale analytics users: %v", err)
	}

	superUser, superClient := env.createUser(t, "U-ANALYTICS-SUPER", "运营看板超管", "active", "user")
	adminUser, adminClient := env.createUser(t, "U-ANALYTICS-ADMIN", "运营看板管理员", "active", "user")
	reviewer, reviewerClient := env.createUser(t, "U-ANALYTICS-REVIEWER", "运营看板审核员", "active", "user")
	manager, managerClient := env.createUser(t, "U-ANALYTICS-MANAGER", "运营看板活动管理", "active", "user")
	plain, plainClient := env.createUser(t, "U-ANALYTICS-PLAIN", "运营看板普通用户", "active", "user")
	pendingUser, _ := env.createUser(t, "U-ANALYTICS-PENDING", "运营看板待审核", "active", "user")
	rejectedUser, _ := env.createUser(t, "U-ANALYTICS-REJECTED", "运营看板已拒绝", "active", "user")
	disabledUser, _ := env.createUser(t, "U-ANALYTICS-DISABLED", "运营看板已停用", "active", "user")
	observerUser, _ := env.createUser(t, "U-ANALYTICS-OBSERVER", "运营看板观察者", "active", "user")
	cleanupHTTPUsers(t, env, superUser.ID, adminUser.ID, reviewer.ID, manager.ID, plain.ID,
		pendingUser.ID, rejectedUser.ID, disabledUser.ID, observerUser.ID)

	mustAssign := func(user db.User, role string) {
		t.Helper()
		changed, err := env.database.AssignAdminRole(ctx, user.ID, role, true)
		if err != nil || !changed {
			t.Fatalf("assign %s to %d: changed=%v err=%v", role, user.ID, changed, err)
		}
	}
	mustAssign(superUser, "super_admin")
	mustAssign(adminUser, "admin")
	mustAssign(reviewer, "reviewer")
	mustAssign(manager, "activity_manager")

	fixedNow := env.app.clock.Now()
	env.app.clock = fixedClock{at: fixedNow}
	baseline, err := env.database.AdminAnalytics(ctx, fixedNow)
	if err != nil {
		t.Fatalf("baseline AdminAnalytics: %v", err)
	}

	shanghai := time.FixedZone("Asia/Shanghai", 8*60*60)
	localNow := fixedNow.In(shanghai)
	today := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, shanghai)

	var extraUserIDs []int64
	insertUserAt := func(prefix, name string, createdAt time.Time) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx,
			`INSERT INTO users (legacy_user_id, phone, name, status, account_status, created_at)
			 VALUES ($1, $2, $3, 'active', 'active', $4) RETURNING id`,
			prefix+"-"+randomHTTPDigits(t, 10), randomHTTPPhone(t), name, createdAt).Scan(&id); err != nil {
			t.Fatalf("insert analytics user %s: %v", prefix, err)
		}
		extraUserIDs = append(extraUserIDs, id)
		return id
	}
	t.Cleanup(func() {
		if len(extraUserIDs) > 0 {
			_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = ANY($1)`, extraUserIDs)
		}
	})
	// 7 天窗口含今日并回看 6 天；30 天窗口含今日并回看 29 天。
	insertUserAt("U-ANALYTICS-7IN", "运营看板7天边界内", today.AddDate(0, 0, -6).Add(time.Minute))
	insertUserAt("U-ANALYTICS-7OUT", "运营看板7天边界外", today.AddDate(0, 0, -6).Add(-time.Minute))
	insertUserAt("U-ANALYTICS-30IN", "运营看板30天边界内", today.AddDate(0, 0, -29).Add(time.Minute))
	insertUserAt("U-ANALYTICS-30OUT", "运营看板30天边界外", today.AddDate(0, 0, -29).Add(-time.Minute))

	statusUpdates := []struct {
		query string
		id    int64
	}{
		{`UPDATE users SET account_status = 'pending' WHERE id = $1`, pendingUser.ID},
		{`UPDATE users SET account_status = 'rejected' WHERE id = $1`, rejectedUser.ID},
		{`UPDATE users SET status = 'disabled' WHERE id = $1`, disabledUser.ID},
		{`UPDATE users SET account_kind = 'observer', account_status = 'observer' WHERE id = $1`, observerUser.ID},
		// v1 双身份：普通账号保留 observer_enabled 能力标记。
		{`UPDATE users SET observer_enabled = true WHERE id = $1`, manager.ID},
	}
	for _, update := range statusUpdates {
		if _, err := pool.Exec(ctx, update.query, update.id); err != nil {
			t.Fatalf("update analytics fixture %d: %v", update.id, err)
		}
	}

	mediaIDs := make([]string, 0, 2)
	insertPhoto := func(userID int64, sortOrder int, cover, hasFace bool) {
		t.Helper()
		mediaID := "analytics-media-" + randomHTTPDigits(t, 12)
		if _, err := pool.Exec(ctx,
			`INSERT INTO media (id, user_id, original_name, object_key, thumb_key,
			                    content_type, byte_size, thumb_size, width, height)
			 VALUES ($1, $2, 'photo.jpg', $3, $4, 'image/jpeg', 1000, 100, 640, 480)`,
			mediaID, userID, "media/"+mediaID+".jpg", "thumbs/"+mediaID+".webp"); err != nil {
			t.Fatalf("insert analytics media: %v", err)
		}
		mediaIDs = append(mediaIDs, mediaID)
		if _, err := pool.Exec(ctx,
			`INSERT INTO profile_photos (user_id, media_id, sort_order, is_cover, has_face)
			 VALUES ($1, $2, $3, $4, $5)`,
			userID, mediaID, sortOrder, cover, hasFace); err != nil {
			t.Fatalf("insert analytics profile photo: %v", err)
		}
	}
	insertPhoto(plain.ID, 0, true, true)
	insertPhoto(plain.ID, 1, false, false)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM media WHERE id = ANY($1)`, mediaIDs)
	})

	var likeIDs []int64
	insertLike := func(initiatorID, targetID int64, status string) {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx,
			`INSERT INTO likes (initiator_id, target_id, status, like_type, message, month)
			 VALUES ($1, $2, $3, '匿名', '', '2026-12') RETURNING id`,
			initiatorID, targetID, status).Scan(&id); err != nil {
			t.Fatalf("insert analytics like: %v", err)
		}
		likeIDs = append(likeIDs, id)
	}
	insertLike(superUser.ID, plain.ID, db.LikeStatusSingle)
	insertLike(adminUser.ID, plain.ID, db.LikeStatusMutual)
	insertLike(reviewer.ID, plain.ID, db.LikeStatusRejected)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM likes WHERE id = ANY($1)`, likeIDs)
	})

	var messageIDs []int64
	insertMessage := func(status string) {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx,
			`INSERT INTO messages (target_user_id, author_id, author_name, content, status)
			 VALUES ($1, $2, '运营看板测试', 'analytics message body', $3) RETURNING id`,
			plain.ID, reviewer.ID, status).Scan(&id); err != nil {
			t.Fatalf("insert analytics message: %v", err)
		}
		messageIDs = append(messageIDs, id)
	}
	insertMessage(db.MessageStatusNormal)
	insertMessage(db.MessageStatusDeleted)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM messages WHERE id = ANY($1)`, messageIDs)
	})

	activityID, _ := createHTTPActivity(t, env, 10, true, "0123")
	activitySignups := []struct {
		userID     int64
		status     string
		attendance string
	}{
		{pendingUser.ID, db.SignupStatusSigned, string(db.AttendanceOnTime)},
		{rejectedUser.ID, db.SignupStatusSigned, string(db.AttendanceLate)},
		{disabledUser.ID, db.SignupStatusSigned, string(db.AttendanceAbsent)},
		// 已取消的报名即使残留签到状态也不计入报名与签到数。
		{observerUser.ID, db.SignupStatusCancelled, string(db.AttendanceOnTime)},
	}
	for _, signup := range activitySignups {
		if _, err := pool.Exec(ctx,
			`INSERT INTO signups (activity_id, user_id, nickname, status, attendance)
			 VALUES ($1, $2, '测试报名', $3, $4)`,
			activityID, signup.userID, signup.status, signup.attendance); err != nil {
			t.Fatalf("insert analytics signup: %v", err)
		}
	}

	var ledgerIDs []int64
	for _, delta := range []int{50, 30, -20, -5} {
		var id int64
		if err := pool.QueryRow(ctx,
			`INSERT INTO points_ledger (user_id, delta, balance_after, kind)
			 VALUES ($1, $2, 100, 'analytics_test') RETURNING id`,
			plain.ID, delta).Scan(&id); err != nil {
			t.Fatalf("insert analytics ledger row: %v", err)
		}
		ledgerIDs = append(ledgerIDs, id)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM points_ledger WHERE id = ANY($1)`, ledgerIDs)
	})

	var eventIDs []int64
	insertEvent := func(event string, createdAt time.Time) {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx,
			`INSERT INTO track_events (event, source, created_at)
			 VALUES ($1, 'analytics-test', $2) RETURNING id`,
			event, createdAt).Scan(&id); err != nil {
			t.Fatalf("insert analytics track event: %v", err)
		}
		eventIDs = append(eventIDs, id)
	}
	marker := randomHTTPDigits(t, 10)
	edgeInEvent := "analytics_edge_in_" + marker
	edgeOutEvent := "analytics_edge_out_" + marker
	insertEvent("page_view", fixedNow)
	insertEvent(edgeInEvent, today.AddDate(0, 0, -13).Add(time.Minute))
	insertEvent(edgeOutEvent, today.AddDate(0, 0, -13).Add(-time.Minute))
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM track_events WHERE id = ANY($1)`, eventIDs)
	})

	after, err := env.database.AdminAnalytics(ctx, fixedNow)
	if err != nil {
		t.Fatalf("after AdminAnalytics: %v", err)
	}
	assertDelta := func(name string, got, want int64) {
		t.Helper()
		if got != want {
			t.Fatalf("%s delta = %d, want %d", name, got, want)
		}
	}
	assertDelta("users.total", after.Users.Total-baseline.Users.Total, 4)
	assertDelta("users.active", after.Users.Active-baseline.Users.Active, 0)
	assertDelta("users.pending", after.Users.Pending-baseline.Users.Pending, 1)
	assertDelta("users.rejected", after.Users.Rejected-baseline.Users.Rejected, 1)
	assertDelta("users.disabled", after.Users.Disabled-baseline.Users.Disabled, 1)
	assertDelta("users.observer", after.Users.Observer-baseline.Users.Observer, 2)
	assertDelta("users.new7", after.Users.New7Days-baseline.Users.New7Days, 1)
	// 30 天窗口含今日并回看 29 天：7IN、7OUT、30IN 都在范围内，30OUT 不在。
	assertDelta("users.new30", after.Users.New30Days-baseline.Users.New30Days, 3)
	assertDelta("photos.total", after.Photos.Total-baseline.Photos.Total, 2)
	assertDelta("photos.has_face", after.Photos.HasFace-baseline.Photos.HasFace, 1)
	assertDelta("social.likes_total", after.Social.LikesTotal-baseline.Social.LikesTotal, 3)
	assertDelta("social.messages_normal", after.Social.MessagesNormal-baseline.Social.MessagesNormal, 1)
	assertDelta("activities.total", after.Activities.Total-baseline.Activities.Total, 1)
	assertDelta("activities.signups", after.Activities.Signups-baseline.Activities.Signups, 3)
	assertDelta("activities.checked_in", after.Activities.CheckedIns-baseline.Activities.CheckedIns, 2)
	assertDelta("points.granted", after.Points.Granted-baseline.Points.Granted, 80)
	assertDelta("points.spent", after.Points.Spent-baseline.Points.Spent, 25)
	assertDelta("points.entries", after.Points.Entries-baseline.Points.Entries, 4)

	likeStatusCount := func(list []db.AdminAnalyticsLikeStatus, status string) int64 {
		for _, item := range list {
			if item.Status == status {
				return item.Count
			}
		}
		return 0
	}
	for _, status := range []string{db.LikeStatusSingle, db.LikeStatusMutual, db.LikeStatusRejected} {
		assertDelta("likes."+status,
			likeStatusCount(after.Social.LikesByStatus, status)-likeStatusCount(baseline.Social.LikesByStatus, status), 1)
	}

	eventsCount := func(list []db.AdminAnalyticsEvent, day, event string) int64 {
		for _, item := range list {
			if item.Day == day && item.Event == event {
				return item.Count
			}
		}
		return 0
	}
	todayKey := today.Format("2006-01-02")
	assertDelta("events.page_view_today",
		eventsCount(after.Events, todayKey, "page_view")-eventsCount(baseline.Events, todayKey, "page_view"), 1)
	edgeInDay := today.AddDate(0, 0, -13).Format("2006-01-02")
	if got := eventsCount(after.Events, edgeInDay, edgeInEvent); got != 1 {
		t.Fatalf("edge-in event count = %d, want 1", got)
	}
	if got := eventsCount(after.Events, edgeInDay, edgeOutEvent); got != 0 {
		t.Fatalf("edge-out event count = %d, want 0", got)
	}
	for i := 1; i < len(after.Events); i++ {
		if after.Events[i-1].Day < after.Events[i].Day {
			t.Fatalf("analytics events not sorted by day desc: %v", after.Events)
		}
	}

	var pageViewToday int64
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM track_events
		  WHERE event = 'page_view'
		    AND (created_at AT TIME ZONE 'Asia/Shanghai')::date = $1::date`,
		todayKey).Scan(&pageViewToday); err != nil {
		t.Fatalf("count page_view today: %v", err)
	}

	// 权限门禁：复用 audit.view。super_admin、admin 与种子角色 reviewer
	// （0002 已授予 audit.view）可访问；活动管理与普通用户被拒。
	resp := adminClient.get("/admin/analytics")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin /admin/analytics status = %d body=%s", resp.StatusCode, readBody(t, resp))
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("admin analytics cache-control = %q, want no-store", got)
	}
	body := readBody(t, resp)

	for label, client := range map[string]*wsClient{
		"super_admin": superClient,
		"reviewer":    reviewerClient,
	} {
		resp = client.get("/admin/analytics")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s /admin/analytics status = %d body=%s", label, resp.StatusCode, readBody(t, resp))
		}
		_ = readBody(t, resp)
	}
	resp = managerClient.get("/admin/analytics")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("activity_manager /admin/analytics status = %d body=%s", resp.StatusCode, readBody(t, resp))
	}
	_ = readBody(t, resp)
	resp = plainClient.get("/admin/analytics")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("plain user /admin/analytics status = %d body=%s", resp.StatusCode, readBody(t, resp))
	}
	_ = readBody(t, resp)
	anon := newWSClient(t, env.server.URL)
	resp = anon.getWithHeaders("/admin/analytics", map[string]string{"Sec-Fetch-Dest": "iframe"})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous iframe /admin/analytics status = %d want 401", resp.StatusCode)
	}
	_ = readBody(t, resp)
	resp = adminClient.getWithHeaders("/admin/analytics", map[string]string{"Sec-Fetch-Dest": "document"})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/?admin=1" {
		t.Fatalf("top-level document /admin/analytics status=%d location=%q",
			resp.StatusCode, resp.Header.Get("Location"))
	}
	_ = readBody(t, resp)

	for _, want := range []string{
		"运营看板", `<span>返回</span>`, `href="/admin"`,
		"用户", "资料、照片与社交", "活动", "麦穗", "近 14 天埋点趋势",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("analytics page missing %q", want)
		}
	}
	checkStat := func(key string, want int64) {
		t.Helper()
		if got := adminAnalyticsStatText(t, body, key); got != strconv.FormatInt(want, 10) {
			t.Fatalf("analytics page stat %s = %s, want %d", key, got, want)
		}
	}
	checkStat("users-total", after.Users.Total)
	checkStat("users-active", after.Users.Active)
	checkStat("users-pending", after.Users.Pending)
	checkStat("users-rejected", after.Users.Rejected)
	checkStat("users-disabled", after.Users.Disabled)
	checkStat("users-observer", after.Users.Observer)
	checkStat("users-new-7d", after.Users.New7Days)
	checkStat("users-new-30d", after.Users.New30Days)
	checkStat("photos-total", after.Photos.Total)
	checkStat("photos-face", after.Photos.HasFace)
	checkStat("likes-total", after.Social.LikesTotal)
	checkStat("messages-normal", after.Social.MessagesNormal)
	checkStat("activities-total", after.Activities.Total)
	checkStat("activities-signups", after.Activities.Signups)
	checkStat("activities-checked-in", after.Activities.CheckedIns)
	checkStat("points-granted", after.Points.Granted)
	checkStat("points-spent", after.Points.Spent)
	checkStat("points-entries", after.Points.Entries)

	if !analyticsEventRowRE(todayKey, "page_view", pageViewToday).MatchString(body) {
		t.Fatalf("analytics page missing today's page_view row (count %d)", pageViewToday)
	}
	if !analyticsEventRowRE(edgeInDay, edgeInEvent, 1).MatchString(body) {
		t.Fatalf("analytics page missing 14-day edge-in event row")
	}
	if strings.Contains(body, edgeOutEvent) {
		t.Fatal("analytics page leaked event outside the 14-day window")
	}

	// 聚合页不展示任何个人明细、联系方式或留言正文。
	for _, forbidden := range []string{plain.Name, plain.Phone, "analytics message body"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("analytics page leaked private detail %q", forbidden)
		}
	}

	// 总览入口卡：有 audit.view 的管理员能看到运营看板链接。
	resp = adminClient.get("/admin")
	homeBody := readBody(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(homeBody, `href="/admin/analytics"`) {
		t.Fatalf("admin home missing analytics entry: status=%d body=%s", resp.StatusCode, homeBody)
	}

	if len(mediaIDs) != 2 || len(messageIDs) != 2 || len(ledgerIDs) != 4 || len(eventIDs) != 3 {
		t.Fatal("analytics fixtures were not seeded")
	}
}
