# 现行决策（DECISIONS）

<!-- doc-meta
owner: maintainer
status: current
last_verified: 2026-12-19
sources: []
-->

> 只记「今天仍约束代码/部署/验收」的判断：决策、why、不要做、验证入口。
> 机械事实看 code/config/Makefile；历史看 git log（旧编号 34–44 映射见旧版）；进度看 STATUS；验收看 PRODUCT。
> 一个行为只留一条；同日多条合并；不写批次/日期标题。

## 1. 安全与数据

### 1.1 身份与门禁
- 决策：迁移用户 `id_card_valid=false` 不 grandfather；observer 只豁免 `has_face`，不豁免身份证（身份证曾是上线阻断，不能伪造 `id_valid=true`）。资料页可补填 18 位（校验位、18+、`id_card_hash` 唯一）；生日为空或不一致时以证内生日静默更正并审计。非豁免用户访问 `/legacy/api/*`、`/app`、`/admin` 返回 403 `id_card_required`；白名单仅首页/版本/埋点/资料/me/通知/改密/退出/mutual。
- 不要做：不批量 grandfather、不手工改库、不把明文身份证写日志（只记后四位）。验证：`TestIntegrationIDCardGateAndBackfill`、`TestIntegrationObserverStillBlockedByIDCard`。

### 1.2 媒体与授权
- 决策：R2 私有，浏览器只经 `/media/{id}`；上传入库统一 JPEG（HEIC 先 ispe 预检再 `heif-convert`，原始 HEIC 不留；透明填白、GIF 首帧）；单张 10MiB/8000px/12.5MP、并发 1；重编码按 EXIF/eXIf auto-orient 并去 EXIF/GPS/XMP（照片是私人物品；不信任 Content-Type，必须 sniff+decode；iPhone 12MP 必须可通过）。照片授权默认拒绝，按 viewer 发短时 grant（15 分钟）；放行本人、管理员、任一方向有效喜欢（含互喜）、未取消的同活动报名、消息对手方；匿名 401、无权/不存在 404、禁用 403，矩阵见测试。删除只删本人 attachment；非属主删最后一张保留 media/R2。
- 决策：牌堆/公开资料未授权时返回 200 + 空 photos/thumb/meta，不复用 media 级关系或其他画廊 grant；多实例前改共享 grant 或 HMAC 签名 URL。
- 决策：缩略图 WebP 衍生图（512/首屏 420/768/1024，`cwebp` q80，上传后台生成、历史用 `thumbwarm -variants` 回填）只按 `Accept` 显式 `image/webp` 协商，ETag 分格式并 `Vary: Accept`；JPEG 始终兜底；`WEBP_ENABLED=false` 或缺 `cwebp` 时 URL/HTML/响应保持旧行为；不做 AVIF。验证：`TestAcceptsWebP`、`TestServeThumbWebPNegotiation`、`TestServeMediaHeroWebPNegotiation`、`TestWebPEncoderCommandFailure`。
- 不要做：不把 R2 URL/key 给前端或日志；不跳过重编码；不恢复 12MP 旧上限；不批量重写历史原图；不整体放宽 `/media/{id}`（仅 broadcasts 引用例外）。验证：`TestProcessAcceptsIPhone12MP`、`TestProcessStripsEXIFAndAppliesOrientation`、`TestIntegrationProfileSharedMediaDelete`、`TestIntegrationCardPhotoAuthorizationMatrix`。

### 1.3 腾讯合规与照片配额
- 决策：腾讯图片合规同步调用、fail-open，只决定 `has_face`；`facebackfill -all` 需显式 `TENCENT_FACE_BACKFILL=true`（按次计费）；任一腾讯开关为 true 时缺凭证拒绝运行；fail-open skip 仍记 `face_checked`，`unchecked=0` ≠ 已判定。
- 决策：照片按账号/自然日配额（默认 10/0 关闭，429 `photo_daily_limit`），跨上海午夜重置；注册按提交张数一次性计入、不足整笔回滚，删除不返还（补齐 v1 `photo_quota.py`，不新增队列）。
- 不要做：不静默回填；不重试；不把合规失败当注册失败；不绕过配额。验证：`TestIntegrationTencentComplianceBlocksHasFace`、`TestIntegrationPhotoQuotaDailyLimit`、`TestIntegrationPhotoQuotaCrossesShanghaiMidnight`。

