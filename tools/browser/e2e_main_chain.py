#!/usr/bin/env python3
r"""用户端主链路 UI 冒烟（Playwright，单视口 390x844）。

在已部署 staging 上用真实浏览器按顺序走：

1. 登录/启动：cookie 打开 /，__YXQ_AUTHENTICATED__/__YXQ_APP_MOUNTED__、
   bootLoading=false、#boot-skeleton 移除、底栏与牵线页可见；/legacy/api/user/me 200。
2. 卡片：牌堆首卡/计数/资料分区；再点一次「牵线」进入全览并返回。
3. 喜欢/点赞：定位非本人且未喜欢的卡；打开喜欢弹窗校验 10 字以上附言提示但
   不发（E2E_SEND_LIKE=1 且匿名额度>0 时可选发送一条匿名喜欢）；点赞实际点击
   切换并取消，恢复初始状态（额度用完/已赞时只验证提示与状态）。
4. 留言：当前卡「留言」tab 输入唯一时间戳文本→发送→等待服务端真实 id（非乐观）
   →只读接口复核落库→「消息→留言→我发出的」UI 可见（不清理，PM 允许测试数据）。
5. 活动：活动 tab 列表、我的→我的活动、活动详情；核对 /activities 与
   /activities/mine，断言详情字段与分组入口区域。
6. 分组志愿/结果：账号有已报名且 group_flag=是 的活动时，UI 进入志愿选择页，
   验证候选名单/已选/底部栏/次序托盘并做一次选中→取消（净状态不变，不提交）；
   有已完成分组时从 UI 进入结果页断言组号与成员。没有相关 staging 数据时记
   SKIP（原 NOTE），只核对 API 字段（group_flag/group_status/my_choice_count）与页面入口区域。
7. 麦穗：我的→我的麦穗，断言余额/累计/明细或空态；打开规则说明、兑换面板
   （只查看不兑换）、兑换记录、邀请好友弹窗并关闭；只读接口核对 points/me、
   rules。

UI 与 setup 边界：
- 页面导航、tab/按钮点击、弹窗/面板、留言发送、点赞切换全部走真实 UI。
- page.evaluate/fetch 仅用于只读发现/核对（/legacy/api/... GET）；不报名活动、
  不提交志愿、不兑换麦穗、不改资料密码、不删除留言。
- 写操作只有：发送一条带时间戳的卡片留言；点赞切换后恢复；以及显式设置
  E2E_SEND_LIKE=1 时发送一条匿名喜欢。测试留言清理留待 staging 数据策略处理。
- 缺少活动/分组/结果数据时不会绕过 UI 造假，而是明确记 SKIP 并核对 API/入口区域。
- 汇总显式列出 SKIP 项；E2E_STRICT=1 或 --strict 时存在 SKIP 返回退出码 3，默认仍 0。

用法（server1 staging）：
    BASE_URL=http://127.0.0.1:8093 \
    SESSION_COOKIE_FILE=/tmp/yxq-smoke-cookie \
    python3 tools/browser/e2e_main_chain.py

其他环境：
    BASE_URL=https://next.nantou.love SESSION_COOKIE=<yxq_session 原始值> \
      SHOT_DIR=/tmp/opencode/e2e-main-chain \
      python3 tools/browser/e2e_main_chain.py

可选环境变量：
    BASE_URL                     默认 http://127.0.0.1:8093
    SESSION_COOKIE / SESSION_COOKIE_FILE  二选一；cookie 原始值，勿写入日志
    SHOT_DIR                     默认 /tmp/opencode/e2e-main-chain
    E2E_ACTIVITY_ID              指定优先验证的活动 record_id/activity_id
    E2E_SEND_LIKE=1              允许真正发送匿名喜欢（默认只开弹窗校验）
    E2E_DEVICE_SCALE_FACTOR      默认 2
    E2E_STRICT=1 / --strict      有 SKIP 时退出码 3（默认退出码 0 且输出 SKIP 列表）
退出码：0 阶段通过（可能含 SKIP）；1 阶段失败；3 严格模式下存在 SKIP。
不放进 make ci；不修改任何产品代码。
"""

from __future__ import annotations

import json
import os
import re
import sys
import time
from pathlib import Path
from urllib.parse import quote, urlparse

try:
    from playwright.sync_api import Error as PlaywrightError
    from playwright.sync_api import TimeoutError as PlaywrightTimeoutError
    from playwright.sync_api import sync_playwright
except ImportError:  # pragma: no cover - environment guard
    sys.exit("需要 playwright：pip install playwright && python3 -m playwright install chromium")

sys.path.insert(0, str(Path(__file__).resolve().parent))
from guide_guard import click as guide_click  # noqa: E402
from guide_guard import dismiss_guides as _dismiss_guides  # noqa: E402

VIEWPORT = {"width": 390, "height": 844}
DEFAULT_BASE = "http://127.0.0.1:8093"
BASE = os.environ.get("BASE_URL", "").strip().rstrip("/") or DEFAULT_BASE
SHOT_DIR = Path(os.environ.get("SHOT_DIR", "/tmp/opencode/e2e-main-chain"))
ENDED_STATUS = ("已结束", "已取消")
PRESENT_ATTENDANCE = ("按时", "迟到")
# 与 user_reported_bugs_20261027.py 同口径：staging SSE/静态探测噪声不算 console error。
IGNORED_CONSOLE = (
    "notifications/stream",
    "Failed to load resource",
    "net::ERR",
    "401",
    "403",
    "favicon",
    "ResizeObserver",
)
INIT_SCRIPT = """
try {
  localStorage.setItem('yxq_swipe_guide_v1', '1');
  localStorage.setItem('yxq_self_card_guide_v1', '1');
  localStorage.setItem('yxq_update_notes_v1', '1');
  sessionStorage.setItem('yxq_activity_promo_v1', '1');
} catch (e) {}
"""


class StageFailure(AssertionError):
    pass


SKIPS: list[str] = []


def skip_note(msg: str) -> None:
    """记录一条因缺数据/服务未就绪而跳过的验证，并在汇总显式列出。"""
    SKIPS.append(msg)
    print(f"  SKIP: {msg}", flush=True)


def check(cond: bool, msg: str) -> None:
    if not cond:
        raise StageFailure(msg)


def resolve_cookie() -> str:
    cookie = os.environ.get("SESSION_COOKIE", "").strip()
    if not cookie:
        cookie_file = os.environ.get("SESSION_COOKIE_FILE", "").strip()
        if cookie_file:
            try:
                cookie = Path(cookie_file).read_text(encoding="utf-8").strip()
            except OSError as exc:
                sys.exit(f"无法读取 SESSION_COOKIE_FILE：{exc}")
    if cookie.startswith("yxq_session="):
        cookie = cookie[len("yxq_session="):].strip()
    if not cookie:
        sys.exit("缺少 SESSION_COOKIE 或 SESSION_COOKIE_FILE")
    return cookie


def shot(page, name: str) -> None:
    try:
        SHOT_DIR.mkdir(parents=True, exist_ok=True)
        page.screenshot(path=str(SHOT_DIR / f"{name}.png"), full_page=False)
    except Exception:  # noqa: BLE001 - 截图失败不影响断言
        pass


def page_debug(page) -> dict:
    """失败诊断：当前页面/弹层/加载态，绝不包含 cookie 或输入内容。"""
    try:
        return page.evaluate(
            """() => {
              const p = window.yxqRootProxy || {};
              const isVis = (el) => {
                if (!el) return false;
                const r = el.getBoundingClientRect();
                const s = getComputedStyle(el);
                return r.width > 0 && r.height > 0 && s.display !== 'none' && s.visibility !== 'hidden';
              };
              const overlays = [];
              document.querySelectorAll('.van-dialog, .van-popup').forEach((el) => {
                if (!isVis(el)) return;
                const cls = (typeof el.className === 'string' ? el.className : '').split(' ').slice(0, 2).join('.');
                const text = (el.innerText || '').replace(/\\s+/g, ' ').trim().slice(0, 36);
                overlays.push(cls + ':' + text);
              });
              return {
                url: location.pathname + location.search + location.hash,
                auth: window.__YXQ_AUTHENTICATED__ === true,
                mounted: window.__YXQ_APP_MOUNTED__ === true,
                page: p.page || null,
                bootLoading: p.bootLoading === true,
                busy: p.pageBusy === true,
                loadingCards: p.loadingCards === true,
                cards: Array.isArray(p.cards) ? p.cards.length : null,
                cardTab: p.cardTab || null,
                msgSending: p.msgSending === true,
                overlays: overlays.slice(0, 4)
              };
            }"""
        )
    except Exception as exc:  # noqa: BLE001
        return {"debugError": str(exc)}


class Probe:
    def __init__(self, page):
        self.errors: list[str] = []
        page.on("pageerror", self._on_pageerror)
        page.on("console", self._on_console)

    def _on_console(self, msg) -> None:
        if msg.type != "error":
            return
        text = msg.text or ""
        try:
            url = (msg.location or {}).get("url", "")
        except Exception:  # noqa: BLE001
            url = ""
        haystack = f"{text} {url}"
        if any(token in haystack for token in IGNORED_CONSOLE):
            return
        self.errors.append(f"console: {text}" + (f" ({url})" if url else ""))

    def _on_pageerror(self, exc) -> None:
        self.errors.append(f"pageerror: {exc}")

    def drain(self) -> list[str]:
        out, self.errors = self.errors, []
        return out


