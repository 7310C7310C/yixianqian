package httpserver

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/7310C7310C/yixianqian/internal/auth"
	"github.com/7310C7310C/yixianqian/internal/db"
)

const maxFormBytes = 64 << 10

const (
	loginFailureThreshold = 5
	loginFailureWindow    = 15 * time.Minute
	loginLockDuration     = 5 * time.Minute
)

// handleLoginPage redirects the retired standalone login page to the landing
// page login dialog. Fixed query flags are preserved so old links such as
// /login?logged_out=1 and /login?next=/x keep working.
func (a *App) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := currentUser(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	q := url.Values{}
	q.Set("login", "1")
	if next := homeNext(r.URL.Query().Get("next")); next != "" {
		q.Set("next", next)
	}
	switch r.URL.Query().Get("logged_out") {
	case "1":
		q.Set("logged_out", "1")
	}
	switch r.URL.Query().Get("activated") {
	case "1":
		q.Set("activated", "1")
	}
	http.Redirect(w, r, "/?"+q.Encode(), http.StatusSeeOther)
}

// renderLogin re-renders the landing page with the login dialog open. code is
// a fixed key from homeLoginError; the phone is echoed only when it is ASCII
// digits/punctuation so the scan-safe landing page stays Han-free.
func (a *App) renderLogin(w http.ResponseWriter, r *http.Request, status int, code, phone, next string) {
	a.render(w, r, status, "home", PageData{
		Title:         publicHomeTitle,
		PageCSS:       "register.css",
		PublicLanding: true,
		LoginOpen:     true,
		LoginError:    code,
		Data:          homePageData{Phone: safePhoneEcho(phone), Next: homeNext(next)},
	})
}