### 1.4 Session、activation 与 CSRF
- 决策：session/activation token 32B CSPRNG，DB 只存 SHA-256；cookie HttpOnly/SameSite=Lax/Secure；CSRF 用 HMAC double-submit（表单 hidden、JSON `X-CSRF-Token`）；activation 24h 一次性、列锁+交易、明文只输出一次；token 走 URL query 时全站 `Referrer-Policy: no-referrer`、页面 `no-store`。壳 bootstrap 递归剔除 phone/wechat/id_card；互喜微信号只从 `no-store` 的 `/legacy/api/likes/me` 取。
- 不要做：不把明文 token/session 写日志或边缘缓存；不在 cookie 放权限；不把联系方式内联进可缓存壳。验证：`TestSanitizeBootstrapStripsSensitiveKeys`；登录/启用/退出轮换与写请求 CSRF 测试。

### 1.5 管理台权限
- 决策：临时密码/停用/恢复/审核对同级或上级仅 `super_admin` 可执行；临时密码还需 `user.manage`；`approve/reject` 只接受 pending/rejected；handler 与 DB 双重校验；最后一位 super_admin 不可删。
- 决策：observer 视图/活动名单开关以 DB 实时校验为准且列表与详情一致，observer 只读（含留言删除/举报）；业务 GET 无写副作用（审计查看/导出写 `admin.audit.view/export` 行除外），写操作只走 POST+CSRF；`native_admin` 服务端校验权限与参数；审计 CSV 转义公式/引号防注入；举报处理 SSR/API/legacy 共用收尾（审计 + 通知举报人/被删留言作者）；管理台 iframe 缺会话/失效渲染管理错误页（仅 401 给 Relogin 顶层链接），顶层仍 303。
- 不要做：不让 admin 重置同级/上级；不让 reviewer 停用 active；不跳过审计。验证：`TestIntegrationAdminPrivilegeBoundaries`、`TestIntegrationAdminRBAC`。

## 2. 产品行为

### 2.1 相互喜欢与微信号
- 决策：注册必填微信号；双方都就绪（微信号 + `contact_consent=true`）后 mutual API 才返回对方微信号并给双方发通知（按 pair+收件人去重）；未就绪只返回 `wechat_required`/`wechat_status`，不泄露匿名喜欢者。
- 不要做：不在未同意时返回微信号；不把微信号放进可缓存壳。验证：`TestIntegrationMutualWechatExchange`、`TestIntegrationMutualWechatDoesNotLeakAnonymousLike`、`TestMutualAPIContactConsent`。

### 2.2 每周推荐位（D10）
- 决策：`cmd/server` 启动补跑 + 整点检查，不新增常驻进程；每人每 ISO 周 7 条（必显更多时取 max；候选不足可少），推荐对象置顶并 `recommended=true`；管理端只读汇总 + 手动重跑（`matching.run` + CSRF + 审计），不展示必显原因。
- 不要做：不新增调度进程；不展示必显原因；不改变 v1 parity 分配口径。验证：`TestIntegrationWeeklyRecommendations`、`TestIntegrationWeeklyRecommendationsOnCards`。

### 2.3 活动、签到与脱单
- 决策：活动「已结束」由时间派生（仅报名中/已满员且 `end_at <= now`）；现场签到要求 4 位码，未签到/未到不得进入志愿选择，前端只看签到状态，后端 `loadSignupGate` 权威；`can_self_signin` 还需已设 4 位码。脱单 gate 只算未结束的「已报名」。分组与一对一共用 `group_selections`、入口互斥；志愿选择入口在任一模式开启时可用，分组结果仅对分组模式开放。
- 决策：已结束/已取消隐藏；`group_flag`/`onetoone_flag=否` 时 result/chat 返回 409 `activity_ended`/`onetoone_disabled`；DB flags 不改，管理台仍可管理。
- 不要做：不把历史报名当永久阻塞；不在无签到码时展示可用签到入口；不因「可自助签到」放宽志愿门槛。验证：`TestCanSelfSigninBoundaries`、`TestIntegrationActivityAutoEndUserViews`、`TestIntegrationEndedSignupDoesNotBlockMatched`。