def dismiss_guides(page) -> None:
    try:
        _dismiss_guides(page, timeout_ms=5000)
    except Exception:  # noqa: BLE001 - 引导清理失败交给后续可见断言报错
        pass
    page.wait_for_timeout(150)


def wait_js(page, expr: str, timeout: int = 15000, label: str = "") -> None:
    try:
        page.wait_for_function(expr, timeout=timeout)
    except PlaywrightTimeoutError:
        raise StageFailure(f"{label or '等待条件'} 超时（{timeout}ms）：{page_debug(page)}") from None


def wait_proxy(page, expr: str, timeout: int = 15000, label: str = "") -> None:
    wait_js(page, "() => { const p = window.yxqRootProxy; return !!p && (" + expr + "); }", timeout, label)


def wait_page(page, name: str, timeout: int = 15000) -> None:
    wait_proxy(page, "p.page === " + json.dumps(name), timeout, f"等待页面 {name}")
    page.wait_for_timeout(180)


def proxy(page, expr: str):
    return page.evaluate("() => { const p = window.yxqRootProxy || {}; return (" + expr + "); }")


def wait_visible(page, selector: str, label: str, timeout: int = 12000):
    loc = page.locator(selector).first
    try:
        loc.wait_for(state="visible", timeout=timeout)
    except PlaywrightTimeoutError:
        raise StageFailure(f"{label}: 等待可见失败 {selector}；{page_debug(page)}") from None
    return loc


def wait_visible_locator(page, locator, label: str, timeout: int = 12000):
    try:
        locator.first.wait_for(state="visible", timeout=timeout)
    except PlaywrightTimeoutError:
        raise StageFailure(f"{label}: 等待元素可见超时；{page_debug(page)}") from None
    return locator.first


def click_el(page, locator, label: str, timeout: int = 12000) -> None:
    try:
        guide_click(page, locator, timeout_ms=timeout, label=label)
    except Exception as exc:  # noqa: BLE001 - guide_guard 抛 AssertionError/PlaywrightError
        raise StageFailure(f"点击「{label}」失败：{exc}") from None
    page.wait_for_timeout(150)


def click_visible(page, selector: str, label: str, timeout: int = 12000):
    loc = wait_visible(page, selector, label, timeout)
    click_el(page, loc, label, timeout)
    return loc


def wait_no_visible(page, selector: str, label: str, timeout: int = 6000) -> None:
    try:
        page.wait_for_function(
            """(sel) => !Array.from(document.querySelectorAll(sel)).some((el) => {
              const r = el.getBoundingClientRect();
              const s = getComputedStyle(el);
              return r.width > 0 && r.height > 0 && s.display !== 'none' && s.visibility !== 'hidden';
            })""",
            arg=selector,
            timeout=timeout,
        )
    except PlaywrightTimeoutError:
        raise StageFailure(f"{label}: 关闭后仍可见 {selector}；{page_debug(page)}") from None


def wait_toast(page, text: str, timeout: int = 5000) -> None:
    try:
        page.wait_for_function(
            """(text) => Array.from(document.querySelectorAll('.van-toast')).some((el) => {
              const r = el.getBoundingClientRect();
              const s = getComputedStyle(el);
              return r.width > 0 && r.height > 0 && s.display !== 'none' &&
                (el.innerText || '').includes(text);
            })""",
            arg=text,
            timeout=timeout,
        )
    except PlaywrightTimeoutError:
        raise StageFailure(f"等待 toast 含「{text}」超时；{page_debug(page)}") from None


def api_get(page, path: str) -> dict:
    try:
        res = page.evaluate(
            """async (path) => {
              const resp = await fetch(path, {
                credentials: 'same-origin',
                headers: {Accept: 'application/json'}
              });
              const text = await resp.text();
              let data = null;
              try { data = JSON.parse(text); } catch (e) {}
              return {status: resp.status, data: data, body: data === null ? text.slice(0, 160) : ''};
            }""",
            path,
        )
    except PlaywrightError as exc:
        raise StageFailure(f"只读请求 {path} 失败：{exc}") from None
    return res or {"status": 0, "data": None, "body": ""}


def api_assert_ok(page, path: str, label: str) -> dict:
    res = api_get(page, path)
    check(res.get("status") == 200, f"{label}: GET {path} status={res.get('status')} body={res.get('body')!r}")
    data = res.get("data")
    check(isinstance(data, dict), f"{label}: GET {path} 返回非对象：{res.get('body')!r}")
    return data


def wait_mounted(page, timeout: int = 60000) -> None:
    wait_js(
        page,
        "() => window.__YXQ_APP_MOUNTED__ === true && !!window.yxqRootProxy && "
        "window.yxqRootProxy.bootLoading === false",
        timeout,
        "SPA 挂载/启动",
    )
    try:
        page.locator("#boot-skeleton").wait_for(state="detached", timeout=timeout)
    except PlaywrightTimeoutError:
        raise StageFailure(f"启动 hero #boot-skeleton 未移除；{page_debug(page)}") from None
    page.wait_for_timeout(220)


def recover_root(page) -> None:
    resp = page.goto(BASE + "/", wait_until="domcontentloaded", timeout=60000)
    check(resp is not None and resp.status == 200, f"恢复 GET / status={getattr(resp, 'status', None)}")
    check(page.evaluate("window.__YXQ_AUTHENTICATED__ === true"), "恢复时未登录（cookie 可能失效）")
    wait_mounted(page)
    dismiss_guides(page)
    wait_visible(page, ".van-tabbar", "恢复后底栏", 20000)
    page.wait_for_timeout(250)


def tab_active_text(page) -> str:
    return page.evaluate(
        """() => {
          const el = document.querySelector('.van-tabbar-item--active');
          return el ? (el.innerText || '') : '';
        }"""
    )


def tabbar_visible(page) -> bool:
    try:
        return page.locator(".van-tabbar:visible").count() > 0
    except PlaywrightError:
        return False


def return_to_tabs(page) -> None:
    if tabbar_visible(page):
        return
    for _ in range(6):
        back = None
        for selector in (".back-nav", ".ov-back"):
            loc = page.locator(selector)
            for i in range(loc.count()):
                if loc.nth(i).is_visible():
                    back = loc.nth(i)
                    break
            if back is not None:
                break
        if back is None:
            page.keyboard.press("Escape")
            page.wait_for_timeout(250)
            if tabbar_visible(page):
                return
            continue
        click_el(page, back, "子页返回")
        page.wait_for_timeout(300)
        if tabbar_visible(page):
            return
    raise StageFailure(f"无法回到主 tab（找不到可见 .van-tabbar）；{page_debug(page)}")


def goto_main(page, label: str, key: str) -> None:
    dismiss_guides(page)
    return_to_tabs(page)
    active = tab_active_text(page)
    current = proxy(page, "p.page")
    if label in active and current == key:
        page.wait_for_timeout(150)
        return
    item = page.locator(".van-tabbar-item").filter(has_text=label).first
    click_el(page, item, f"底部 tab「{label}」")
    wait_page(page, key, 20000)
    page.wait_for_timeout(200)


def ensure_cards_ready(page) -> dict:
    goto_main(page, "牵线", "cards")
    wait_visible(page, ".cards-page", "牵线页")
    wait_proxy(page, "p.loadingCards === false", 25000, "牌堆加载结束")
    page.wait_for_timeout(250)
    return card_state(page)


def card_state(page) -> dict:
    return proxy(
        page,
        """({
          index: p.cardIndex || 0,
          start: p.cardsStart || 0,
          total: p.cardsTotal || (p.cards || []).length,
          card: p.currentCard ? {
            openid: p.currentCard.openid || '',
            nickname: p.currentCard.nickname || '',
            is_self: !!p.currentCard.is_self,
            liked: !!p.currentCard.liked
          } : null,
          praiseReady: !!p.praiseReady,
          praiseLeft: p.praiseLeft || 0,
          cardPraised: !!p.cardPraised,
          canPraiseCard: !!p.canPraiseCard,
          isObserver: !!p.isObserver
        })""",
    )


def find_card(page, predicate: str, label: str, max_steps: int = 30) -> dict:
    steps = 0
    for steps in range(max_steps + 1):
        if proxy(page, "!!(" + predicate + ")"):
            return card_state(page)
        if steps >= max_steps:
            break
        before = proxy(
            page,
            "({start: p.cardsStart || 0, index: p.cardIndex || 0, "
            "total: p.cardsTotal || (p.cards || []).length})",
        )
        if before["start"] + before["index"] >= before["total"] - 1:
            break
        page.keyboard.press("ArrowRight")
        try:
            page.wait_for_function(
                """([s, i]) => {
                  const p = window.yxqRootProxy;
                  return !!p && ((p.cardsStart || 0) > s || (p.cardIndex || 0) > i);
                }""",
                arg=[before["start"], before["index"]],
                timeout=8000,
            )
        except PlaywrightTimeoutError:
            raise StageFailure(
                f"{label}: 翻到下一张卡超时（第 {steps + 1} 步）；{page_debug(page)}"
            ) from None
        page.wait_for_timeout(260)
    st = card_state(page)
    raise StageFailure(
        f"{label}: 牌堆中找不到满足条件的卡（已检查 {steps + 1} 张，total={st['total']}，当前={st['card']}）"
    )