func (a *App) handleLogin(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		a.renderLogin(w, r, http.StatusBadRequest, "bad_request", "", "")
		return
	}
	if !a.formCSRFValid(r) {
		a.renderLogin(w, r, http.StatusForbidden, "csrf", "", "")
		return
	}

	phoneRaw := r.PostFormValue("phone")
	password := r.PostFormValue("password")
	next := safeNext(r.PostFormValue("next"))
	phone := auth.NormalizePhone(phoneRaw)
	if phone == "" || password == "" {
		a.renderLogin(w, r, http.StatusBadRequest, "missing", phoneRaw, next)
		return
	}

	ip := clientIP(r)
	if ok, retry := a.loginIPLimiter.Allow("ip:" + ip); !ok {
		w.Header().Set("Retry-After", retryAfterSeconds(int(retry.Seconds())+1))
		a.renderLogin(w, r, http.StatusTooManyRequests, "rate", phoneRaw, next)
		return
	}
	if utf8.RuneCountInString(password) > auth.MaxPasswordLength {
		if !a.acquireHash(w, r) {
			return
		}
		auth.EqualizeTiming(password)
		a.releaseHash()
		a.renderLogin(w, r, http.StatusUnauthorized, "bad", phoneRaw, next)
		return
	}

	ctx := r.Context()
	user, err := a.db.GetUserByPhone(ctx, phone)
	if errors.Is(err, db.ErrNotFound) {
		if !a.acquireHash(w, r) {
			return
		}
		auth.EqualizeTiming(password)
		a.releaseHash()
		a.audit(r, nil, "auth.login.failed", "phone", auth.MaskPhone(phone),
			map[string]any{"reason": "unknown_account"})
		a.logger(r).Warn("login failed", "reason", "unknown_account", "phone", auth.MaskPhone(phone))
		a.renderLogin(w, r, http.StatusUnauthorized, "bad", phoneRaw, next)
		return
	}
	if err != nil {
		a.logger(r).Error("load user for login failed", "error", err)
		a.renderLogin(w, r, http.StatusInternalServerError, "server", phoneRaw, next)
		return
	}

	wasLocked := user.Locked(a.clock.Now())
	var lockRemaining time.Duration
	if wasLocked && user.LockedUntil != nil {
		lockRemaining = user.LockedUntil.Sub(a.clock.Now())
		if lockRemaining < 0 {
			lockRemaining = 0
		}
	}

	hash, err := a.db.GetPasswordHash(ctx, user.ID)
	if errors.Is(err, db.ErrNotFound) {
		if !a.acquireHash(w, r) {
			return
		}
		auth.EqualizeTiming(password)
		a.releaseHash()
		a.audit(r, &user.ID, "auth.login.failed", "user", strconv.FormatInt(user.ID, 10),
			map[string]any{"reason": "no_credential"})
		a.logger(r).Warn("login failed", "reason", "no_credential", "user_id", user.ID)
		a.renderLogin(w, r, http.StatusUnauthorized, "bad", phoneRaw, next)
		return
	}
	if err != nil {
		a.logger(r).Error("load credential failed", "error", err, "user_id", user.ID)
		a.renderLogin(w, r, http.StatusInternalServerError, "server", phoneRaw, next)
		return
	}

	if !a.acquireHash(w, r) {
		return
	}
	valid, err := auth.VerifyPassword(password, hash)
	a.releaseHash()
	if err != nil {
		a.logger(r).Error("verify password failed", "error", err, "user_id", user.ID)
		a.renderLogin(w, r, http.StatusInternalServerError, "server", phoneRaw, next)
		return
	}
	if !valid {
		// While a backoff window is active, do not extend it: otherwise an
		// attacker who knows the phone number can keep the victim locked
		// forever. A correct password above still signs in.
		if wasLocked {
			// Count attempts even while locked, but do not extend the lock.
			// A correct password never reaches this branch.
			if ok, retry := a.loginPhoneLimiter.Allow("phone:" + phone); !ok {
				w.Header().Set("Retry-After", retryAfterSeconds(int(retry.Seconds())+1))
				a.renderLogin(w, r, http.StatusTooManyRequests, "rate", phoneRaw, next)
				return
			}
			w.Header().Set("Retry-After", retryAfterSeconds(int(lockRemaining.Seconds())+1))
			a.audit(r, &user.ID, "auth.login.locked", "user", strconv.FormatInt(user.ID, 10),
				map[string]any{"reason": "lockout_active"})
			a.renderLogin(w, r, http.StatusTooManyRequests, "locked", phoneRaw, next)
			return
		}
		// 手机号维度只对“密码错误”计数；正确密码在上面直接通过。这样知道
		// 手机号的人不能靠持续错误尝试把受害者挡在门外。
		if ok, retry := a.loginPhoneLimiter.Allow("phone:" + phone); !ok {
			w.Header().Set("Retry-After", retryAfterSeconds(int(retry.Seconds())+1))
			a.renderLogin(w, r, http.StatusTooManyRequests, "rate", phoneRaw, next)
			return
		}
		count, lockedUntil, ferr := a.db.RecordFailedLogin(ctx, user.ID,
			loginFailureThreshold, loginLockDuration, loginFailureWindow)
		if ferr != nil {
			a.logger(r).Error("record failed login failed", "error", ferr, "user_id", user.ID)
		}
		a.audit(r, &user.ID, "auth.login.failed", "user", strconv.FormatInt(user.ID, 10),
			map[string]any{"reason": "bad_password", "failed_count": count})
		a.logger(r).Warn("login failed", "reason", "bad_password", "user_id", user.ID)
		if ferr == nil && lockedUntil != nil && lockedUntil.After(a.clock.Now()) {
			retry := int(lockedUntil.Sub(a.clock.Now()).Seconds()) + 1
			w.Header().Set("Retry-After", retryAfterSeconds(retry))
			a.renderLogin(w, r, http.StatusTooManyRequests, "locked", phoneRaw, next)
			return
		}
		a.renderLogin(w, r, http.StatusUnauthorized, "bad", phoneRaw, next)
		return
	}

	if user.Status != "active" {
		a.audit(r, &user.ID, "auth.login.failed", "user", strconv.FormatInt(user.ID, 10),
			map[string]any{"reason": "account_disabled"})
		a.logger(r).Warn("login rejected for disabled account", "user_id", user.ID)
		a.renderLogin(w, r, http.StatusUnauthorized, "bad", phoneRaw, next)
		return
	}

	mustChange, tempExpiresAt, err := a.db.GetCredentialState(ctx, user.ID)
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		a.logger(r).Error("load credential state failed", "error", err, "user_id", user.ID)
		a.renderLogin(w, r, http.StatusInternalServerError, "server", phoneRaw, next)
		return
	}
	if mustChange && tempExpiresAt != nil && !tempExpiresAt.After(a.clock.Now()) {
		a.audit(r, &user.ID, "auth.login.failed", "user", strconv.FormatInt(user.ID, 10),
			map[string]any{"reason": "temp_password_expired"})
		a.renderLogin(w, r, http.StatusUnauthorized, "temp_expired", phoneRaw, next)
		return
	}

	if err := a.db.ResetLoginFailures(ctx, user.ID); err != nil {
		a.logger(r).Error("reset login failures failed", "error", err, "user_id", user.ID)
	}
	if sess, ok := currentSession(r); ok {
		if err := a.db.RevokeSessionByID(ctx, sess.ID); err != nil {
			a.logger(r).Warn("revoke previous session failed", "error", err)
		}
	}

	raw, tokenHash, err := auth.NewToken()
	if err != nil {
		a.logger(r).Error("create session token failed", "error", err)
		a.renderLogin(w, r, http.StatusInternalServerError, "server", phoneRaw, next)
		return
	}
	session, err := a.db.CreateSession(ctx, user.ID, tokenHash, a.cfg.SessionTTL, ip, r.UserAgent())
	if err != nil {
		a.logger(r).Error("create session failed", "error", err, "user_id", user.ID)
		a.renderLogin(w, r, http.StatusInternalServerError, "server", phoneRaw, next)
		return
	}
	a.setSessionCookie(w, raw, session.ExpiresAt)
	a.rotateCSRF(w, r)
	a.audit(r, &user.ID, "auth.login.success", "user", strconv.FormatInt(user.ID, 10),
		map[string]any{"via": "password"})
	a.logger(r).Info("login succeeded", "user_id", user.ID)
	if state, err := a.db.GetRegistrationState(ctx, user.ID); err == nil &&
		state.RegisteredAt != nil {
		switch state.AccountStatus {
		case "pending", "rejected", "left":
			next = "/register/done"
		}
	}
	if mustChange {
		next = "/password?required=1"
	}
	if next == "" {
		next = "/"
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil || !a.formCSRFValid(r) {
		a.renderError(w, r, http.StatusForbidden, "操作被拒绝", "表单已过期，请重新整理后再试。")
		return
	}
	if sess, ok := currentSession(r); ok {
		if err := a.db.RevokeSessionByID(r.Context(), sess.ID); err != nil {
			a.logger(r).Error("revoke session on logout failed", "error", err)
		}
	}
	if user, ok := currentUser(r); ok {
		a.audit(r, &user.ID, "auth.logout", "user", strconv.FormatInt(user.ID, 10), nil)
	}
	a.clearSessionCookie(w)
	a.clearCSRFCookie(w)
	http.Redirect(w, r, "/?login=1&logged_out=1", http.StatusSeeOther)
}