### 2.4 公开页、登录与注册
- 决策：匿名公开 GET 页除 `<title>` 外源码 0 汉字（POST 表单错误、内部 500、管理台错误页例外）；`/welcome` 301 首页，独立 `/login` 并入首页弹框（`GET /login` 303 `/?login=1`，POST 契约不变）；注册地区省-市/市-区级联且必填，行业/来源纯文本，身份证 18+ 即时校验，单字段单错误（生日与证内不一致静默更正），照片 3–9 张/首张封面/10MB，小天使二维码后台管理（`/angel-qr`，720px JPEG q92）。
- 不要做：不把中文写回公开页；不恢复二维码到首页；不恢复 `/welcome` 或独立登录页；不把身份证改回选填。验证：`TestPublicScanPagesAreHanFree`、`TestParseRegisterRegionFields`、`TestRegisterRegionsEndpoint`。

### 2.5 消息中心与广播
- 决策：消息页默认动态流 + 喜欢/留言子页；收到留言 = 卡上留言 + 回复我的留言，已读存 `message_reads`；tabbar 红点 = 非留言动态未读 + 收到留言未读（message 通知不重复计数），管理员待办也计入；单条/全部已读/清空持久，清空写 `notifications.cleared_at` 不删行；发送喜欢/留言也写 sender-side 已读动态；卡上留言和回复可点进留言串高亮，纯结果类通知不跳转。全员图文广播只经 `/admin/broadcasts`（`content.moderate`），写 broadcasts + 批量 notifications + 审计；注册审核、举报、反馈、兑换等管理员待办同时写入管理员动态（notifications），点击进入对应处理队列。
- 不要做：不用 `notifications.read_at` 冒充已读；不删行清空；清空不得清除收到留言未读；不整体放宽 `/media/{id}`；不假设 `legacy_open_id` 唯一。验证：`TestIntegrationMessageInboxAndNotifications`、`TestIntegrationLegacyMessageInboxHTTP`、`TestIntegrationAdminBroadcast`、`TestIntegrationFindUserByDuplicateLegacyOpenID`。

### 2.6 牵线筛选：现居/家乡省份多选
- 决策：牵线筛选只加「现居省份」「家乡省份」两个**省份多选**（不选=不限），不做城市多选/省内城市细化；省份选择器默认折叠且展开/收起箭头随状态切换，触摸滚动到列表边界后继续拖动会接力滚动筛选面板；选项按公开资料估算的天主教徒规模排序（广东置顶，港澳台因统计口径与用户来源排在末尾）；后端把省份 code 展开成该省城市的 canonical/全名/短名集合，用 `u.city = ANY(...)` / `u.native_place = ANY(...)` 匹配，兼容 v1 遗留短名（如「深圳」）与新注册 canonical（「广东深圳」）；两条件 AND，未知 code 忽略。
- 数据前置：staging 已用 `cmd/regionfix` 把 `city`/`native_place`/`church_location` 全部规范化为数据集合法值；生产迁移时先跑同一工具再开放硬筛。
- 不要做：不按 `LIKE '广东%'` 直接匹配（会漏 v1 短名）；不做城市多选；不把省份筛选做成排序权重。验证：`TestIntegrationCardsProvinceFilter`、`TestIntegrationCardFiltersByProvinceValues`、`TestCardFilterProvinceExpansion`。