def find_activity_card(page, name: str):
    if not name:
        return None
    cards = page.locator(".activity-card")
    try:
        count = cards.count()
    except PlaywrightError:
        return None
    for i in range(count):
        card = cards.nth(i)
        try:
            if card.is_visible() and name in (card.inner_text() or ""):
                return card
        except PlaywrightError:
            continue
    return None


def wait_home_ready(page) -> None:
    wait_proxy(page, "p.page === 'home' && p.loadingActivities === false", 25000, "活动列表加载")
    try:
        page.locator(".tab-main .activity-card, .tab-main .van-empty").first.wait_for(
            state="visible", timeout=20000
        )
    except PlaywrightTimeoutError:
        raise StageFailure(f"活动页未渲染活动卡或空态；{page_debug(page)}") from None
    page.wait_for_timeout(150)


def open_my_activities_ui(page) -> None:
    goto_main(page, "我的", "profile")
    wait_visible(page, ".profile-header", "我的页")
    cell = page.locator(".van-cell").filter(has_text="我的活动").first
    wait_visible_locator(page, cell, "我的活动入口")
    click_el(page, cell, "我的活动")
    wait_page(page, "my_activities")
    wait_proxy(page, "p.loadingMyActivities === false", 25000, "我的活动加载")
    page.wait_for_timeout(220)
    try:
        page.locator(".tab-main .activity-card, .tab-main .van-empty").first.wait_for(
            state="visible", timeout=15000
        )
    except PlaywrightTimeoutError:
        raise StageFailure(f"我的活动未渲染列表或空态；{page_debug(page)}") from None


def open_activity_card(page, name: str, record_id: str) -> None:
    card = find_activity_card(page, name)
    check(card is not None, f"UI 中找不到活动卡片：{name!r}（record_id={record_id}）")
    h3 = card.locator("h3").first
    wait_visible_locator(page, h3, f"活动标题 {name}")
    click_el(page, h3, f"活动卡片 {name}")
    wait_proxy(
        page,
        "p.page === 'activity_detail' && p.activityDetailLoading === false && "
        "p.currentActivity && String(p.currentActivity.record_id) === " + json.dumps(record_id),
        25000,
        f"活动详情加载 {record_id}",
    )
    page.wait_for_timeout(200)


def ensure_my_activities_page(page) -> None:
    if proxy(page, "p.page") != "my_activities":
        open_my_activities_ui(page)
        return
    wait_proxy(page, "p.loadingMyActivities === false", 25000, "我的活动加载")
    try:
        page.locator(".tab-main .activity-card, .tab-main .van-empty").first.wait_for(
            state="visible", timeout=15000
        )
    except PlaywrightTimeoutError:
        raise StageFailure(f"我的活动未渲染列表或空态；{page_debug(page)}") from None


def cur_activity_state(page) -> dict | None:
    return proxy(
        page,
        """p.currentActivity ? {
          record_id: String(p.currentActivity.record_id || ''),
          activity_id: String(p.currentActivity.activity_id || ''),
          name: p.currentActivity.name || '',
          status: p.currentActivity.status || '',
          my_signup: !!p.currentActivity.my_signup,
          group_flag: p.currentActivity.group_flag || '',
          group_status: p.currentActivity.group_status || '',
          onetoone_flag: p.currentActivity.onetoone_flag || '',
          signin_enabled: !!p.currentActivity.signin_enabled,
          my_attendance: p.currentActivity.my_attendance || ''
        } : null""",
    )


# ---------------------------------------------------------------- stages


def stage_startup(page, ctx) -> None:
    resp = page.goto(BASE + "/", wait_until="domcontentloaded", timeout=60000)
    check(resp is not None and resp.status == 200, f"GET / status={getattr(resp, 'status', None)}")
    check(
        page.evaluate("window.__YXQ_AUTHENTICATED__ === true"),
        "未登录：window.__YXQ_AUTHENTICATED__ !== true（session cookie 无效/过期，或 / 返回了公开首页）",
    )
    wait_mounted(page)
    dismiss_guides(page)
    dismiss_guides(page)
    wait_visible(page, ".van-tabbar", "底部 tabbar", 20000)
    check(page.locator(".login-page:visible").count() == 0, "启动时出现可见登录页 .login-page")
    check("正在登录" not in page.locator("body").inner_text(), "启动时出现「正在登录」")
    me = api_assert_ok(page, "/legacy/api/user/me", "会话")
    check(bool(me.get("user_id")), "user/me 缺少 user_id")
    wait_proxy(page, "p.page === 'cards' && p.user && p.user.user_id", 20000, "启动落点")
    check(not proxy(page, "p.isObserver"), "当前 cookie 是村情六处观察员账号；主链路喜欢/留言需要普通用户 session")
    ensure_cards_ready(page)
    wait_visible(page, ".card-counter, .van-empty", "牵线首屏")
    shot(page, "01-startup-cards")
    print(f"  startup: 认证通过，落点 cards，cards={proxy(page, '(p.cards || []).length')}")


def stage_cards(page, ctx) -> None:
    st = ensure_cards_ready(page)
    check(st["card"] is not None and st["total"] >= 1, f"牌堆为空或未渲染卡片：{st}")
    wait_visible(page, ".swipe-card", "牌堆卡片")
    wait_visible(page, ".card-name", "卡片昵称")
    counter = page.locator(".card-counter").inner_text().strip()
    check(bool(re.match(r"^\d+\s*/\s*\d+$", counter)), f".card-counter 文本异常：{counter!r}")
    tabs = [t.strip() for t in page.locator(".card-tabs .card-tab").all_inner_texts()]
    check(any("资料" in t for t in tabs) and any("留言" in t for t in tabs), f"卡片 tab 缺少 资料/留言：{tabs}")
    check(proxy(page, "p.cardTab === 'profile'"), f"默认不在资料 tab：{proxy(page, 'p.cardTab')!r}")
    sections = page.locator(".card-info .card-section").count()
    check(sections >= 1, "卡片资料分区未渲染（.card-info .card-section）")
    check("资料" in page.locator(".card-tabs .card-tab.active").first.inner_text(), "资料 tab 未激活")
    shot(page, "02-cards-deck")

    # 再点一次已激活的「牵线」进入全览（产品行为）；返回后牌堆仍可用。
    check("牵线" in tab_active_text(page), "当前不在牵线 tab")
    item = page.locator(".van-tabbar-item").filter(has_text="牵线").first
    click_el(page, item, "再次点击牵线进入全览")
    wait_proxy(page, "p.page === 'cards_overview'", 15000, "进入全览页")
    wait_visible(page, ".cards-overview-page", "全览页")
    try:
        page.locator(".ov-tile[data-uid]").first.wait_for(state="visible", timeout=15000)
    except PlaywrightTimeoutError:
        raise StageFailure(f"全览页未渲染卡片 tile；{page_debug(page)}") from None
    check("全览" in page.locator(".ov-title").inner_text(), f"全览页头异常：{page.locator('.ov-title').inner_text()!r}")
    tiles = page.locator(".ov-tile[data-uid]").count()
    check(tiles > 0, "全览页 tile 数量为 0")
    shot(page, "02-cards-overview")
    click_visible(page, ".ov-back", "全览返回")
    wait_proxy(page, "p.page === 'cards'", 15000, "全览返回牵线")
    wait_visible(page, ".cards-page", "牵线页")
    wait_proxy(page, "p.loadingCards === false", 20000, "返回后牌堆加载")
    page.wait_for_timeout(300)
    print(f"  cards: 首卡 index={st['index']}/{st['total']} 资料分区={sections} 全览 tiles={tiles}")