func (a *App) handleActivatePage(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	if token == "" {
		a.renderPublicError(w, r, http.StatusBadRequest, publicErrorActivateMissing)
		return
	}
	a.renderActivate(w, r, http.StatusOK, token, "")
}

func (a *App) renderActivate(w http.ResponseWriter, r *http.Request, status int, token, message string) {
	at, err := a.db.GetActivationToken(r.Context(), auth.HashToken(token))
	if errors.Is(err, db.ErrInvalidActivation) {
		a.renderPublicError(w, r, http.StatusBadRequest, publicErrorActivateInvalid)
		return
	}
	if err != nil {
		a.logger(r).Error("load activation token failed", "error", err)
		a.renderError(w, r, http.StatusInternalServerError, "系统暂时无法处理", "请稍后再试。")
		return
	}
	if !at.Valid {
		if at.ConsumedAt != nil {
			a.renderPublicError(w, r, http.StatusGone, publicErrorActivateUsed)
		} else {
			a.renderPublicError(w, r, http.StatusGone, publicErrorActivateExpired)
		}
		return
	}
	if at.UserID != nil {
		has, err := a.db.HasCredential(r.Context(), *at.UserID)
		if err != nil {
			a.logger(r).Error("check credential failed", "error", err)
			a.renderError(w, r, http.StatusInternalServerError, "系统暂时无法处理", "请稍后再试。")
			return
		}
		if has {
			a.renderPublicError(w, r, http.StatusGone, publicErrorActivateAlready)
			return
		}
	}
	a.render(w, r, status, "activate", PageData{
		Title:    "设定密码",
		Error:    message,
		ScanSafe: true,
		CopyPage: "activate",
		Data: activatePageData{
			NameHTML: asciiEntityText(at.Name),
			Token:    token,
			Phone:    auth.MaskPhone(at.Phone),
		},
	})
}

