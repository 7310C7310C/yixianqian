package httpserver

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/7310C7310C/yixianqian/internal/config"
)

type observerCardsPayload struct {
	Cards []struct {
		Nickname string `json:"nickname"`
		Gender   string `json:"gender"`
	} `json:"cards"`
}

func setViewRoleCookie(t *testing.T, client *wsClient, value string) {
	t.Helper()
	base, err := url.Parse(client.base)
	if err != nil {
		t.Fatal(err)
	}
	client.jar.SetCookies(base, []*http.Cookie{{
		Name: "yxq_view_role", Value: value, Path: "/",
	}})
}

// TestIntegrationObserverViewRoleRequiresObserverEnabled 可证伪断言：
// 未启用 observer_enabled 的普通用户带 yxq_view_role=observer cookie 时，
// /legacy/api/cards 与 /legacy/api/cards/overview 仍按普通用户性别过滤，
// 且读缓存键不得写入 observer 角色；真正启用 observer 的账号仍得到全性别行为。
func TestIntegrationObserverViewRoleRequiresObserverEnabled(t *testing.T) {
	env := setupActivitiesHTTPEnv(t, func(cfg *config.Config) {
		cfg.ReadCacheEnabled = true
		cfg.ReadCacheTTL = 10 * time.Second
		cfg.ReadCacheItems = 128
		cfg.ReadCacheBytes = 4 << 20
	})
	suffix := randomHTTPDigits(t, 8)
	prefix := "视角目标" + suffix
	viewer, viewerClient := authzUser(t, env, "U-VIEWR-"+suffix, "视角本人"+suffix, "男性", "active", "user")
	maleTarget, _ := authzUser(t, env, "U-VIEWM-"+suffix, prefix+"男", "男性", "active", "user")
	femaleTarget, _ := authzUser(t, env, "U-VIEWF-"+suffix, prefix+"女", "女性", "active", "user")
	cleanupHTTPUsers(t, env, viewer.ID, maleTarget.ID, femaleTarget.ID)
	createAuthzPhoto(t, env, maleTarget.ID)
	createAuthzPhoto(t, env, femaleTarget.ID)

	countGenders := func(client *wsClient) (hasMale, hasFemale bool) {
		t.Helper()
		resp := client.get("/legacy/api/cards?limit=50&gender=" + url.QueryEscape("男性") +
			"&nickname=" + url.QueryEscape(prefix))
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("cards status=%d body=%s", resp.StatusCode, body)
		}
		var payload observerCardsPayload
		if err := json.Unmarshal([]byte(body), &payload); err != nil {
			t.Fatalf("decode cards: %v", err)
		}
		for _, card := range payload.Cards {
			switch card.Nickname {
			case prefix + "男":
				hasMale = true
			case prefix + "女":
				hasFemale = true
			}
		}
		return hasMale, hasFemale
	}
	countOverview := func(client *wsClient) (hasMale, hasFemale bool) {
		t.Helper()
		page := readCardOverview(t, client, "?limit=60&gender="+url.QueryEscape("男性")+
			"&nickname="+url.QueryEscape(prefix))
		for _, item := range page.Items {
			switch item.Nickname {
			case prefix + "男":
				hasMale = true
			case prefix + "女":
				hasFemale = true
			}
		}
		return hasMale, hasFemale
	}
	cacheHasObserverKey := func(kind string) bool {
		t.Helper()
		cache := env.app.readCache
		if cache == nil {
			t.Fatal("read cache unexpectedly disabled")
		}
		prefixKey := strconv.FormatInt(viewer.ID, 10) + "|" + kind + "|observer|"
		cache.mu.Lock()
		defer cache.mu.Unlock()
		for key := range cache.entries {
			if strings.HasPrefix(key, prefixKey) {
				return true
			}
		}
		return false
	}

	// 1) 普通用户伪造 observer cookie：不得获得同性别浏览，也不得污染 observer 缓存键。
	setViewRoleCookie(t, viewerClient, "observer")
	if male, female := countGenders(viewerClient); male || !female {
		t.Fatalf("forged cookie cards: male=%v female=%v, want female only", male, female)
	}
	if cacheHasObserverKey("cards") {
		t.Fatal("forged cookie wrote an observer cache entry for a non-observer account")
	}
	if male, female := countOverview(viewerClient); male || !female {
		t.Fatalf("forged cookie overview: male=%v female=%v, want female only", male, female)
	}

	// 2) 真正启用 observer 后，cookie 视角恢复：可选男性、默认全性别。
	if _, err := env.pool.Exec(env.ctx, `UPDATE users SET observer_enabled = true WHERE id = $1`, viewer.ID); err != nil {
		t.Fatalf("enable observer: %v", err)
	}
	if male, female := countGenders(viewerClient); !male || female {
		t.Fatalf("observer cards gender=男性: male=%v female=%v, want male only", male, female)
	}
	if !cacheHasObserverKey("cards") {
		t.Fatal("observer view should cache under the observer role key")
	}
	if male, female := countOverview(viewerClient); !male || female {
		t.Fatalf("observer overview gender=男性: male=%v female=%v, want male only", male, female)
	}
	// 去掉 cookie 回到普通用户视角：仍只看到异性，且 user 缓存键未被 observer 数据污染。
	setViewRoleCookie(t, viewerClient, "")
	if male, female := countGenders(viewerClient); male || !female {
		t.Fatalf("observer-enabled user view cards: male=%v female=%v, want female only", male, female)
	}
	// 默认（不指定 gender）的 observer 全览同时包含两种性别。
	setViewRoleCookie(t, viewerClient, "observer")
	page := readCardOverview(t, viewerClient, "?limit=60&nickname="+url.QueryEscape(prefix))
	var allMale, allFemale bool
	for _, item := range page.Items {
		switch item.Nickname {
		case prefix + "男":
			allMale = true
		case prefix + "女":
			allFemale = true
		}
	}
	if !allMale || !allFemale {
		t.Fatalf("observer overview should include both genders: male=%v female=%v", allMale, allFemale)
	}
}