def stage_like_praise(page, ctx) -> None:
    ensure_cards_ready(page)
    check(not proxy(page, "p.isObserver"), "观察员账号无法执行喜欢/点赞")
    card = None
    try:
        card = find_card(
            page,
            "p.currentCard && !p.currentCard.is_self && !p.currentCard.liked",
            "查找未喜欢的非本人卡",
            max_steps=30,
        )
    except StageFailure:
        # 可能测试账号已经把非本人卡都点过喜欢：退回验证已喜欢态。
        card = find_card(page, "p.currentCard && !p.currentCard.is_self", "查找非本人卡", max_steps=1)
    info = card["card"] or {}
    check(info.get("openid"), f"当前卡缺少 openid：{info}")
    print(f"  like-praise: 目标卡 nickname={info.get('nickname')!r} liked={info.get('liked')}")

    if info.get("liked"):
        heart = page.locator(".card-actions .heart-btn").first
        wait_visible_locator(page, heart, "已喜欢爱心按钮")
        cls = heart.get_attribute("class") or ""
        check("liked" in cls.split(), f"已喜欢卡爱心按钮缺少 liked 类：{cls!r}")
        check(heart.is_disabled(), "已喜欢卡爱心按钮应禁用")
        check(proxy(page, "!!(p.currentCard && p.currentCard.liked)"), "proxy currentCard.liked 非 true")
        shot(page, "03-like-already-liked")
        print("  like: 当前卡已喜欢，已验证已喜欢态（未重复发送）")
    else:
        heart = wait_visible(page, ".card-actions .heart-btn", "爱心按钮")
        check(not heart.is_disabled(), "未喜欢卡爱心按钮被禁用")
        click_el(page, heart, "打开喜欢弹窗")
        wait_proxy(page, "p.showLikeDialog === true || p.showInviteDialog === true", 8000, "喜欢弹窗响应")
        if proxy(page, "p.showInviteDialog === true"):
            wait_toast(page, "额度已用完", 4000)
            note = "喜欢额度已用完：点击爱心弹出「邀请好友得麦穗」（未发送喜欢）"
            skip_note(f"like: {note}")
            dialog = page.locator(".van-dialog:visible").filter(has_text="邀请好友得麦穗").first
            wait_visible_locator(page, dialog, "邀请好友弹窗")
            click_el(page, dialog.locator(".invite-close").first, "关闭邀请好友弹窗")
            wait_proxy(page, "p.showInviteDialog === false", 8000, "关闭邀请好友弹窗")
            wait_no_visible(page, ".van-dialog", "关闭邀请好友弹窗")
        else:
            dialog = page.locator(".van-dialog:visible").filter(has_text="一颗爱心").first
            wait_visible_locator(page, dialog, "喜欢弹窗")
            text = dialog.inner_text()
            check("匿名喜欢" in text and "实名喜欢" in text, f"喜欢弹窗缺少匿名/实名选项：{text[:120]!r}")
            check(bool(info.get("nickname")) and info["nickname"] in text, f"喜欢弹窗标题未包含目标昵称：{text[:80]!r}")
            textarea = dialog.locator(".like-textarea textarea").first
            wait_visible_locator(page, textarea, "喜欢附言输入框")
            textarea.fill("e2e")
            confirm_btn = dialog.locator(".van-dialog__confirm").first
            click_el(page, confirm_btn, "发送喜欢（校验附言长度）")
            wait_toast(page, "附言需10字以上", 5000)
            check(proxy(page, "p.showLikeDialog === true"), "附言不足时喜欢弹窗不应关闭")
            shot(page, "03-like-dialog")
            textarea.fill("")
            cancel_btn = dialog.locator(".van-dialog__cancel").first
            click_el(page, cancel_btn, "取消喜欢弹窗")
            wait_proxy(page, "p.showLikeDialog === false", 8000, "喜欢弹窗关闭")
            wait_no_visible(page, ".van-dialog", "关闭喜欢弹窗")
            print("  like: 弹窗打开/附言 10 字校验/取消 通过（默认未发送）")
            if os.environ.get("E2E_SEND_LIKE", "").strip() == "1":
                anon_left = int(proxy(page, "(p.user && p.user.anon_left) || 0"))
                if anon_left > 0:
                    page.wait_for_timeout(350)
                    heart = wait_visible(page, ".card-actions .heart-btn", "爱心按钮")
                    click_el(page, heart, "再次打开喜欢弹窗")
                    wait_proxy(page, "p.showLikeDialog === true", 8000, "喜欢弹窗打开(发送)")
                    dialog = page.locator(".van-dialog:visible").filter(has_text="一颗爱心").first
                    wait_visible_locator(page, dialog, "喜欢弹窗(发送)")
                    check(proxy(page, "p.likeType === '匿名'"), f"匿名额度>0 时默认应选匿名，实际={proxy(page, 'p.likeType')!r}")
                    textarea = dialog.locator(".like-textarea textarea").first
                    textarea.fill(f"e2e-main-chain-喜欢-{int(time.time())}")
                    click_el(page, dialog.locator(".van-dialog__confirm").first, "发送匿名喜欢")
                    wait_proxy(page, "p.showLikeDialog === false && p.likeSubmitting === false", 25000, "匿名喜欢提交")
                    page.wait_for_timeout(400)
                    mutual = page.locator(".van-dialog:visible").filter(has_text="相互喜欢")
                    if mutual.count():
                        click_el(page, mutual.first.locator(".van-dialog__confirm").first, "关闭相互喜欢提示")
                        wait_no_visible(page, ".van-dialog", "关闭相互喜欢提示")
                    st_after = card_state(page)
                    check(
                        (st_after.get("card") or {}).get("liked") is True
                        or page.locator(".card-actions .heart-btn.liked").count() > 0,
                        f"发送喜欢后卡片未标记已喜欢：{st_after}",
                    )
                    shot(page, "03-like-sent")
                    print("  like: E2E_SEND_LIKE=1 已发送一条匿名喜欢")
                else:
                    skip_note("like: 匿名额度为 0，跳过 E2E_SEND_LIKE 发送")

    # 若刚发送过喜欢，该卡已喜欢不再显示点赞；另找一张未喜欢卡验证点赞。
    st_now = card_state(page)
    if (st_now.get("card") or {}).get("liked"):
        try:
            find_card(
                page,
                "p.currentCard && !p.currentCard.is_self && !p.currentCard.liked",
                "查找可点赞卡",
                max_steps=15,
            )
        except StageFailure:
            skip_note("praise: 没有未喜欢的非本人卡可验证点赞按钮（按设计已喜欢卡隐藏点赞）")
            return
    try:
        wait_proxy(page, "p.praiseReady === true", 10000, "点赞状态加载")
    except StageFailure:
        skip_note("praise: /api/praise/me 未就绪（服务未配置/失败），跳过点赞交互")
        return
    praise = page.locator(".card-actions .praise-btn").first
    wait_visible_locator(page, praise, "点赞按钮")
    was_praised = bool(proxy(page, "p.cardPraised"))
    left = int(proxy(page, "p.praiseLeft || 0"))
    cls = praise.get_attribute("class") or ""
    check(("praised" in cls.split()) == was_praised, f"点赞按钮类与 proxy 状态不一致：class={cls!r} state={was_praised}")
    if was_praised:
        shot(page, "03-praise-already")
        print("  praise: 当前卡已点赞，已验证已赞态（未取消）")
    elif left > 0:
        click_el(page, praise, "点赞")
        wait_toast(page, "点赞成功", 5000)
        wait_proxy(page, "p.praiseBusy === false && p.cardPraised === true", 15000, "点赞成功态")
        check("praised" in (page.locator(".card-actions .praise-btn").first.get_attribute("class") or "").split(),
              "点赞后按钮缺少 praised 类")
        shot(page, "03-praise-on")
        page.wait_for_timeout(300)
        click_el(page, page.locator(".card-actions .praise-btn").first, "取消点赞")
        wait_toast(page, "已取消点赞", 5000)
        wait_proxy(page, "p.praiseBusy === false && p.cardPraised === false", 15000, "取消点赞态")
        check("praised" not in (page.locator(".card-actions .praise-btn").first.get_attribute("class") or "").split(),
              "取消点赞后按钮仍带 praised 类")
        print("  praise: 点赞→已赞→取消恢复 通过")
    else:
        click_el(page, praise, "点赞（额度已用完）")
        wait_toast(page, "点满", 5000)
        wait_proxy(page, "p.praiseBusy === false && p.cardPraised === false", 8000, "点赞额度提示后状态")
        skip_note(f"praise: 今日点赞额度已用完（left={left}），已验证限额提示且状态未变")