// Public GET error page copy codes. The Chinese heading/message live in
// public-copy.js (\uXXXX) and are injected by data-error-code; only the
// <title> may carry Chinese server-side.
const (
	publicErrorActivateMissing = "activate_missing"
	publicErrorActivateInvalid = "activate_invalid"
	publicErrorActivateUsed    = "activate_used"
	publicErrorActivateExpired = "activate_expired"
	publicErrorActivateAlready = "activate_already"
	publicErrorPasswordNoCred  = "password_no_credential"
)

var publicErrorTitles = map[string]string{
	publicErrorActivateMissing: "启用链接不完整",
	publicErrorActivateInvalid: "启用链接无效",
	publicErrorActivateUsed:    "启用链接已使用",
	publicErrorActivateExpired: "启用链接已过期",
	publicErrorActivateAlready: "账号已启用",
	publicErrorPasswordNoCred:  "尚未设定密码",
}

// publicErrorData carries the error code used by public-copy.js to inject the
// right Chinese copy on the scan-safe public error page.
type publicErrorData struct {
	Code string
}

// renderPublicError renders the scan-safe error page for public GET failures
// (activation/password). Status codes and previously set headers (Retry-After,
// X-Error-Code, ...) are preserved; the layout loads only ASCII CSS/JS and the
// Chinese copy is injected by public-copy.js. Admin/authenticated error pages
// keep using renderError.
func (a *App) renderPublicError(w http.ResponseWriter, r *http.Request, status int, code string) {
	title := publicErrorTitles[code]
	if title == "" {
		title = "无法完成操作"
	}
	a.render(w, r, status, "public_error", PageData{
		Title:     title,
		ScanSafe:  true,
		CopyPage:  "public_error",
		ErrorCode: code,
		Data:      publicErrorData{Code: code},
	})
}

// activatePageData carries the activation page copy inputs. NameHTML is the
// account name rendered with ASCII-only HTML numeric references (see
// asciiEntityText): the page body must stay Han-free while still showing the
// name to the token holder.
type activatePageData struct {
	NameHTML template.HTML
	Token    string
	Phone    string
}

