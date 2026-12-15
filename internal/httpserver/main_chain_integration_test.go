package httpserver

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/7310C7310C/yixianqian/internal/db"
)

// TestIntegrationMainChainHTTP walks the full main chain through the real HTTP
// router and PostgreSQL in one deterministic sequence:
//
//	session/login -> cards -> like/mutual -> messages -> activity signup ->
//	group selection/run/result -> points rules/invite/adjust/redeem.
//
// It intentionally uses only existing test fixtures and helpers so each stage
// verifies product state rather than just status codes.
func TestIntegrationMainChainHTTP(t *testing.T) {
	env := setupActivitiesHTTPEnv(t, nil)
	ctx := env.ctx
	suffix := randomHTTPDigits(t, 8)

	// Fixture users: one male viewer, one female target, two admins, and six
	// extra users of each gender so both sides can pick seven activity choices.
	viewer := createMessageUser(t, ctx, env.database, env.pool, "主链路男-"+suffix)
	target := createMessageUser(t, ctx, env.database, env.pool, "主链路女-"+suffix)
	activityAdmin := createMessageUser(t, ctx, env.database, env.pool, "主链路活动管理员-"+suffix)
	pointsAdmin := createMessageUser(t, ctx, env.database, env.pool, "主链路麦穗管理员-"+suffix)
	if viewer.LegacyUserID == nil || target.LegacyUserID == nil {
		t.Fatal("stage setup: fixture users must have a legacy_user_id")
	}
	viewerLegacyID := *viewer.LegacyUserID
	targetLegacyID := *target.LegacyUserID
	viewerOpenID := "ou_main_viewer_" + suffix
	targetOpenID := "ou_main_target_" + suffix
	viewerNickname := "主链路查看" + suffix
	targetNickname := "主链路目标" + suffix

	updateUser := func(id int64, gender, nickname, openID string) {
		t.Helper()
		if _, err := env.pool.Exec(ctx,
			`UPDATE users
			    SET gender = $2, nickname = $3, legacy_open_id = $4,
			        account_kind = 'user', account_status = 'active', status = 'active',
			        id_card_valid = true, city = '广东深圳', native_place = '广东广州',
			        church_location = '深圳南山'
			  WHERE id = $1`,
			id, gender, nickname, openID); err != nil {
			t.Fatalf("stage setup: update user %d: %v", id, err)
		}
	}
	updateUser(viewer.ID, "男性", viewerNickname, viewerOpenID)
	updateUser(target.ID, "女性", targetNickname, targetOpenID)

	var extraMales, extraFemales []db.User
	allUserIDs := []int64{viewer.ID, target.ID, activityAdmin.ID, pointsAdmin.ID}
	for i := 0; i < 6; i++ {
		male := createMessageUser(t, ctx, env.database, env.pool,
			fmt.Sprintf("主链路候选男%d-%s", i, suffix))
		female := createMessageUser(t, ctx, env.database, env.pool,
			fmt.Sprintf("主链路候选女%d-%s", i, suffix))
		updateUser(male.ID, "男性", fmt.Sprintf("候选男%d-%s", i, suffix), "")
		updateUser(female.ID, "女性", fmt.Sprintf("候选女%d-%s", i, suffix), "")
		extraMales = append(extraMales, male)
		extraFemales = append(extraFemales, female)
		allUserIDs = append(allUserIDs, male.ID, female.ID)
	}
	cleanupHTTPUsers(t, env, allUserIDs...)
	// Runs before cleanupHTTPUsers (LIFO): audit rows keep actor ids via
	// ON DELETE SET NULL, so remove them while the ids are still queryable.
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = env.pool.Exec(cleanupCtx,
			`DELETE FROM audit_log WHERE actor_user_id = ANY($1)`, allUserIDs)
	})

	assignGroupingAdmin(t, env, activityAdmin.ID)
	if changed, err := env.database.AssignAdminRole(ctx, pointsAdmin.ID, "points_manager", true); err != nil || !changed {
		t.Fatalf("stage setup: assign points_manager: changed=%v err=%v", changed, err)
	}
	attachTestPhoto(t, env, target.ID)

	viewerClient := loginMessageClient(t, env.database, env.server, viewer)
	targetClient := loginMessageClient(t, env.database, env.server, target)
	activityAdminClient := loginMessageClient(t, env.database, env.server, activityAdmin)
	pointsAdminClient := loginMessageClient(t, env.database, env.server, pointsAdmin)

	// ---------------------------------------------------------------------
	// Stage 1: session/login.
	// ---------------------------------------------------------------------
	anon := newWSClient(t, env.server.URL)
	resp := anon.get("/legacy/api/user/me")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("stage session: anonymous /legacy/api/user/me status = %d, want 401; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	resp = anon.get("/legacy/api/home")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("stage session: anonymous /legacy/api/home status = %d, want 401; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	resp = viewerClient.get("/legacy/api/user/me")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage session: /legacy/api/user/me status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var me struct {
		UserID   string `json:"user_id"`
		Nickname string `json:"nickname"`
		IDValid  bool   `json:"id_valid"`
	}
	legacyJSONDecode(t, resp, &me)
	if me.UserID != viewerLegacyID || me.Nickname != viewerNickname || !me.IDValid {
		t.Fatalf("stage session: /legacy/api/user/me = %+v, want user_id=%q nickname=%q id_valid=true",
			me, viewerLegacyID, viewerNickname)
	}
	resp = viewerClient.get("/legacy/api/home")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage session: /legacy/api/home status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var home struct {
		User struct {
			UserID string `json:"user_id"`
		} `json:"user"`
		CardsTotal int `json:"cards_total"`
	}
	legacyJSONDecode(t, resp, &home)
	if home.User.UserID != viewerLegacyID || home.CardsTotal < 1 {
		t.Fatalf("stage session: /legacy/api/home = %+v, want user_id=%q cards_total>=1",
			home, viewerLegacyID)
	}

	// ---------------------------------------------------------------------
	// Stage 2: cards.
	// ---------------------------------------------------------------------
	resp = viewerClient.get("/legacy/api/cards?limit=50&nickname=" + url.QueryEscape(targetNickname))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage cards: /legacy/api/cards status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var cardsResp struct {
		Cards []struct {
			OpenID   string   `json:"openid"`
			UserID   string   `json:"user_id"`
			Nickname string   `json:"nickname"`
			Gender   string   `json:"gender"`
			IsSelf   bool     `json:"is_self"`
			Liked    bool     `json:"liked"`
			Photos   []string `json:"photos"`
		} `json:"cards"`
		Total int `json:"total"`
	}
	legacyJSONDecode(t, resp, &cardsResp)
	if cardsResp.Total != 1 || len(cardsResp.Cards) != 1 {
		t.Fatalf("stage cards: target pool total=%d len=%d, want exactly 1 card",
			cardsResp.Total, len(cardsResp.Cards))
	}
	card := cardsResp.Cards[0]
	if card.IsSelf || card.OpenID != targetOpenID || card.UserID != targetLegacyID ||
		card.Nickname != targetNickname || card.Gender != "女性" || len(card.Photos) == 0 {
		t.Fatalf("stage cards: target card = %+v, want opposite-gender target with openid %q and photo",
			card, targetOpenID)
	}

	// ---------------------------------------------------------------------
	// Stage 3: like and mutual state.
	// ---------------------------------------------------------------------
	viewerCSRF := viewerClient.csrfCookie()
	targetCSRF := targetClient.csrfCookie()
	if viewerCSRF == "" || targetCSRF == "" {
		t.Fatalf("stage like: missing csrf cookie viewer=%q target=%q", viewerCSRF, targetCSRF)
	}
	likeMessage := "我很喜欢你的性格和兴趣"
	resp = viewerClient.postJSON("/legacy/api/like", viewerCSRF, map[string]any{
		"target_openid": card.OpenID,
		"like_type":     "匿名",
		"message":       likeMessage,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage like: anonymous like status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var likeResp struct {
		OK       bool `json:"ok"`
		Mutual   bool `json:"mutual"`
		AnonLeft int  `json:"anon_left"`
		Like     struct {
			ID       int64  `json:"id"`
			Status   string `json:"status"`
			LikeType string `json:"like_type"`
		} `json:"like"`
	}
	legacyJSONDecode(t, resp, &likeResp)
	if !likeResp.OK || likeResp.Mutual || likeResp.AnonLeft != 9 ||
		likeResp.Like.ID == 0 || likeResp.Like.Status != "单向喜欢" || likeResp.Like.LikeType != "匿名" {
		t.Fatalf("stage like: anonymous like = %+v, want ok, non-mutual, anon_left=9", likeResp)
	}
	resp = viewerClient.get("/legacy/api/likes/mine")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage like: /legacy/api/likes/mine status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var mineLikes struct {
		Likes []struct {
			OpenID   string `json:"openid"`
			Mutual   bool   `json:"mutual"`
			Active   bool   `json:"active"`
			LikeType string `json:"like_type"`
			Message  string `json:"message"`
		} `json:"likes"`
	}
	legacyJSONDecode(t, resp, &mineLikes)
	if len(mineLikes.Likes) != 1 || mineLikes.Likes[0].OpenID != targetOpenID ||
		mineLikes.Likes[0].Mutual || !mineLikes.Likes[0].Active ||
		mineLikes.Likes[0].LikeType != "匿名" || mineLikes.Likes[0].Message != likeMessage {
		t.Fatalf("stage like: viewer likes/mine = %+v, want one active anonymous like to target",
			mineLikes.Likes)
	}
	resp = targetClient.get("/legacy/api/likes/me")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage like: target /legacy/api/likes/me status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var targetLikes struct {
		LikedMe []struct {
			Nickname        string `json:"nickname"`
			Status          string `json:"status"`
			Mutual          bool   `json:"mutual"`
			Real            bool   `json:"real"`
			InitiatorOpenID string `json:"initiator_openid"`
		} `json:"liked_me"`
		Mutual []struct {
			Nickname        string `json:"nickname"`
			InitiatorOpenID string `json:"initiator_openid"`
			Mutual          bool   `json:"mutual"`
		} `json:"mutual"`
	}
	legacyJSONDecode(t, resp, &targetLikes)
	if len(targetLikes.LikedMe) != 1 || targetLikes.LikedMe[0].Nickname != "匿名用户" ||
		targetLikes.LikedMe[0].Status != "单向喜欢" || targetLikes.LikedMe[0].Mutual ||
		targetLikes.LikedMe[0].Real || targetLikes.LikedMe[0].InitiatorOpenID != "" ||
		len(targetLikes.Mutual) != 0 {
		t.Fatalf("stage like: target liked_me must stay anonymous and non-mutual, got %+v", targetLikes)
	}

	resp = targetClient.postJSON("/legacy/api/like", targetCSRF, map[string]any{
		"target_openid": viewerOpenID,
		"like_type":     "实名",
		"message":       "我也很喜欢你的性格和兴趣",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage like: reciprocal like status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var reciprocal struct {
		OK     bool `json:"ok"`
		Mutual bool `json:"mutual"`
		Like   struct {
			Status   string `json:"status"`
			LikeType string `json:"like_type"`
		} `json:"like"`
	}
	legacyJSONDecode(t, resp, &reciprocal)
	if !reciprocal.OK || !reciprocal.Mutual || reciprocal.Like.Status != "相互喜欢" ||
		reciprocal.Like.LikeType != "实名" {
		t.Fatalf("stage like: reciprocal like = %+v, want mutual 相互喜欢/实名", reciprocal)
	}

	resp = viewerClient.get("/legacy/api/likes/me")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage like: viewer /legacy/api/likes/me status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var viewerMutual struct {
		LikedMe []struct {
			Nickname string `json:"nickname"`
		} `json:"liked_me"`
		Mutual []struct {
			Nickname        string `json:"nickname"`
			Status          string `json:"status"`
			Mutual          bool   `json:"mutual"`
			InitiatorOpenID string `json:"initiator_openid"`
		} `json:"mutual"`
	}
	legacyJSONDecode(t, resp, &viewerMutual)
	if len(viewerMutual.Mutual) != 1 || len(viewerMutual.LikedMe) != 0 ||
		!viewerMutual.Mutual[0].Mutual || viewerMutual.Mutual[0].Nickname != targetNickname ||
		viewerMutual.Mutual[0].InitiatorOpenID != targetOpenID ||
		viewerMutual.Mutual[0].Status != "相互喜欢" {
		t.Fatalf("stage like: viewer mutual = %+v, want target %q in mutual list", viewerMutual, targetNickname)
	}
	resp = targetClient.get("/legacy/api/likes/me")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage like: target mutual status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	targetLikes = struct {
		LikedMe []struct {
			Nickname        string `json:"nickname"`
			Status          string `json:"status"`
			Mutual          bool   `json:"mutual"`
			Real            bool   `json:"real"`
			InitiatorOpenID string `json:"initiator_openid"`
		} `json:"liked_me"`
		Mutual []struct {
			Nickname        string `json:"nickname"`
			InitiatorOpenID string `json:"initiator_openid"`
			Mutual          bool   `json:"mutual"`
		} `json:"mutual"`
	}{}
	legacyJSONDecode(t, resp, &targetLikes)
	if len(targetLikes.Mutual) != 1 || len(targetLikes.LikedMe) != 0 ||
		!targetLikes.Mutual[0].Mutual || targetLikes.Mutual[0].Nickname != viewerNickname ||
		targetLikes.Mutual[0].InitiatorOpenID != viewerOpenID {
		t.Fatalf("stage like: target mutual = %+v, want viewer %q in mutual list", targetLikes, viewerNickname)
	}

	// ---------------------------------------------------------------------
	// Stage 4: messages thread and sent list.
	// ---------------------------------------------------------------------
	messageContent := "主链路留言内容-" + suffix
	resp = viewerClient.postJSON("/legacy/api/messages", viewerCSRF, map[string]any{
		"target_openid": targetOpenID,
		"content":       messageContent,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage message: create status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var createdMessage struct {
		OK bool  `json:"ok"`
		ID int64 `json:"id"`
	}
	legacyJSONDecode(t, resp, &createdMessage)
	if !createdMessage.OK || createdMessage.ID == 0 {
		t.Fatalf("stage message: create response = %+v, want ok with id", createdMessage)
	}
	messageID := strconv.FormatInt(createdMessage.ID, 10)
	resp = targetClient.get("/legacy/api/messages?target=" + url.QueryEscape(targetOpenID))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage message: target thread status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var thread struct {
		Messages []legacyThreadMessage `json:"messages"`
	}
	legacyJSONDecode(t, resp, &thread)
	if len(thread.Messages) != 1 {
		t.Fatalf("stage message: target thread has %d messages, want 1: %+v",
			len(thread.Messages), thread.Messages)
	}
	threadMessage := thread.Messages[0]
	if threadMessage.ID != messageID || threadMessage.Content != messageContent ||
		threadMessage.IsMine || !threadMessage.CanDelete ||
		threadMessage.AuthorOpenID != viewerOpenID || threadMessage.AuthorNickname != viewerNickname {
		t.Fatalf("stage message: target thread item = %+v, want viewer's message %q", threadMessage, messageContent)
	}
	resp = viewerClient.get("/legacy/api/messages/mine")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage message: /legacy/api/messages/mine status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var sentMessages struct {
		Messages []legacySentMessage `json:"messages"`
	}
	legacyJSONDecode(t, resp, &sentMessages)
	if len(sentMessages.Messages) != 1 ||
		sentMessages.Messages[0].ID != messageID ||
		sentMessages.Messages[0].Content != messageContent ||
		sentMessages.Messages[0].TargetOpenID != targetOpenID ||
		sentMessages.Messages[0].TargetNickname != targetNickname {
		t.Fatalf("stage message: viewer sent messages = %+v, want message to target %q",
			sentMessages.Messages, targetOpenID)
	}

	// ---------------------------------------------------------------------
	// Stage 5: activity creation, group mode, signup state.
	// ---------------------------------------------------------------------
	activityID, activityNo := createHTTPActivity(t, env, 0, false, "")
	adminCSRF := activityAdminClient.csrfCookie()
	if adminCSRF == "" {
		t.Fatal("stage activity: activity admin has no csrf cookie")
	}
	resp = profileJSONRequest(t, activityAdminClient, http.MethodPost,
		"/legacy/api/admin/activity/mode", adminCSRF, map[string]any{
			"activity_id": activityNo, "mode": "group",
		})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage activity: enable group mode status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var modeResp struct {
		OK           bool   `json:"ok"`
		Mode         string `json:"mode"`
		GroupFlag    string `json:"group_flag"`
		OnetooneFlag string `json:"onetoone_flag"`
		Changed      bool   `json:"changed"`
	}
	profileDecode(t, resp, &modeResp)
	if !modeResp.OK || modeResp.Mode != "group" || modeResp.GroupFlag != "是" ||
		modeResp.OnetooneFlag != "否" || !modeResp.Changed {
		t.Fatalf("stage activity: enable group mode = %+v, want group/是/否 changed", modeResp)
	}

	activityBase := "/legacy/api/activities/" + url.PathEscape(activityNo)
	resp = profileJSONRequest(t, viewerClient, http.MethodPost, activityBase+"/signup", viewerCSRF, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage activity: viewer signup status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var signupResp struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	profileDecode(t, resp, &signupResp)
	if !signupResp.OK || signupResp.Message != "报名成功" {
		t.Fatalf("stage activity: viewer signup = %+v, want ok/报名成功", signupResp)
	}
	resp = viewerClient.get(activityBase)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage activity: detail status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var detail struct {
		MySignup      bool     `json:"my_signup"`
		SignupStatus  string   `json:"signup_status"`
		CurrentSignup int      `json:"current_signup"`
		GroupFlag     string   `json:"group_flag"`
		SignupUsers   []string `json:"signup_users"`
	}
	profileDecode(t, resp, &detail)
	if !detail.MySignup || detail.SignupStatus != "已报名" || detail.CurrentSignup != 1 ||
		detail.GroupFlag != "是" || len(detail.SignupUsers) != 1 ||
		detail.SignupUsers[0] != viewerNickname {
		t.Fatalf("stage activity: signup detail = %+v, want viewer signed up in group-enabled activity", detail)
	}
	resp = profileJSONRequest(t, targetClient, http.MethodPost, activityBase+"/signup", targetCSRF, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage activity: target signup status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	signupResp = struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}{}
	profileDecode(t, resp, &signupResp)
	if !signupResp.OK || signupResp.Message != "报名成功" {
		t.Fatalf("stage activity: target signup = %+v, want ok/报名成功", signupResp)
	}
	for _, candidate := range extraFemales {
		matchingSignup(t, env, activityID, candidate.ID, "")
	}
	for _, candidate := range extraMales {
		matchingSignup(t, env, activityID, candidate.ID, "")
	}

	// ---------------------------------------------------------------------
	// Stage 6: group candidates/select, admin grouping, user result.
	// ---------------------------------------------------------------------
	resp = viewerClient.get(activityBase + "/group/candidates")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage group: viewer candidates status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var viewerCandidates struct {
		Candidates []struct {
			OpenID string `json:"openid"`
			Gender string `json:"gender"`
		} `json:"candidates"`
	}
	profileDecode(t, resp, &viewerCandidates)
	if len(viewerCandidates.Candidates) != 7 {
		t.Fatalf("stage group: viewer candidates = %d, want 7: %+v",
			len(viewerCandidates.Candidates), viewerCandidates.Candidates)
	}
	viewerChoices := make([]string, 0, 7)
	viewerSeen := map[string]bool{}
	for _, candidate := range viewerCandidates.Candidates {
		if candidate.Gender != "女性" || candidate.OpenID == "" || viewerSeen[candidate.OpenID] {
			t.Fatalf("stage group: invalid viewer candidate = %+v", candidate)
		}
		viewerSeen[candidate.OpenID] = true
		viewerChoices = append(viewerChoices, candidate.OpenID)
	}
	if !viewerSeen[targetOpenID] {
		t.Fatalf("stage group: viewer candidates missing target %q: %v", targetOpenID, viewerChoices)
	}
	resp = profileJSONRequest(t, viewerClient, http.MethodPost,
		activityBase+"/group/select", viewerCSRF, map[string]any{"choices": viewerChoices})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage group: viewer select status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var selectResp struct {
		OK      bool    `json:"ok"`
		Message string  `json:"message"`
		Choices []int64 `json:"choices"`
	}
	profileDecode(t, resp, &selectResp)
	if !selectResp.OK || selectResp.Message != "志愿提交成功" || len(selectResp.Choices) != 7 {
		t.Fatalf("stage group: viewer select = %+v, want ok with 7 choices", selectResp)
	}
	resp = viewerClient.get(activityBase + "/group/status")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage group: viewer status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var groupStatus struct {
		MySelected bool     `json:"my_selected"`
		MyChoices  []string `json:"my_choices"`
		Round      int      `json:"round"`
	}
	profileDecode(t, resp, &groupStatus)
	if !groupStatus.MySelected || len(groupStatus.MyChoices) != 7 || groupStatus.Round != 1 {
		t.Fatalf("stage group: viewer group status = %+v, want selected 7 choices in round 1", groupStatus)
	}

	resp = targetClient.get(activityBase + "/group/candidates")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage group: target candidates status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var targetCandidates struct {
		Candidates []struct {
			OpenID string `json:"openid"`
			Gender string `json:"gender"`
		} `json:"candidates"`
	}
	profileDecode(t, resp, &targetCandidates)
	if len(targetCandidates.Candidates) != 7 {
		t.Fatalf("stage group: target candidates = %d, want 7: %+v",
			len(targetCandidates.Candidates), targetCandidates.Candidates)
	}
	targetChoices := make([]string, 0, 7)
	targetSeen := map[string]bool{}
	for _, candidate := range targetCandidates.Candidates {
		if candidate.Gender != "男性" || candidate.OpenID == "" || targetSeen[candidate.OpenID] {
			t.Fatalf("stage group: invalid target candidate = %+v", candidate)
		}
		targetSeen[candidate.OpenID] = true
		targetChoices = append(targetChoices, candidate.OpenID)
	}
	if !targetSeen[viewerOpenID] {
		t.Fatalf("stage group: target candidates missing viewer %q: %v", viewerOpenID, targetChoices)
	}
	resp = profileJSONRequest(t, targetClient, http.MethodPost,
		activityBase+"/group/select", targetCSRF, map[string]any{"choices": targetChoices})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage group: target select status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	selectResp = struct {
		OK      bool    `json:"ok"`
		Message string  `json:"message"`
		Choices []int64 `json:"choices"`
	}{}
	profileDecode(t, resp, &selectResp)
	if !selectResp.OK || selectResp.Message != "志愿提交成功" || len(selectResp.Choices) != 7 {
		t.Fatalf("stage group: target select = %+v, want ok with 7 choices", selectResp)
	}
	resp = targetClient.get(activityBase + "/group/status")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage group: target group status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	groupStatus = struct {
		MySelected bool     `json:"my_selected"`
		MyChoices  []string `json:"my_choices"`
		Round      int      `json:"round"`
	}{}
	profileDecode(t, resp, &groupStatus)
	if !groupStatus.MySelected || len(groupStatus.MyChoices) != 7 || groupStatus.Round != 1 {
		t.Fatalf("stage group: target group status = %+v, want selected 7 choices in round 1", groupStatus)
	}

	resp = activityAdminClient.get("/api/admin/group/preview?activity_id=" +
		url.QueryEscape(activityNo) + "&male_per_group=1&female_per_group=1")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage group: admin preview status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var preview GroupPreviewView
	profileDecode(t, resp, &preview)
	if !preview.CanExecute || preview.ExpectedGroups != 1 ||
		preview.MaleCount != 1 || preview.FemaleCount != 1 || preview.ParticipantCount != 2 {
		t.Fatalf("stage group: admin preview = %+v, want runnable 1 group from 1 male + 1 female", preview)
	}
	resp = profileJSONRequest(t, activityAdminClient, http.MethodPost,
		"/api/admin/group/run", adminCSRF, map[string]any{
			"activity_id": activityNo, "round": 1,
			"male_per_group": 1, "female_per_group": 1,
		})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage group: admin run status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var runResp struct {
		OK     bool         `json:"ok"`
		Result GroupRunView `json:"result"`
	}
	profileDecode(t, resp, &runResp)
	if !runResp.OK || runResp.Result.Round != 1 || runResp.Result.GroupCount != 1 ||
		runResp.Result.ParticipantCount != 2 || len(runResp.Result.Groups) != 1 ||
		len(runResp.Result.Groups[0].Members) != 2 {
		t.Fatalf("stage group: admin run = %+v, want one group with 2 members", runResp)
	}
	runMembers := map[string]string{}
	for _, member := range runResp.Result.Groups[0].Members {
		runMembers[member.OpenID] = member.Gender
	}
	if runMembers[viewerOpenID] != "男性" || runMembers[targetOpenID] != "女性" {
		t.Fatalf("stage group: run group members = %+v, want viewer male + target female",
			runResp.Result.Groups[0].Members)
	}
	resp = viewerClient.get(activityBase + "/group/result")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage group: viewer result status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var groupResult struct {
		MyGroup int `json:"my_group"`
		Members []struct {
			OpenID   string `json:"openid"`
			Nickname string `json:"nickname"`
			UserID   string `json:"user_id"`
			Gender   string `json:"gender"`
		} `json:"members"`
		TotalGroups int   `json:"total_groups"`
		Round       int   `json:"round"`
		Rounds      []int `json:"rounds"`
	}
	profileDecode(t, resp, &groupResult)
	if groupResult.MyGroup <= 0 || groupResult.TotalGroups != 1 ||
		groupResult.Round != 1 || len(groupResult.Rounds) != 1 || groupResult.Rounds[0] != 1 ||
		len(groupResult.Members) != 2 {
		t.Fatalf("stage group: viewer result = %+v, want my_group>0, one group, round 1, 2 members",
			groupResult)
	}
	resultGenders := map[string]string{}
	for _, member := range groupResult.Members {
		if member.Nickname == "" || member.OpenID == "" {
			t.Fatalf("stage group: incomplete result member = %+v", member)
		}
		resultGenders[member.OpenID] = member.Gender
	}
	if resultGenders[viewerOpenID] != "男性" || resultGenders[targetOpenID] != "女性" {
		t.Fatalf("stage group: viewer result members = %+v, want viewer male + target female",
			groupResult.Members)
	}

	// ---------------------------------------------------------------------
	// Stage 7: points rules/balance/invite, admin adjust, redeem.
	// ---------------------------------------------------------------------
	type pointsRulesPayload struct {
		Items []struct {
			Item  string `json:"item"`
			Label string `json:"label"`
			Cost  int    `json:"cost"`
			Desc  string `json:"desc"`
		} `json:"items"`
		Config  map[string]any `json:"config"`
		Notes   []string       `json:"notes"`
		Balance int            `json:"balance"`
	}
	type pointsMePayload struct {
		Balance       int `json:"balance"`
		Earned        int `json:"earned"`
		Spent         int `json:"spent"`
		PendingPoints int `json:"pending_points"`
		PendingCount  int `json:"pending_count"`
		Entries       []struct {
			ID           int64  `json:"id"`
			Delta        int    `json:"delta"`
			BalanceAfter int    `json:"balance_after"`
			Kind         string `json:"kind"`
			KindLabel    string `json:"kind_label"`
			Reason       string `json:"reason"`
			RefType      string `json:"ref_type"`
		} `json:"entries"`
	}

	resp = viewerClient.get("/legacy/api/points/rules")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage points: rules status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var rules pointsRulesPayload
	legacyJSONDecode(t, resp, &rules)
	if len(rules.Items) != 4 || len(rules.Notes) == 0 ||
		rules.Config["invite_confirm_days"] == nil || rules.Balance != 0 {
		t.Fatalf("stage points: initial rules = %+v, want 4 items, notes, config and zero balance", rules)
	}
	realLikeCost := 0
	for _, item := range rules.Items {
		if item.Item == "real_like" {
			realLikeCost = item.Cost
		}
	}
	if realLikeCost != 20 {
		t.Fatalf("stage points: real_like cost = %d, want default 20; rules=%+v", realLikeCost, rules.Items)
	}

	resp = viewerClient.get("/legacy/api/points/me")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage points: initial me status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var pointsMe pointsMePayload
	legacyJSONDecode(t, resp, &pointsMe)
	if pointsMe.Balance != 0 || pointsMe.Earned != 0 || pointsMe.Spent != 0 || len(pointsMe.Entries) != 0 {
		t.Fatalf("stage points: initial points/me = %+v, want empty ledger", pointsMe)
	}

	resp = viewerClient.get("/legacy/api/points/invite")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage points: invite status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var inviteResp struct {
		InviterID   string `json:"inviter_id"`
		InviteCode  string `json:"invite_code"`
		RegisterURL string `json:"register_url"`
		Progress    struct {
			Total int `json:"total"`
		} `json:"progress"`
		List []any `json:"list"`
	}
	legacyJSONDecode(t, resp, &inviteResp)
	if inviteResp.InviterID != viewerLegacyID || inviteResp.InviteCode != viewerLegacyID ||
		!strings.Contains(inviteResp.RegisterURL, viewerLegacyID) ||
		inviteResp.Progress.Total != 0 || len(inviteResp.List) != 0 {
		t.Fatalf("stage points: invite = %+v, want inviter_id=%q and empty progress",
			inviteResp, viewerLegacyID)
	}

	pointsAdminCSRF := pointsAdminClient.csrfCookie()
	if pointsAdminCSRF == "" {
		t.Fatal("stage points: points admin has no csrf cookie")
	}
	const adjustPoints = 50
	adjustReason := "主链路测试调整-" + suffix
	resp = pointsAdminClient.postJSON("/legacy/api/admin/points/adjust", pointsAdminCSRF, map[string]any{
		"user_oid":    viewerLegacyID,
		"delta":       adjustPoints,
		"reason":      adjustReason,
		"request_key": "main-chain-adjust-" + suffix,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage points: admin adjust status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var adjustResp struct {
		OK        bool  `json:"ok"`
		Duplicate bool  `json:"duplicate"`
		Balance   int   `json:"balance"`
		EntryID   int64 `json:"entry_id"`
	}
	legacyJSONDecode(t, resp, &adjustResp)
	if !adjustResp.OK || adjustResp.Duplicate || adjustResp.Balance != adjustPoints || adjustResp.EntryID == 0 {
		t.Fatalf("stage points: admin adjust = %+v, want ok balance=%d and entry id", adjustResp, adjustPoints)
	}

	resp = viewerClient.get("/legacy/api/points/me")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage points: me after adjust status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	pointsMe = pointsMePayload{}
	legacyJSONDecode(t, resp, &pointsMe)
	if pointsMe.Balance != adjustPoints || pointsMe.Earned != adjustPoints || pointsMe.Spent != 0 ||
		len(pointsMe.Entries) != 1 || pointsMe.Entries[0].Delta != adjustPoints ||
		pointsMe.Entries[0].BalanceAfter != adjustPoints || pointsMe.Entries[0].Kind != "admin" ||
		pointsMe.Entries[0].KindLabel != "管理员调整" || pointsMe.Entries[0].Reason != adjustReason ||
		pointsMe.Entries[0].RefType != "manual" {
		t.Fatalf("stage points: me after adjust = %+v, want one admin ledger entry of %d", pointsMe, adjustPoints)
	}

	resp = viewerClient.postJSON("/legacy/api/points/redeem", viewerCSRF, map[string]any{
		"item":        "real_like",
		"request_key": "main-chain-redeem-" + suffix,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage points: redeem status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var redeemResp struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
		Balance int    `json:"balance"`
		Order   struct {
			ID     int64  `json:"id"`
			Item   string `json:"item"`
			Cost   int    `json:"cost"`
			Status string `json:"status"`
		} `json:"order"`
	}
	legacyJSONDecode(t, resp, &redeemResp)
	expectedBalance := adjustPoints - realLikeCost
	if !redeemResp.OK || redeemResp.Balance != expectedBalance ||
		redeemResp.Order.ID == 0 || redeemResp.Order.Item != "real_like" ||
		redeemResp.Order.Cost != realLikeCost || redeemResp.Order.Status != "active" {
		t.Fatalf("stage points: redeem = %+v, want real_like cost %d and balance %d",
			redeemResp, realLikeCost, expectedBalance)
	}

	resp = viewerClient.get("/legacy/api/points/redemptions")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage points: redemptions status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var redemptions struct {
		List []struct {
			ID     int64  `json:"id"`
			Item   string `json:"item"`
			Cost   int    `json:"cost"`
			Status string `json:"status"`
		} `json:"list"`
	}
	legacyJSONDecode(t, resp, &redemptions)
	if len(redemptions.List) != 1 || redemptions.List[0].Item != "real_like" ||
		redemptions.List[0].Cost != realLikeCost || redemptions.List[0].Status != "active" {
		t.Fatalf("stage points: redemptions = %+v, want one active real_like order", redemptions.List)
	}

	resp = viewerClient.get("/legacy/api/points/me")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage points: me after redeem status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	pointsMe = pointsMePayload{}
	legacyJSONDecode(t, resp, &pointsMe)
	if pointsMe.Balance != expectedBalance || pointsMe.Earned != adjustPoints ||
		pointsMe.Spent != realLikeCost || len(pointsMe.Entries) != 2 ||
		pointsMe.Entries[0].Delta != -realLikeCost ||
		pointsMe.Entries[0].BalanceAfter != expectedBalance ||
		pointsMe.Entries[0].Kind != "redeem" ||
		pointsMe.Entries[1].Delta != adjustPoints || pointsMe.Entries[1].Kind != "admin" {
		t.Fatalf("stage points: me after redeem = %+v, want redeem -%d then admin +%d entries",
			pointsMe, realLikeCost, adjustPoints)
	}

	// The chain ends on the rules/balance endpoint.
	resp = viewerClient.get("/legacy/api/points/rules")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stage points: final rules status = %d; body=%s",
			resp.StatusCode, readBody(t, resp))
	}
	var finalRules pointsRulesPayload
	legacyJSONDecode(t, resp, &finalRules)
	if finalRules.Balance != expectedBalance || len(finalRules.Items) != 4 ||
		len(finalRules.Notes) == 0 || finalRules.Config["invite_confirm_days"] == nil {
		t.Fatalf("stage points: final rules = %+v, want balance=%d with complete rules",
			finalRules, expectedBalance)
	}
}