def stage_comment(page, ctx) -> None:
    ensure_cards_ready(page)
    check(not proxy(page, "p.isObserver"), "观察员账号无法发送卡片留言")
    card = find_card(
        page,
        "p.currentCard && !p.currentCard.is_self",
        "查找可留言的非本人卡",
        max_steps=30,
    )
    info = card["card"] or {}
    openid = info.get("openid") or ""
    check(bool(openid), f"当前卡缺少 openid：{info}")
    msg_tab = page.locator(".card-tabs .card-tab").filter(has_text="留言").first
    click_el(page, msg_tab, "卡片留言 tab")
    wait_proxy(page, "p.cardTab === 'messages' && p.msgLoading === false", 15000, "留言列表加载")
    wait_visible(page, ".message-panel", "留言面板")
    page.wait_for_timeout(200)
    if not page.locator(".msg-list:visible").count():
        check(
            page.locator(".msg-tip:visible").count() > 0 or page.locator(".msg-reply-bar:visible").count() > 0,
            f"留言面板未渲染列表/空态；{page_debug(page)}",
        )
    msg_input = wait_visible(page, ".message-panel .msg-input", "留言输入框")
    send_btn = page.locator(".message-panel .msg-send").first
    wait_visible_locator(page, send_btn, "留言发送按钮")
    check(send_btn.is_disabled(), "留言为空时发送按钮未禁用")
    content = f"e2e-main-chain-留言-{int(time.time())}"
    msg_input.fill(content)
    check(not send_btn.is_disabled(), "填写留言后发送按钮仍禁用")
    shot(page, "04-comment-filled")
    click_el(page, send_btn, "发送卡片留言")
    wait_proxy(
        page,
        "p.msgSending === false && p.pageBusy === false && (p.messages || []).some(m => "
        "m.content === " + json.dumps(content) + " && !String(m.id).startsWith('tmp_'))",
        25000,
        "留言服务端落库",
    )
    msg_item = page.locator(".message-panel .msg-content").filter(has_text=content).first
    try:
        msg_item.wait_for(state="visible", timeout=10000)
    except PlaywrightTimeoutError:
        raise StageFailure(f"发送后留言未出现在列表；{page_debug(page)}") from None
    check(page.locator(".page-busy-mask:visible").count() == 0, "留言发送后 pageBusy 遮罩未消失")
    shot(page, "04-comment-sent")

    # 只读接口复核落库（UI 发送 + API 读数，不做 API setup）。
    res = api_get(page, "/legacy/api/messages?target=" + quote(openid, safe=""))
    check(res.get("status") == 200, f"留言落库核对 failed: status={res.get('status')} body={res.get('body')!r}")
    saved = (res.get("data") or {}).get("messages") or []
    check(any(m.get("content") == content for m in saved), "只读接口 /messages?target 未找到刚发送的留言")

    # 消息中心「我发出的」UI 也可见。
    goto_main(page, "消息", "likes")
    wait_visible(page, ".msg-page", "消息页")
    entry = page.locator(".msg-entry").filter(has_text="留言").first
    click_el(page, entry, "消息→留言")
    wait_page(page, "message_inbox")
    wait_visible(page, ".msg-subtitle", "留言收件箱")
    sent_tab = page.locator(".msg-tab").filter(has_text="我发出的").first
    click_el(page, sent_tab, "我发出的")
    wait_proxy(page, "p.page === 'message_inbox' && p.msgScope === 'sent' && p.loadingMyMessages === false",
               20000, "我发出的列表")
    row = page.locator(".msg-row").filter(has_text=content).first
    try:
        row.wait_for(state="visible", timeout=20000)
    except PlaywrightTimeoutError:
        raise StageFailure(f"「我发出的」未显示刚发送的留言；{page_debug(page)}") from None
    shot(page, "04-comment-inbox")
    click_visible(page, ".back-nav", "留言收件箱返回")
    wait_page(page, "likes")
    print(f"  comment: 已发送并可见（message={content!r}）")


def pick_activity(mine: list[dict], home: list[dict]) -> dict | None:
    wanted = os.environ.get("E2E_ACTIVITY_ID", "").strip()

    def ids(a: dict) -> tuple[str, str]:
        return str(a.get("record_id") or ""), str(a.get("activity_id") or "")

    if wanted:
        for a in mine + home:
            if wanted in ids(a):
                return a
        raise StageFailure(f"E2E_ACTIVITY_ID={wanted!r} 未出现在 /activities 或 /activities/mine")

    def ended(a: dict) -> bool:
        return (a.get("status") or "") in ENDED_STATUS

    for pool in (
        [a for a in mine if a.get("group_flag") == "是" and not ended(a)],
        [a for a in mine if not ended(a)],
        mine,
        [a for a in home if a.get("group_flag") == "是" and not ended(a)],
        home,
    ):
        if pool:
            return pool[0]
    return None


def stage_activity(page, ctx) -> None:
    goto_main(page, "活动", "home")
    wait_home_ready(page)
    home_acts = api_assert_ok(page, "/legacy/api/activities", "活动列表").get("activities") or []
    mine_acts = api_assert_ok(page, "/legacy/api/activities/mine", "我的活动").get("activities") or []
    check(isinstance(home_acts, list) and isinstance(mine_acts, list), "活动接口 activities 不是数组")
    card_count = page.locator(".tab-main .activity-card").count()
    if home_acts:
        check(card_count >= 1, f"活动页有 {len(home_acts)} 个活动但未渲染 .activity-card")
        first = page.locator(".tab-main .activity-card").first
        text = first.inner_text()
        check(bool(first.locator("h3").first.inner_text().strip()), "活动卡片缺少活动名称")
        check("📍" in text, "活动卡片缺少地点行")
        check("🗓️" in text or "活动时间待定" in text, "活动卡片缺少活动时间行")
        check(first.locator(".van-tag").count() >= 1, "活动卡片缺少状态标签")
    else:
        check(
            page.locator(".tab-main .van-empty").count() > 0,
            f"/activities 为空但活动页未显示空态；{page_debug(page)}",
        )
    shot(page, "05-activity-home")

    open_my_activities_ui(page)
    mine_cards = page.locator(".tab-main .activity-card").count()
    if mine_acts:
        check(mine_cards >= 1, f"我的活动有 {len(mine_acts)} 条但未渲染卡片")
    else:
        empty = page.locator(".tab-main .van-empty").first
        wait_visible_locator(page, empty, "我的活动空态")
        check("你还没有报名任何活动" in empty.inner_text(), f"我的活动空态文案异常：{empty.inner_text()!r}")
    shot(page, "05-my-activities")
    note_list = f"home={len(home_acts)} mine={len(mine_acts)}"

    target = pick_activity(mine_acts, home_acts)
    check(target is not None, "staging 无活动数据（/activities 与 /activities/mine 均为空），无法验证活动详情")
    rid = str(target.get("record_id") or target.get("activity_id") or "")
    name = target.get("name") or ""
    check(bool(rid and name), f"活动数据缺少 record_id/name：{target}")
    in_mine = any(
        (a.get("record_id") or a.get("activity_id")) == (target.get("record_id") or target.get("activity_id"))
        for a in mine_acts
    )
    if in_mine and find_activity_card(page, name) is not None:
        open_activity_card(page, name, rid)
    else:
        goto_main(page, "活动", "home")
        wait_home_ready(page)
        open_activity_card(page, name, rid)
    wait_visible(page, ".back-nav", "活动详情返回栏")
    wait_visible(page, ".detail-meta", "活动详情元信息")
    detail_text = page.locator(".detail-meta").first.inner_text()
    check("活动时间：" in detail_text, f"活动详情缺少「活动时间：」：{detail_text[:80]!r}")
    check("📍" in detail_text, f"活动详情缺少地点：{detail_text[:80]!r}")
    cur = cur_activity_state(page)
    check(cur is not None and cur["record_id"] == rid, f"当前活动详情 record_id 不匹配：cur={cur} want={rid}")
    check(cur["name"] == name, f"当前活动名称不匹配：cur={cur['name']!r} want={name!r}")
    detail_api = api_assert_ok(page, "/legacy/api/activities/" + quote(rid, safe=""), "活动详情接口")
    check(str(detail_api.get("record_id") or "") == rid, f"活动详情接口 record_id 不一致：{detail_api.get('record_id')!r}")

    body = page.locator(".tab-main").inner_text()
    if cur["my_signup"] and (cur["group_flag"] == "是" or cur["onetoone_flag"] == "是"):
        has_select = "志愿选择" in body
        has_locked = "需现场签到后才能填志愿" in body
        check(has_select or has_locked, "活动详情缺少志愿选择区域（入口或签到锁定提示）")
        if cur["group_flag"] == "是" and cur["group_status"] == "已完成":
            check("查看分组结果" in body, "已完成分组活动详情缺少「查看分组结果」入口")
        print(f"  activity: {name!r} 已报名，group_flag={cur['group_flag']} group_status={cur['group_status']} "
              f"signin_enabled={cur['signin_enabled']} attendance={cur['my_attendance']!r}")
    else:
        print(f"  activity: {name!r} 详情已渲染（my_signup={cur['my_signup']} group_flag={cur['group_flag']} "
              f"onetoone_flag={cur['onetoone_flag']}）；未报名或未开分组/一对一，无个人志愿入口符合逻辑")
    shot(page, "05-activity-detail")
    print(f"  activity: {note_list} 目标={rid}")


def _group_detail_entry(page, act: dict) -> dict:
    rid = str(act.get("record_id") or act.get("activity_id") or "")
    res = api_get(page, "/legacy/api/activities/" + quote(rid, safe=""))
    detail = res.get("data") if res.get("status") == 200 and isinstance(res.get("data"), dict) else act
    status = detail.get("status") or act.get("status") or ""
    ended = status in ENDED_STATUS
    attendance = detail.get("my_attendance") or act.get("my_attendance") or ""
    signin_enabled = bool(detail.get("signin_enabled"))
    blocked = bool(signin_enabled and (ended or attendance not in PRESENT_ATTENDANCE))
    return {
        "act": act,
        "detail": detail,
        "rid": rid,
        "name": act.get("name") or detail.get("name") or "",
        "ended": ended,
        "blocked": blocked,
        "group_status": detail.get("group_status") or act.get("group_status") or "",
        "group_flag": detail.get("group_flag") or act.get("group_flag") or "",
    }


def _leave_group_select(page) -> None:
    click_visible(page, ".back-nav", "志愿选择返回")
    wait_proxy(page, "p.page !== 'group_select'", 15000, "离开志愿选择页")
    page.wait_for_timeout(250)