func (a *App) handleActivate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		a.renderError(w, r, http.StatusBadRequest, "启用失败", "表单格式不正确，请重新整理后再试。")
		return
	}
	if !a.formCSRFValid(r) {
		a.renderError(w, r, http.StatusForbidden, "操作被拒绝", "表单已过期，请重新整理后再试。")
		return
	}

	token := r.PostFormValue("token")
	password := r.PostFormValue("password")
	confirm := r.PostFormValue("password_confirm")
	if token == "" {
		a.renderError(w, r, http.StatusBadRequest, "启用链接不完整", "请使用管理员提供的完整启用链接。")
		return
	}
	if password != confirm {
		a.renderActivate(w, r, http.StatusBadRequest, token, "两次输入的密码不一致。")
		return
	}
	if err := auth.ValidatePassword(password); err != nil {
		a.renderActivate(w, r, http.StatusBadRequest, token, passwordPolicyMessage(err))
		return
	}

	ip := clientIP(r)
	if ok, retry := a.activationLimiter.Allow("activate:" + ip); !ok {
		w.Header().Set("Retry-After", retryAfterSeconds(int(retry.Seconds())+1))
		a.renderError(w, r, http.StatusTooManyRequests, "尝试次数过多", "请稍后再试。")
		return
	}

	// Validate the token before spending Argon2 memory/CPU. Otherwise an
	// attacker can force a 64 MiB hash for every bogus activation request.
	tokenHash := auth.HashToken(token)
	at, err := a.db.GetActivationToken(r.Context(), tokenHash)
	if errors.Is(err, db.ErrInvalidActivation) {
		a.renderError(w, r, http.StatusGone, "启用链接无效或已过期", "请向管理员索取新的启用链接。")
		return
	}
	if err != nil {
		a.logger(r).Error("load activation token failed", "error", err)
		a.renderError(w, r, http.StatusInternalServerError, "系统暂时无法处理", "请稍后再试。")
		return
	}
	if !at.Valid {
		a.renderError(w, r, http.StatusGone, "启用链接无效或已过期", "请向管理员索取新的启用链接。")
		return
	}
	if at.UserID != nil {
		has, err := a.db.HasCredential(r.Context(), *at.UserID)
		if err != nil {
			a.logger(r).Error("check credential failed", "error", err)
			a.renderError(w, r, http.StatusInternalServerError, "系统暂时无法处理", "请稍后再试。")
			return
		}
		if has {
			a.renderError(w, r, http.StatusConflict, "账号已启用", "此账号已设定密码，请直接登录。")
			return
		}
	}

	if !a.acquireHash(w, r) {
		return
	}
	hash, err := auth.HashPassword(password)
	a.releaseHash()
	if err != nil {
		a.logger(r).Error("hash password failed", "error", err)
		a.renderError(w, r, http.StatusInternalServerError, "系统暂时无法处理", "请稍后再试。")
		return
	}

	user, err := a.db.ActivateUser(r.Context(), db.ActivateParams{
		TokenHash:    tokenHash,
		PasswordHash: hash,
		IP:           ip,
		UserAgent:    r.UserAgent(),
	})
	switch {
	case errors.Is(err, db.ErrInvalidActivation):
		a.renderError(w, r, http.StatusGone, "启用链接无效或已过期", "请向管理员索取新的启用链接。")
		return
	case errors.Is(err, db.ErrAlreadyActivated):
		a.renderError(w, r, http.StatusConflict, "账号已启用", "此账号已设定密码，请直接登录。")
		return
	case errors.Is(err, db.ErrAccountDisabled):
		a.renderError(w, r, http.StatusForbidden, "账号已停用", "请联络管理员。")
		return
	case errors.Is(err, db.ErrPhoneConflict):
		a.renderError(w, r, http.StatusConflict, "手机号码已被使用", "请联络管理员处理。")
		return
	case err != nil:
		a.logger(r).Error("activate user failed", "error", err)
		a.renderError(w, r, http.StatusInternalServerError, "系统暂时无法处理", "请稍后再试。")
		return
	}

	raw, tokenHash, err := auth.NewToken()
	if err != nil {
		a.logger(r).Error("create activation session token failed", "error", err)
		http.Redirect(w, r, "/?login=1&activated=1", http.StatusSeeOther)
		return
	}
	session, err := a.db.CreateSession(r.Context(), user.ID, tokenHash, a.cfg.SessionTTL, ip, r.UserAgent())
	if err != nil {
		a.logger(r).Error("create activation session failed", "error", err, "user_id", user.ID)
		http.Redirect(w, r, "/?login=1&activated=1", http.StatusSeeOther)
		return
	}
	a.setSessionCookie(w, raw, session.ExpiresAt)
	a.rotateCSRF(w, r)
	a.audit(r, &user.ID, "auth.login.success", "user", strconv.FormatInt(user.ID, 10),
		map[string]any{"via": "activation"})
	a.logger(r).Info("activation succeeded", "user_id", user.ID)
	http.Redirect(w, r, "/?activated=1", http.StatusSeeOther)
}