### 2.7 牵线爱心光晕与全览模式
- 决策：停在「牵线」tab 时底栏爱心持续光晕（CSS 心跳：图标 `yxqHeartBeat` 2.4s + 径向 halo `yxqHeartHalo`，仅 `page==='cards'` 挂 `.tab-heart-live`；光晕包含块固定在图标 wrapper；`prefers-reduced-motion` 只留静态光晕）。已在牵线时**再点一次** tab、或在牵线卡上**向上/向下滑**进入全览：进入是**跟手过场**——全览页从手势方向盖上来（上滑从下、下滑从上），牵线页本身也同向位移、轻微缩小并变暗（底栏同步位移），拖过阈值松手才切换、未过阈值回弹；点 tab 也走同一段上滑动画。卡内资料/留言未滚到边界时不抢手势，到边界后才接管。独立子页 `cards_overview`（隐藏底栏、页头返回），按注册时间倒序（`u.id DESC`，最新在前），滚动分页 30 条/页；子页铺满视口（负 margin 收回 `#app` 的底栏预留，不留底部空白带）。
- 全览交互：网格 tile 支持多图左右滑动（滑动切换、滑动后抑制误点）；点 tile 打开全屏浮层（浮层卡支持左右滑切换上/下一位，全览网格会用 rAF 平滑滚动到当前卡；收起沿用 popup 动画，拖拽位移不在收起前复位）（卡外保留暗色留白，点卡外或下滑收卡；下滑仅在资料/留言内容已到顶时接管，滚动中不误收），浮层内**直接复用 deck 的 `.swipe-card` 结构与样式**：多图滑动/点开大图查看器、人脸 `objectPosition`（overview API 带与 deck 同格式的 `faces`，复用 `computeFaceCrop`）、资料/留言 tab（留言串、回复、删除/举报、发送框）、悬浮的反馈/点赞/爱心（沿用 deck 的额度/隐私/observer 规则）；浮层关闭后列表与滚动位置不变。滑图只吞掉滑动本身的那次 click；轻点在 touchend/mouseup 直接开卡（不依赖浏览器补发 click），滑动后可立即点卡；列表项随身携带完整卡面（display_fields/photos/photos_orig/photos_meta/faces），浮层打开即完整，不逐卡请求 public。全览列表到顶继续下拉、到底且无更多继续上滑，都会跟手回到牵线：全览页随手指滑走，下面已渲染好的牵线页（含底栏预览）也同向跟手回到原位，过阈值松手才返回；返回键同样下滑离场。回到牵线时卡片直接在最终位置出现，不重播上一次切卡的滑入动画（切卡方向类 320ms 后自动清掉，页内切卡动画保留）。过场提交后用 `vp-none` 直达目标页，避免再叠一层默认转场。筛选复用牵线筛选面板，但**独立 store（`overviewFilter`）**：全览筛选不动牵线筛选（反之亦然），两处各自应用/清除、各自重载；字段与参数同 deck（`parseCardFilter` + `gender`），两处面板都支持 Enter 应用。全览页头不再显示「已按牵线筛选展示」提示行（筛选按钮自身高亮）。
- 桌面滚动条：卡片资料/留言、全览网格、抽屉/列表等内层滚动区在桌面 Chrome/Edge 用 `scrollbar-color` + `::-webkit-scrollbar` 跟随日夜主题（暗色用亮色 thumb，轨道透明）；规则只在 `@media (hover:hover) and (pointer:fine)` 生效，不占首屏 critical。验证：全览 smoke 切 `van-theme-dark` 断言 `--yxq-scroll-thumb` 变亮。
- 全览边界：资格与牌堆完全一致（异性、`account_status=active` 即未脱单、有照片；observer 可看全性别）；接口 `GET /legacy/api/cards/overview` 返回与 deck 同构的卡面资料：`display_fields`、`photos`（缩略图）、`photos_orig`（原图）、`photos_meta`、`faces`、`liked/praised`；浮层打开即完整渲染，不再逐卡请求 public profile；分页并按 viewer 发 15 分钟照片 grant，不接 10s 读缓存。
- 不要做：不把全览做成第五个 tab 或浮层；不按推荐/随机/在线排序；不在瓦片里塞操作按钮（操作放在卡片浮层）；不返回微信号/身份证等敏感字段；不在全览里绕过 deck 的喜欢/点赞额度与 observer 限制。验证：`TestBuildCardOverviewItem`、`TestIntegrationCardsOverviewNewestFirst`、`tools/browser/cards_overview_smoke.py`。

## 3. 架构与交付