def stage_group(page, ctx) -> None:
    open_my_activities_ui(page)
    mine = api_assert_ok(page, "/legacy/api/activities/mine", "我的活动").get("activities") or []
    home = api_assert_ok(page, "/legacy/api/activities", "活动列表").get("activities") or []
    flag = api_assert_ok(page, "/legacy/api/activities/mine/groups/flag", "分组入口标记")
    check(isinstance(flag.get("has_group_activity"), bool), f"分组入口标记格式异常：{flag}")
    samples = (mine + home)[:20]
    for act in samples:
        for key in ("group_flag", "group_status", "my_choice_count", "my_signup"):
            check(key in act, f"活动 API 缺少字段 {key}（activity={act.get('record_id') or act.get('activity_id')}）")
        check(act.get("group_flag") in ("是", "否"), f"group_flag 取值异常：{act.get('group_flag')!r}")

    wanted = os.environ.get("E2E_ACTIVITY_ID", "").strip()
    group_mine = [
        a for a in mine
        if a.get("my_signup") and a.get("group_flag") == "是"
    ]
    if wanted:
        group_mine.sort(
            key=lambda a: 0 if wanted in (str(a.get("record_id") or ""), str(a.get("activity_id") or "")) else 1
        )

    if not group_mine:
        home_group = [a for a in home if a.get("group_flag") == "是"]
        skip_note(
            f"group: 当前账号无已报名且开启分组功能的活动（mine={len(mine)} home_group={len(home_group)} "
            f"flag={flag.get('has_group_activity')}）；跳过志愿/结果 UI"
        )
        if home_group:
            target = home_group[0]
            rid = str(target.get("record_id") or target.get("activity_id") or "")
            name = target.get("name") or ""
            goto_main(page, "活动", "home")
            wait_home_ready(page)
            card = find_activity_card(page, name)
            if card is not None:
                open_activity_card(page, name, rid)
                wait_visible(page, ".detail-meta", "分组活动详情")
                cur = cur_activity_state(page)
                check(cur is not None and cur["record_id"] == rid, "分组活动详情未加载当前活动")
                body = page.locator(".tab-main").inner_text()
                skip_note(f"group: 已渲染未报名分组活动详情 {rid}（group_flag={cur['group_flag']} "
                          f"my_signup={cur['my_signup']} 志愿入口={'有' if '志愿选择' in body else '无'}，未报名无入口符合逻辑）")
                shot(page, "06-group-home-detail")
            else:
                skip_note(f"group: 活动页未找到分组活动卡片 {name!r}（record_id={rid}）")
        else:
            skip_note("group: /activities 中也没有 group_flag=是 的活动，分组 API/UI 无数据可验")
        return

    entries = [_group_detail_entry(page, act) for act in group_mine]
    selectable = [e for e in entries if not e["ended"] and not e["blocked"]]
    target = selectable[0] if selectable else entries[0]
    ensure_my_activities_page(page)
    card = find_activity_card(page, target["name"])
    check(card is not None, f"我的活动 UI 找不到分组活动卡片：{target['name']!r}（record_id={target['rid']}）")
    select_btn = card.locator("button").filter(has_text="志愿选择").first
    check(select_btn.count() > 0, f"分组活动卡片缺少「志愿选择」按钮：{target['name']!r}")

    if not selectable:
        # 账号的分组活动都已结束或被签到门槛锁定：不尝试进入可能已关闭的志愿页，
        # 只进详情核对入口/锁定提示，结果页仍可单独验证。
        h3 = card.locator("h3").first
        click_el(page, h3, f"打开受限分组活动详情 {target['name']}")
        wait_proxy(
            page,
            "p.page === 'activity_detail' && p.activityDetailLoading === false && p.currentActivity && "
            "String(p.currentActivity.record_id) === " + json.dumps(target["rid"]),
            25000,
            "受限活动详情加载",
        )
        body = page.locator(".tab-main").inner_text()
        check("志愿选择" in body or "需现场签到后才能填志愿" in body, "受限活动详情缺少志愿选择/签到提示区域")
        shot(page, "06-group-blocked")
        skip_note(
            f"group: {target['name']!r} ended={target['ended']} blocked={target['blocked']}，"
            "已报名分组活动当前不可填志愿，已验证详情入口/锁定提示；跳过志愿选择页"
        )
    elif select_btn.is_disabled():
        # 签到门槛：点卡片进详情核对锁定入口（不绕过门槛）。
        h3 = card.locator("h3").first
        click_el(page, h3, f"打开受限分组活动详情 {target['name']}")
        wait_proxy(
            page,
            "p.page === 'activity_detail' && p.activityDetailLoading === false && p.currentActivity && "
            "String(p.currentActivity.record_id) === " + json.dumps(target["rid"]),
            25000,
            "受限活动详情加载",
        )
        body = page.locator(".tab-main").inner_text()
        check("志愿选择" in body or "需现场签到后才能填志愿" in body, "受限活动详情缺少志愿选择/签到提示区域")
        shot(page, "06-group-blocked")
        skip_note(
            f"group: {target['name']!r} 志愿按钮禁用（ended={target['ended']} blocked={target['blocked']} "
            "签到/活动状态门槛），已验证详情锁定入口；跳过志愿选择页"
        )
    else:
        click_el(page, select_btn, f"志愿选择 {target['name']}")
        wait_page(page, "group_select")
        wait_proxy(page, "p.page === 'group_select' && p.loadingCandidates === false", 30000, "志愿候选加载")
        wait_visible(page, ".gs-page", "志愿选择页", 20000)
        wait_visible(page, ".gs-fixed-bottom", "志愿选择底部栏", 20000)

        if proxy(page, "p.gsSigninBlocked"):
            text = page.locator(".gs-page").inner_text()
            check("需要现场签到后才能填志愿" in text, "签到阻断页文案异常")
            shot(page, "06-group-blocked")
            skip_note("group: 志愿选择页被现场签到闸门阻断（SIGNIN_REQUIRED），阻断 UI 验证通过")
            _leave_group_select(page)
        else:
            if proxy(page, "p.candidatesError"):
                reload_btn = page.locator(".gs-page button").filter(has_text="重新加载").first
                if reload_btn.count():
                    click_el(page, reload_btn, "重新加载志愿名单")
                    page.wait_for_timeout(300)
                    wait_proxy(page, "p.loadingCandidates === false", 25000, "志愿名单重载")
                if proxy(page, "p.candidatesError"):
                    raise StageFailure(f"志愿选择页名单加载失败（candidatesError）；{page_debug(page)}")
            candidates_count = int(proxy(page, "(p.candidates || []).length"))
            if candidates_count == 0:
                empty_text = page.locator(".gs-page").inner_text()
                check("暂时还没有可选的 TA" in empty_text, "候选为空时缺少空态文案")
                shot(page, "06-group-empty")
                skip_note("group: 志愿选择页候选为空（无已报名异性），空态 UI 验证通过")
                _leave_group_select(page)
            else:
                rows = page.locator(".group-candidate")
                wait_visible_locator(page, rows.first, "志愿候选行", 15000)
                row_count = rows.count()
                check(row_count > 0, "候选行数量为 0")
                check(bool(rows.first.locator(".group-candidate-name").first.inner_text().strip()),
                      "候选行缺少姓名")
                before = proxy(page, "(p.selectedChoices || []).map(c => c.openid)")
                check(isinstance(before, list), f"selectedChoices 读取异常：{before!r}")
                count_text = page.locator(".gs-count-text").inner_text().strip()
                proxy_count = (proxy(page, "p.gsCountText || ''") or "").strip()
                check(count_text == proxy_count, f"底部已选文案不一致：dom={count_text!r} proxy={proxy_count!r}")
                if proxy(page, "p.gsPrefillNotice"):
                    notice = page.locator(".gs-notice")
                    if notice.count() and notice.first.is_visible():
                        check("已载入你上次提交的志愿" in notice.first.inner_text(), "预填提示文案异常")
                shot(page, "06-group-select")

                toggle_index = None
                for i in range(row_count):
                    cls = rows.nth(i).get_attribute("class") or ""
                    if "selected" not in cls.split():
                        toggle_index = i
                        break
                did_toggle = False
                if toggle_index is None:
                    skip_note(f"group: 候选 {row_count} 人全部已选（{len(before)}/7），跳过选中切换以免改变顺序")
                else:
                    row = rows.nth(toggle_index)
                    row.scroll_into_view_if_needed()
                    click_el(page, row, "选择志愿候选")
                    wait_proxy(page, f"(p.selectedChoices || []).length === {len(before) + 1}", 10000, "选中候选")
                    cls = row.get_attribute("class") or ""
                    check("selected" in cls.split(), f"选中候选后行缺少 selected：{cls!r}")
                    check(f"已选 {len(before) + 1}/7" in page.locator(".gs-count-text").inner_text(),
                          f"选中后底部计数未更新：{page.locator('.gs-count-text').inner_text()!r}")
                    shot(page, "06-group-select-toggle")
                    page.wait_for_timeout(450)  # 等飞入克隆结束，避免第二次点击被临时节点拦截
                    click_el(page, row, "取消选择志愿候选")
                    wait_proxy(page, f"(p.selectedChoices || []).length === {len(before)}", 10000, "取消选中候选")
                    cls = row.get_attribute("class") or ""
                    check("selected" not in cls.split(), f"取消选中后行仍带 selected：{cls!r}")
                    after_toggle = proxy(page, "(p.selectedChoices || []).map(c => c.openid)")
                    check(after_toggle == before, f"选中→取消后顺序变化：{after_toggle} vs {before}")
                    did_toggle = True
                    page.wait_for_timeout(450)

                after = proxy(page, "(p.selectedChoices || []).map(c => c.openid)")
                check(after == before, f"志愿选择净状态变化（不应保存/提交）：{after} vs {before}")
                if before:
                    reorder = page.locator(".gs-bottom-actions button").filter(has_text="调整次序").first
                    wait_visible_locator(page, reorder, "调整次序按钮")
                    check(not reorder.is_disabled(), "已有志愿时调整次序按钮被禁用")
                    click_el(page, reorder, "调整次序")
                    wait_proxy(page, "p.showGsTray === true", 8000, "次序托盘打开")
                    tray = page.locator(".gs-tray-body:visible").first
                    wait_visible_locator(page, tray, "次序托盘")
                    check("已选志愿" in tray.locator(".gs-tray-title").inner_text(), "次序托盘标题异常")
                    check(tray.locator(".gs-tray-row").count() == len(before),
                          f"托盘条数 {tray.locator('.gs-tray-row').count()} != 已选 {len(before)}")
                    continue_btn = tray.locator(".gs-tray-actions button").filter(has_text="继续挑选").first
                    click_el(page, continue_btn, "继续挑选")
                    wait_proxy(page, "p.showGsTray === false", 8000, "次序托盘关闭")
                    wait_no_visible(page, ".gs-tray-body", "关闭次序托盘")
                    page.wait_for_timeout(200)
                else:
                    reorder = page.locator(".gs-bottom-actions button").filter(has_text="调整次序").first
                    if reorder.count():
                        check(reorder.is_disabled(), "无志愿时调整次序按钮应禁用")
                submit_btn = page.locator(".gs-bottom-actions button").filter(has_text="提交志愿").first
                wait_visible_locator(page, submit_btn, "提交志愿按钮")
                check(
                    submit_btn.is_disabled() == (len(before) != 7),
                    f"提交按钮禁用态与已选 {len(before)}/7 不一致（disabled={submit_btn.is_disabled()}）",
                )
                shot(page, "06-group-select-after")
                print(
                    f"  group-select: 候选 {row_count} 人、已选 {len(before)}/7、"
                    f"选中切换={'是' if did_toggle else '否'}、托盘={'是' if before else '否'}、未提交"
                )
                _leave_group_select(page)

    # 分组结果：只用已完成且有 my_group 的数据走 UI。
    result_entry = None
    result_data = None
    for entry in entries:
        if entry["group_status"] != "已完成":
            continue
        res = api_get(page, "/legacy/api/activities/" + quote(entry["rid"], safe="") + "/group/result")
        data = res.get("data") if isinstance(res.get("data"), dict) else {}
        if res.get("status") == 200 and int(data.get("my_group") or 0) > 0:
            result_entry, result_data = entry, data
            break
        skip_note(
            f"group: 分组结果接口未给出可展示分组 {entry['rid']} status={res.get('status')} "
            f"body={res.get('body') or data.get('error') or ''!r}"
        )

    if result_entry is None:
        statuses = ",".join(f"{e['rid']}:{e['group_status'] or '空'}" for e in entries)
        skip_note(f"group: 当前账号没有已完成且可展示的分组结果（{statuses}），跳过结果页 UI")
        return

    ensure_my_activities_page(page)
    card = find_activity_card(page, result_entry["name"])
    check(card is not None, f"我的活动 UI 找不到已完成分组活动：{result_entry['name']!r}")
    result_btn = card.locator("button").filter(has_text="查看分组结果").first
    check(result_btn.count() > 0, f"已完成分组活动卡片缺少「查看分组结果」按钮：{result_entry['name']!r}")
    click_el(page, result_btn, f"查看分组结果 {result_entry['name']}")
    wait_page(page, "group_result")
    wait_proxy(page, "p.page === 'group_result' && p.groupResultLoading === false", 20000, "分组结果加载")
    try:
        page.locator(".group-result-header .group-number, .tab-main .van-empty").first.wait_for(
            state="visible", timeout=15000
        )
    except PlaywrightTimeoutError:
        raise StageFailure(f"分组结果页未渲染组号或空态；{page_debug(page)}") from None
    my_group = int(result_data.get("my_group") or 0)
    check(my_group > 0, f"分组结果 my_group 异常：{result_data}")
    group_number = page.locator(".group-number").first.inner_text().strip()
    check(f"第{my_group}组" in group_number, f"结果页组号 {group_number!r} 与接口 第{my_group}组 不一致")
    members = result_data.get("members") or []
    if members:
        check(page.locator(".group-member").count() == len(members),
              f"结果页成员数 {page.locator('.group-member').count()} != 接口 {len(members)}")
    rounds = result_data.get("rounds") or []
    if len(rounds) > 1:
        check(page.locator(".round-tabs .round-tab").count() == len(rounds),
              f"结果页轮次 tab 数 != 接口 rounds={rounds}")
    shot(page, "06-group-result")
    print(f"  group-result: {result_entry['name']!r} {group_number}，成员 {len(members)} 人，rounds={rounds}")
    click_visible(page, ".back-nav", "分组结果返回")
    wait_proxy(page, "p.page !== 'group_result'", 15000, "离开分组结果页")
    page.wait_for_timeout(250)