func passwordPolicyMessage(err error) string {
	switch {
	case errors.Is(err, auth.ErrPasswordTooShort):
		return fmt.Sprintf("密码至少需要 %d 个字元。", auth.MinPasswordLength)
	case errors.Is(err, auth.ErrPasswordTooLong):
		return fmt.Sprintf("密码最多 %d 个字元。", auth.MaxPasswordLength)
	case errors.Is(err, auth.ErrPasswordInvalid):
		return "密码含有不允许的控制字元。"
	case errors.Is(err, auth.ErrPasswordWeak):
		return "密码太常见或太有规律，请换一个。"
	default:
		return "密码不符合规则。"
	}
}

// audit writes an append-only audit row without blocking forever on a broken
// database. Errors are logged with the action name only.
func (a *App) audit(r *http.Request, actor *int64, action, targetType, targetID string, meta map[string]any) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
	defer cancel()
	err := a.db.InsertAudit(ctx, db.AuditEntry{
		ActorUserID: actor,
		Action:      action,
		TargetType:  targetType,
		TargetID:    targetID,
		IP:          clientIP(r),
		UserAgent:   r.UserAgent(),
		Metadata:    meta,
	})
	if err != nil {
		a.logger(r).Error("audit write failed", "action", action, "error", err)
	}
}

// isEmbeddedAdminRequest reports whether the browser is navigating inside the
// admin iframe. Newer browsers send Sec-Fetch-Dest; the SPA's first load adds
// embed=1, which covers older browsers for the entry navigation.
func isEmbeddedAdminRequest(r *http.Request) bool {
	return r.Header.Get("Sec-Fetch-Dest") == "iframe" || r.URL.Query().Get("embed") == "1"
}

// requireUserHTML redirects anonymous visitors to the login page. Admin pages
// are reached through the SPA iframe, where /login is blocked by
// frame-ancestors 'none'; those requests get an admin-styled session error
// with an explicit re-login link instead of a blank iframe.
func (a *App) requireUserHTML(w http.ResponseWriter, r *http.Request) (db.User, bool) {
	u, ok := currentUser(r)
	if ok {
		return u, true
	}
	// 管理台只在同源 iframe 内使用；但 iframe 内跳 /login 会被
	// frame-ancestors 'none' 拒绝，留下空白 overlay。iframe 请求（含缺 cookie
	// 或会话过期/被撤销）都渲染管理台错误页并提供 Relogin 链接；
	// ?embed=1 但无 Sec-Fetch-Dest 的旧客户端仅在带失效 cookie 时渲染，
	// 顶层/CLI 无 cookie 请求仍保持 303 登录跳转语义。
	if isAdminPagePath(r.URL.Path) {
		_, cookieErr := r.Cookie(a.cfg.SessionCookieName)
		hasCookie := cookieErr == nil && a.cfg.SessionCookieName != ""
		if r.Header.Get("Sec-Fetch-Dest") == "iframe" || (isEmbeddedAdminRequest(r) && hasCookie) {
			title, message := "需要登录", "请先登录后再打开管理台。"
			if hasCookie {
				title, message = "登录已过期", "登录状态已失效，请重新登录后再打开管理台。"
			}
			a.renderAdminError(w, r, http.StatusUnauthorized, title, message)
			return db.User{}, false
		}
	}
	next := "/"
	if r.Method == http.MethodGet {
		if uri := r.URL.RequestURI(); uri != "" && uri != "/" {
			next = uri
		}
	}
	dest := "/?login=1"
	if next != "/" {
		dest += "&next=" + url.QueryEscape(next)
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
	return db.User{}, false
}

func (a *App) requireUserAPI(w http.ResponseWriter, r *http.Request) (db.User, bool) {
	u, ok := currentUser(r)
	if !ok {
		writeAPIError(w, http.StatusUnauthorized, "authentication_required", "请先登录。")
		return db.User{}, false
	}
	return u, true
}