### 3.1 模块化单体 + PostgreSQL + R2
- 决策：单一 Go binary（config/db/auth/media/httpserver/platform），handler 不写 SQL（团队/流量未知；微服务/队列/Redis 增加部署与一致性成本）；PostgreSQL 唯一权威，R2 只存私有媒体；migration 只增不改，回滚 binary 不等于回滚 schema；生产大表索引另行走手工窗口。
- 不要做：不新增 Redis/消息队列/微服务/K8s；不以缓存作为正确性前提。验证：`go test ./...`；部署只需 binary + PostgreSQL + R2。

### 3.2 公开入口固定 server2 HK relay
- 决策：`next.nantou.love` DNS 指向 server2（HK），TLS 终止后回源 server1；server1 origin 只允许 server2 + localhost。理由：Cloudflare 橙云 IP 与 server1 美国 IP 均曾被运营商封锁。
- 不要做：DNS 不直指 server1；不开橙云；allow gate 用 `geo $realip_remote_addr`，不改回直接 `allow`。验证：直连 origin 403；公网 `/healthz` 200。

### 3.3 管理台：SSR + iframe
- 决策：管理台 Go SSR，只经用户 SPA 同源 iframe（`/admin?embed=1`）；顶层 document `/admin` 一律 303 `/?admin=1`；活动管理在 iframe 内 `/app?native_admin=1&p=group_admin` 复用 v1 原版；走 `/legacy/api/admin/*` 薄适配层 + 同步执行，不建 jobs 表/202 轮询；受权媒体串流为显式例外；RBAC/CSRF/审计沿用。
- 不要做：不恢复顶层 admin SSR/404；不新增第二套管理 UI；不重写用户端。验证：顶层 303；iframe SSR 200；`/api/admin/*` 走同一套 RBAC/CSRF/审计。

### 3.4 文档治理
- 决策：路由/env/migration/Makefile/目录以 code 为准，历史以 git log 为准；docs 只写意图、非目标、硬约束、验收、当前状态、现行决策、操作陷阱（AI 可直接读 code/git；复制机械事实会漂移并增加文档税）；同一事实只一个 owner，其他只链接。
- 不要做：不在 docs 写批次历史、旧快照、路由表、测试输出、重复部署命令。验证：`make docs-check`（预算 + 日期行检查）；fresh clone 按 AGENTS 找到入口；部署闸：仅 `docs/*`、`*.md` 算 docs-only 且仍过 CI（最近 code commit）+ Docs（当前 tip），`.team/*` 算代码；测试证据遇缺数据/服务未就绪显式记 SKIP，e2e 汇总列 SKIP 且 `E2E_STRICT=1` 退出 3，禁止写“全部通过”。

## 4. 性能与前端

### 4.1 首载预算与生成物
- 决策：首载 gzip 预算在 `tools/perf/budgets.json`，每项基线 +10%，超限 CI 红，只能手工改并走 Review；SPA 生成物提交仓库，部署/CI 不依赖 Node；`assetVersion` 由 `web/static` 内容哈希自动生成（`go generate`，见 `internal/assetversion`），CI 在 `generate` 之前校验生成物；admin CSS 不再用 `@import` 版本耦合；生成物走 `make spa-check`。
- 不要做：不改预算代替优化；不手改生成物；不手工 bump `assetVersion`；不给 admin CSS 加 `@import` 版本参数；不把 app.css/app.min.js/app.render.js 大段内联回壳；不退回 `vant.full.min.*`。验证：`make perf-budget`、`make spa-check`、`go run ./tools/assetversion -check`。