def stage_points(page, ctx) -> None:
    goto_main(page, "我的", "profile")
    wait_visible(page, ".profile-header", "我的页")
    row = page.locator(".profile-card-row").filter(has_text="我的麦穗").first
    wait_visible_locator(page, row, "我的麦穗入口")
    row_text = row.inner_text()
    check(re.search(r"\d+\s*穗", row_text) is not None, f"我的页麦穗入口未显示余额：{row_text!r}")
    click_el(page, row, "我的麦穗")
    wait_page(page, "points")
    wait_proxy(
        page,
        "p.page === 'points' && p.pointsLoaded === true && p.pointsRulesLoaded === true && p.loadingPoints === false",
        25000,
        "麦穗页加载",
    )
    wait_visible(page, ".points-card", "麦穗卡片")
    wait_visible(page, ".points-balance", "麦穗余额")
    balance = int(proxy(page, "p.pointsBalance || 0"))
    balance_text = page.locator(".points-balance").inner_text()
    m = re.search(r"(\d+)\s*穗", balance_text)
    check(m is not None and int(m.group(1)) == balance, f"麦穗余额 UI {balance_text!r} != proxy {balance}")
    sub_text = page.locator(".points-sub").inner_text()
    check("累计获得" in sub_text and "累计消耗" in sub_text, f"麦穗累计信息缺失：{sub_text!r}")
    actions = [t.strip() for t in page.locator(".points-actions button").all_inner_texts()]
    for label in ("兑换", "规则说明", "邀请好友"):
        check(any(label == a for a in actions), f"麦穗操作按钮缺少「{label}」：{actions}")
    entries = proxy(page, "p.pointsEntries || []")
    if entries:
        check(page.locator(".points-entry").count() == len(entries),
              f"麦穗明细行数 {page.locator('.points-entry').count()} != {len(entries)}")
    else:
        empty = page.locator(".van-empty").filter(has_text="还没有麦穗记录").first
        wait_visible_locator(page, empty, "麦穗明细空态")
    shot(page, "07-points")

    me = api_assert_ok(page, "/legacy/api/points/me", "麦穗 me")
    rules = api_assert_ok(page, "/legacy/api/points/rules", "麦穗规则")
    check(int(me.get("balance", -1)) == balance, f"points/me balance={me.get('balance')} != UI {balance}")
    rule_items = rules.get("items") or []
    check(len(rule_items) >= 1, "points/rules 没有可兑换条目")

    # 规则说明弹窗
    rules_btn = page.locator(".points-actions button").filter(has_text="规则说明").first
    click_el(page, rules_btn, "麦穗规则说明")
    wait_proxy(page, "p.showPointsRules === true && p.pointsRulesLoaded === true", 10000, "麦穗规则弹窗")
    rules_dialog = page.locator(".van-dialog:visible").filter(has_text="麦穗规则").first
    wait_visible_locator(page, rules_dialog, "麦穗规则弹窗")
    dialog_text = rules_dialog.inner_text()
    check("怎么获得" in dialog_text and "能换什么" in dialog_text, f"麦穗规则内容不完整：{dialog_text[:120]!r}")
    check(rules_dialog.locator(".points-rules-line").count() >= 2, "麦穗规则缺少获得/兑换行")
    rule_notes = proxy(page, "(p.pointsRules && p.pointsRules.notes) || []")
    if rule_notes:
        check(rules_dialog.locator(".points-rules-note").count() == len(rule_notes),
              "麦穗规则说明条数与接口 notes 不一致")
    shot(page, "07-points-rules")
    click_el(page, rules_dialog.locator(".invite-close").first, "关闭麦穗规则")
    wait_proxy(page, "p.showPointsRules === false", 8000, "麦穗规则关闭")
    wait_no_visible(page, ".van-dialog", "关闭麦穗规则")

    # 兑换面板：只打开查看条目/置灰态，不点条目、不调用兑换。
    redeem_btn = page.locator(".points-actions button").filter(has_text="兑换").first
    click_el(page, redeem_btn, "打开兑换面板")
    wait_proxy(page, "p.showRedeemPanel === true", 8000, "兑换面板打开")
    panel = page.locator(".redeem-panel:visible").first
    wait_visible_locator(page, panel, "兑换面板")
    panel_items = proxy(page, "(p.redeemPanelItems || [])")
    if panel_items:
        wait_visible_locator(page, panel.locator(".redeem-item").first, "兑换条目", 10000)
    check(panel.locator(".redeem-item").count() == len(panel_items),
          f"兑换面板条目数 {panel.locator('.redeem-item').count()} != rules {len(panel_items)}")
    header = panel.locator(".picker-header").inner_text()
    check("兑换麦穗" in header and "穗" in header, f"兑换面板头部异常：{header!r}")
    expected_disabled = sum(
        1 for it in panel_items if balance < int(it.get("cost") or 0)
    )
    disabled_count = panel.locator(".redeem-item.disabled").count()
    check(disabled_count == expected_disabled,
          f"兑换条目置灰数 {disabled_count} != 余额不足条目数 {expected_disabled}")
    shot(page, "07-points-redeem")
    cancel_btn = panel.locator(".picker-header span").filter(has_text="取消").first
    click_el(page, cancel_btn, "关闭兑换面板")
    wait_proxy(page, "p.showRedeemPanel === false", 8000, "兑换面板关闭")
    wait_no_visible(page, ".redeem-panel", "关闭兑换面板")

    # 兑换记录
    link = page.locator(".section-title .theme-color").filter(has_text="兑换记录").first
    click_el(page, link, "兑换记录")
    wait_proxy(page, "p.showRedemptions === true && p.loadingRedemptions === false", 15000, "兑换记录加载")
    panel = page.locator(".redeem-panel:visible").first
    wait_visible_locator(page, panel, "兑换记录面板")
    header = panel.locator(".picker-header").inner_text()
    check("兑换记录" in header and "穗" in header, f"兑换记录头部异常：{header!r}")
    try:
        panel.locator(".redeem-order, .van-empty").first.wait_for(state="visible", timeout=15000)
    except PlaywrightTimeoutError:
        raise StageFailure(f"兑换记录未渲染订单或空态；{page_debug(page)}") from None
    redemptions = proxy(page, "p.redemptionsList || []")
    check(panel.locator(".redeem-order").count() == len(redemptions),
          f"兑换记录行数 {panel.locator('.redeem-order').count()} != {len(redemptions)}")
    if not redemptions:
        check("还没有兑换过" in panel.inner_text(), "兑换记录空态文案异常")
    shot(page, "07-points-redemptions")
    close_btn = panel.locator(".picker-header span").filter(has_text="关闭").first
    click_el(page, close_btn, "关闭兑换记录")
    wait_proxy(page, "p.showRedemptions === false", 8000, "兑换记录关闭")
    wait_no_visible(page, ".redeem-panel", "关闭兑换记录")

    # 邀请好友弹窗（只读）
    invite_btn = page.locator(".points-actions button").filter(has_text="邀请好友").first
    click_el(page, invite_btn, "邀请好友")
    wait_proxy(page, "p.showInviteDialog === true && p.inviteLoaded === true", 15000, "邀请信息加载")
    invite_dialog = page.locator(".van-dialog:visible").filter(has_text="邀请好友得麦穗").first
    wait_visible_locator(page, invite_dialog, "邀请好友弹窗")
    check("麦穗" in invite_dialog.inner_text(), "邀请好友弹窗缺少麦穗说明")
    link_box = invite_dialog.locator(".invite-link-box").first
    wait_visible_locator(page, link_box, "邀请文案")
    check(bool(link_box.inner_text().strip()), "邀请文案为空")
    if invite_dialog.locator(".invite-progress").count():
        check(invite_dialog.locator(".invite-progress-item").count() >= 3, "邀请进度项不足")
    shot(page, "07-points-invite")
    click_el(page, invite_dialog.locator(".invite-close").first, "关闭邀请好友弹窗")
    wait_proxy(page, "p.showInviteDialog === false", 8000, "邀请好友弹窗关闭")
    wait_no_visible(page, ".van-dialog", "关闭邀请好友弹窗")

    click_visible(page, ".back-nav", "麦穗返回")
    wait_page(page, "profile")
    wait_visible(page, ".profile-header", "返回我的页")
    print(f"  points: balance={balance} earned={proxy(page, 'p.pointsEarned || 0')} "
          f"entries={len(entries)} rules={len(rule_items)}（规则/兑换面板/兑换记录/邀请均只读验证）")