### 4.2 边缘、缓存与 SSE
- 决策：server2 upstream keepalive、`proxy_http_version 1.1`、TLS session ticket；server1 `/static/` gzip/identity 分键缓存；`/legacy/api` 禁止边缘 `proxy_cache`，cache key 不含 `$cookie_`；home/cards 10s 进程内读缓存 + 写后 epoch++；媒体 ETag/304；热索引 0008–0010 只增不改。通知 SSE 用 PostgreSQL `LISTEN/NOTIFY`（应用写通知/已读时同事务 `pg_notify`）+ 30s 兜底/15s 心跳。
- 不要做：不绕过 epoch；不把错误写进缓存；不恢复 SSE 轮询；多实例前先做 epoch pub/sub 与共享 fan-out。验证：`TestReadCache*`、`TestIntegrationLegacyHomeCardsReadCache`、`make perf-bench`、`tools/perf/check_nginx_guard.py`。
- 2026-12-19：匿名首页 CSS/JS 内联、登录 CSRF 改由 `/api/csrf` 按需发放；匿名响应 `public, max-age=0, s-maxage=15`（浏览器不缓存旧页、边缘 15s 微缓存，`$cookie_yxq_session` bypass，不加 Vary Cookie 以免碎片化）；SPA 壳服务端剥离构建期 `#app` 模板，CSP `script-src` 改 per-response sha256（`style-src 'unsafe-inline'` 保留给 Vue/Vant 动态样式）；HSTS 加 `includeSubDomains`；只读 upstream `yxq_origin_read` 双 peer 仅用于 `location = /` 与 `/static/` 的 GET/HEAD retry（`tries=2`、45–50s、max_fails=0），通用 `/` 单 peer 不重试（防 PUT/DELETE 重放）。验证：`TestIntegrationPublicHomeAndLoginEntry`、`public_home_smoke.py`、`make perf-budget`。
- 2026-12-19：`weekly_recommendations` 只留当前周+上一周，旧周在生成事务内归档到 `weekly_recommendations_archive`（0018）；`profile_photos/notifications/sessions/pii_rotation` autovacuum 阈值 0.05/50；删 `notifications_user_created_idx`、`notifications_user_unread_idx`、`likes_initiator_month_idx` 三个冗余索引；legacy/PK 索引保留到 v1→v2 生产迁移后。验证：`TestIntegrationWeeklyRecommendationPruneArchivesOldWeeks`、`migrate_integration_test`。

### 4.3 SPA 历史栈与前端不变量
- 决策：顶层 SPA 默认虚拟历史栈（`pushHistory`/`hist.replace`/`handleBack`），`native_admin` 与 `?history=legacy` 例外；照片变更同步本人卡/牌堆；门禁返回栈保留父级 tab；大图 viewer 用 `photos_meta` 定框、缩图先显原图后升；**大图打开（含打开中遮罩）时方向键只翻图，不切底层卡片**；卡面照片滑动后快速轻点也必须立即打开大图（触摸 touchend 直接打开，兼容 mouse click 只吞一次）；卡面资料/留言切换为左右滑动过渡，我的页匿名/实名额度文案同换行；签到/匹配入口见 §2.3；详细规则在 `web/AGENTS.md`。
- 不要做：不直接调用 `window.history.*`；不删启动哨兵；不改 `native_admin` 历史语义。验证：`no_history_smoke.py`、`spa_user_fixes_smoke.py`、`TestIntegrationLegacyHomeSelfCard`。

### 4.4 首屏交接与启动预取
- 决策：三个主脚本并行下载、首帧后启动；hero 在 App 骨架挂载后立即交接（不等数据/首卡绘制，不再用 2s + 长任务静默）；启动骨架的 tabbar 可点并按目标 tab 排队，数据就绪后自动切过去；公开首页在 idle/打开登录弹框时预取 SPA 资源（Save-Data/2g 跳过）。不要做：不把 hero 当加载闸门；不恢复 2s notBefore/长任务静默；不恢复静态岛/品牌启动页。验证：`tools/browser/perf_boot.py`、`tools/browser/app_hero_deck_smoke.py`、`tools/browser/tab_first_load_smoke.py`。

## 5. 不要复活

- 顶层 `/admin` SSR/404；第二套管理 UI；`/welcome` 独立页；首页二维码；公开页源码中文；`/legacy/api` 边缘缓存；`$cookie_` 进 cache key；`vant.full.min.*`；未预编译模板；手改生成物。
- Redis/队列/微服务/K8s；飞书 runtime；第二套用户 UI；短信 OTP；品牌启动页/静态岛；首卡引导气泡；未授权生产部署；批量 grandfather 身份证；静默回填腾讯合规。