# ---------------------------------------------------------------- main


def main(argv: list[str] | None = None) -> int:
    argv = list(sys.argv[1:] if argv is None else argv)
    if any(arg in ("-h", "--help") for arg in argv):
        print(__doc__)
        return 0
    strict = os.environ.get("E2E_STRICT", "").strip().lower() in ("1", "true", "yes", "on")
    if "--strict" in argv:
        strict = True
        argv = [arg for arg in argv if arg != "--strict"]
    SKIPS.clear()
    cookie = resolve_cookie()
    parsed = urlparse(BASE)
    if not parsed.scheme or not parsed.netloc:
        sys.exit(f"BASE_URL 非法：{BASE!r}")
    try:
        scale = float(os.environ.get("E2E_DEVICE_SCALE_FACTOR", "2") or "2")
    except ValueError:
        sys.exit("E2E_DEVICE_SCALE_FACTOR 应为数字")
    print(f"e2e main chain: base={BASE} viewport={VIEWPORT['width']}x{VIEWPORT['height']} shots={SHOT_DIR}")
    SHOT_DIR.mkdir(parents=True, exist_ok=True)

    stages = [
        ("1-startup", stage_startup),
        ("2-cards", stage_cards),
        ("3-like-praise", stage_like_praise),
        ("4-comment", stage_comment),
        ("5-activity", stage_activity),
        ("6-group", stage_group),
        ("7-points", stage_points),
    ]
    failures: list[str] = []
    passed_stages = 0
    context = None
    browser = None
    try:
        with sync_playwright() as pw:
            browser = pw.chromium.launch(headless=True, args=["--no-sandbox"])
            context = browser.new_context(
                viewport=dict(VIEWPORT),
                device_scale_factor=scale,
                locale="zh-CN",
                is_mobile=True,
                has_touch=True,
                bypass_csp=True,
            )
            context.add_cookies(
                [{
                    "name": "yxq_session",
                    "value": cookie,
                    "url": BASE,
                    "httpOnly": True,
                    "sameSite": "Lax",
                }]
            )
            context.add_init_script(INIT_SCRIPT)
            page = context.new_page()
            probe = Probe(page)

            for name, fn in stages:
                print(f"\n=== stage {name} ===", flush=True)
                try:
                    fn(page, context)
                    errs = probe.drain()
                    if errs:
                        raise StageFailure(f"console/pageerror: {errs[:4]}")
                    passed_stages += 1
                    print(f"PASS stage {name}", flush=True)
                except Exception as exc:  # noqa: BLE001 - 逐阶段记录并用干净根页恢复
                    errs = probe.drain()
                    msg = str(exc)
                    if errs:
                        tail = f"；console/pageerror={errs[:3]}"
                        msg = msg if "console/pageerror" in msg else msg + tail
                    failures.append(f"{name}: {msg}")
                    print(f"FAIL stage {name}: {msg}", flush=True)
                    shot(page, f"fail-{name}")
                    if name == "1-startup":
                        break
                    try:
                        recover_root(page)
                    except Exception as rexc:  # noqa: BLE001
                        failures.append(f"recover after {name}: {rexc}")
                        print(f"FAIL recover after {name}: {rexc}", flush=True)
                        break
            if context is not None:
                context.close()
                context = None
            browser.close()
            browser = None
    except Exception as exc:  # noqa: BLE001 - Playwright 启动/浏览器级错误
        failures.append(f"fatal: {exc}")
        print(f"FAIL fatal: {exc}", flush=True)
    finally:
        try:
            if context is not None:
                context.close()
            if browser is not None:
                browser.close()
        except Exception:  # noqa: BLE001
            pass

    print("\n=== 汇总 ===")
    if SKIPS:
        print(f"SKIP 列表（{len(SKIPS)} 项）：")
        for item in SKIPS:
            print(f"  - {item}")
    if failures:
        for item in failures:
            print(f"FAIL {item}")
        print(f"screenshots: {SHOT_DIR}")
        return 1
    skip_text = "; ".join(SKIPS) if SKIPS else "无"
    print(f"PASS 主链路: {passed_stages} 阶段通过，{len(SKIPS)} 项 SKIP: {skip_text}；screenshots: {SHOT_DIR}")
    if strict and SKIPS:
        print(f"E2E_STRICT：存在 {len(SKIPS)} 项 SKIP，退出码 3")
        return 3
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