## 6. 新增决策

- 先确认是否真的改变现行行为；一个行为一条，同日合并，不写日期批次；产品/验收/安全/权限/数据先取得 PM 或 Auditor 同意；细节放测试/局部 AGENTS，本文档只留 why 与指针。

## 7. 2026-11-07 安全与合规整改（PM 批准全量收口）

- 依赖：Go 1.25 + pgx 5.9.2 / x/image 0.45 / x/text 0.41；CI 跑 govulncheck。why：`/register` 在匿名阶段解码用户图片，x/image 解码器 OOM/panic 是公开 DoS 面。
- 身份证密钥：`PII_SECRET` 独立于 `SESSION_SECRET`，AES 与去重 HMAC 使用不同派生钥；`cmd/piirotate` 仅准备需轮换行（已用新钥的计入 already 跳过），autodeploy 切换前先 `-dry-run`，rotate>0 才 stop→backup→migrate→piirotate→start，rotate=0 只 migrate→restart；`.pii_rotating` 进行中标记阻断回滚、健康后清除，`.pii_rotated` 仅信息不阻断 post-split 回滚。why：单钥跨用途 + 泄露后全量 PII 失守，且避免每次部署停服全库 dump/永久阻断回滚。
- 注册同意：`privacy_consent` 必选、落 `privacy_consent_at/version`；微信号展示同意（`contact_consent`）单独可选，不再硬编码 true。
- 管理台：`ADMIN_SESSION_TTL` 默认 0（不额外限制）；见 §8。why：管理台与用户同源同 cookie；8h 绝对年龄会把仍有效的用户会话判成 401，而 `/login` 对已登录用户 303 回 `/`，形成「过期→重新登录→再过期」死循环（2026-11-10 PM 报障）。
- 登录锁定：5 次后指数退避（1s…5min），锁定期间正确密码仍可登录且不延长锁定。why：防止知道手机号的人定向永久锁号。SSE：4 条快照查询合并为 1 条；单账号最多 3 条流；Shutdown 主动发 `reconnect`。why：在线用户空转查询与部署硬断。
- 活动名单：`ACTIVITY_ROSTER_ENABLED` 默认 false（只显示人数）。why：婚恋资料默认最小暴露；需要公开名单时显式打开。
- 迁移：生产 `AUTO_MIGRATE=false`，autodeploy 先跑 `bin/migrate`；`seed`/`token`/`facebackfill` 等运维 CLI 也仅在 `AUTO_MIGRATE=true` 时自行 migrate；`schema_migrations` 存 sha256。why：DDL 与发布解耦，改名/改内容可检测。
- 不做：缩短媒体缓存（PM 决定保持缩略图 24h/原图 1h）；管理台独立子域（需要 DNS/TLS，另批）；HSTS preload（不可逆承诺）。

## 8. 2026-11-10 会话保持（PM 要求）
- 决策：用户 session 默认 `SESSION_TTL=87600h`（10 年），剩余不足一半时按 DB 时钟滑动续期；活跃请求在非公开缓存响应上刷新 cookie（认证响应强制 `private, no-store`，媒体除外），覆盖浏览器 400 天持久 cookie 上限。`ADMIN_SESSION_TTL` 默认 0（取消 8h 上限）。密码变更/管理员重置临时密码仍撤销其他 session；退出登录仍撤销当前 session。
- why：PM 要求「不要过期，除非密码变更」；实际是管理台 8h 上限 + `/login` 对有效用户 session 303，重新登录无法发生。安全权衡：cookie 被盗后长期有效，需更短窗口时显式设 TTL；401 判会话失效必须同时撤销 session 并清 cookie；完全 400 天不打开站点仍会被浏览器清 cookie。
- 验证：`TestAdminSessionFreshDisabled`、`TestIntegrationLegacyAdminStaleSessionClearsCookie`、`TestIntegrationSlidingSessionRefreshesCookie`、`TestIntegrationSessionCookieNotOnPublicCache`、`TestIntegrationExtendSession`；staging 部署后复测 9h 旧 session 管理 API 200 且重登录可达。
