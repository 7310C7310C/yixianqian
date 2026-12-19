# Staging runbook（next.nantou.love）

<!-- doc-meta
owner: maintainer
status: current
last_verified: 2026-12-19
sources:
  - deploy/**
  - .env.example
  - migrations/**
  - .github/workflows/ci.yml
  - internal/tencentface/**
  - internal/face/**
  - cmd/facebackfill/main.go
  - cmd/facebackfill/main_guard.go
  - cmd/marginsbackfill/main.go
  - tools/migrate_testapp.py
-->

> v2 专用；旧 `yixianqian-deploy` skill 只适用 v1。当前 staging 已越过 0005
> （人脸 migration；当前最大版本见 `docs/STATUS.md`），`unchecked=0`；
> 人脸首次上线已于 2026-10-22 完成，**不要回滚 pre-0005**。
> 当前阶段、P0 与缺口看 `docs/STATUS.md`；运行版本用 `/healthz` 查；本文件只写操作步骤与陷阱。

## 1. 拓扑与路径

```text
用户 → server2（HK, 45.125.16.205, nginx TLS）
      → server1（LA, 172.245.223.118, nginx TLS）
      → 127.0.0.1:8093（Go app）
      → PostgreSQL yixianqian_staging
      → R2 yixianqian-media-staging（app 代理串流，不直连）
```

- DNS：`next.nantou.love A 45.125.16.205`（server2，DNS-only）。
- server1 nginx：`/etc/nginx/sites-available/next.nantou.love`；allow：`/etc/nginx/conf.d/00-yxq-next-allow.conf`。
- server2 nginx：`/etc/nginx/sites-available/relay-next.conf` + `/etc/nginx/snippets/relay-next-proxy.conf`。
- 证书：server1 `/etc/ssl/yxq-next/{fullchain,privkey}.pem`；server2 `/etc/letsencrypt/live/next.nantou.love/`。
- app：`/opt/yixianqian-next/bin/server`；systemd `yixianqian-next-test.service`（User=yxq，127.0.0.1:8093）。
- DB `yixianqian_staging`（owner `yxq`，peer auth）；R2 `yixianqian-media-staging`（private）。
- 缩略图缓存：`/opt/yixianqian-next/cache/thumbs`（systemd `ProtectSystem=strict` 下必须在此路径）。

## 2. 部署

### 2.1 自动部署（默认）

server1 的 `yxq-autodeploy.timer` 每 60 秒检查 `origin/main`：

- 与 `/opt/yixianqian-next/deployed.sha` 相同 → 退出。
- 不同 → 要求该范围代码提交的 CI（`lint-build`/`unit`/`integration`）与 Docs 均 success；
  `integration` 用三个独立测试库并行跑 `internal/db` 与按测试名奇偶分片的
  `internal/httpserver`（各 `-p 1 -race`）；`lint-build` 不装 HEIC 转换器；`lint-build` 跑 `assetversion -check` → `go generate` → `static_brotli -check` → `spa-check`（版本/`.br`/生成物门禁）。
  再 gofmt/vet → 构建 server/migrate/piirotate → 备份 `server.prev` → 若 `PII_SECRET` 存在先 `piirotate.next -dry-run`：rotate=0 走 切换→migrate→restart（不停服/不备份/不轮换）；rotate>0 才 stop→pg_dump（root-only）→migrate→创建 `.pii_rotating`→piirotate→start。
- `.pii_rotating` 仅在 stop→pg_dump→migrate 全部成功后、执行 piirotate 前创建，新二进制健康后删除（成功部署也会清陈旧标记）；此前失败自动回滚旧 binary 并重启，只有本次轮换完成、piirotate 失败/状态不明或 `.pii_rotating` 存在时拒绝回滚；永久 `.pii_rotated` 仅作信息、不阻断 post-split 回滚。
- 失败不写 `deployed.sha`；切换后失败自动用 `server.prev` 回滚并重启（`bin/` 归 root:root 755/700，服务只读可执行；systemd 沙箱见 `deploy/systemd/`）。
- 部署闸：代码提交必须含 `Reviewed-By: <reviewer>`；`--force` 仅限回滚/热修；docs-only（`docs/*`、`*.md`，`.team/*` 不算）也过 CI（查最近 code commit）+ Docs（当前 tip）闸门，未就绪等下一轮、失败记录退避且不推进 `deployed.sha`，不构建不重启。
- 健康通过后 `warm_edge_cache` 经公网入口预热当版关键静态资源（br+gzip，失败不阻断）；失败退避 15 分钟（`/opt/yixianqian-next/autodeploy.failed`）；`--force` 立即重试。
- 边缘约定：server2 `location = /` 匿名首页 15s 微缓存（`Cache-Control: public, max-age=0, s-maxage=15`，无 Vary Cookie，session cookie bypass）；只读 upstream `yxq_origin_read` 同源双 peer（max_fails=0），仅 `location = /` 与 `/static/` 的 GET/HEAD retry（tries=2、timeout 45–50s，读超时 20s）；通用 `/` 单 peer 不重试（防 PUT/DELETE 重放）；HSTS 含 `includeSubDomains`；server2 `gzip_vary off` + `/static/` hide 上游 Vary 后统一单条、两缓存 location `proxy_ignore_headers Vary`（避免 br 与 "gzip, deflate, br" 分裂命中），首页沿用上游单条 Vary。数据约定：`weekly_recommendations` 只留当前周+上一周（旧周归档 `weekly_recommendations_archive`，0018；0019 在 yxq 角色存在时把归档表 owner 交给 yxq）；`profile_photos/notifications/sessions/pii_rotation` autovacuum 阈值 0.05/50；已删 `notifications_user_created_idx`、`notifications_user_unread_idx`、`likes_initiator_month_idx`。

```sh
make status                                          # healthz/deployed.sha/src/autodeploy/migrations/users/photos
tail -n 50 /var/log/yxq-autodeploy.log
/opt/yixianqian-next/autodeploy.sh --dry-run         # 只打印计划
systemctl stop yxq-autodeploy.timer                  # 紧急冻结；已在跑的一轮会跑完
```

人工回滚后必须把 `deployed.sha` 改成实际运行的提交，否则下一轮会重新部署 `origin/main`：

```sh
git -C /opt/yixianqian-next/src rev-parse <实际提交> > /opt/yixianqian-next/deployed.sha
```

### 2.2 手动部署（回滚/热修）

```sh
cd /opt/yixianqian-next/src
git -c safe.directory=/opt/yixianqian-next/src checkout -- .
git -c safe.directory=/opt/yixianqian-next/src pull --ff-only origin main
SHA=$(git -c safe.directory=/opt/yixianqian-next/src rev-parse --short HEAD)

gofmt -l .                      # 必须为空
go vet ./...

cp -f /opt/yixianqian-next/bin/server /opt/yixianqian-next/bin/server.prev
go build -buildvcs=false -trimpath \
  -ldflags "-X github.com/7310C7310C/yixianqian/internal/platform.Version=staging-$SHA" \
  -o /opt/yixianqian-next/bin/server.next ./cmd/server
go build -buildvcs=false -trimpath -o /opt/yixianqian-next/bin/migrate.next ./cmd/migrate
make ops-build                  # seed/token/facebackfill/thumbwarm/regionfix/mediaorphan/marginsbackfill → bin/
install -m 755 bin/seed bin/token bin/facebackfill bin/thumbwarm bin/regionfix bin/mediaorphan bin/marginsbackfill /opt/yixianqian-next/bin/
chown root:root /opt/yixianqian-next/bin/* && chmod 755 /opt/yixianqian-next/bin/*
mv /opt/yixianqian-next/bin/server.next /opt/yixianqian-next/bin/server
mv /opt/yixianqian-next/bin/migrate.next /opt/yixianqian-next/bin/migrate
sudo -u yxq bash -c 'set -a; . /opt/yixianqian-next/config/staging.cli.env; set +a; /opt/yixianqian-next/bin/migrate'
systemctl restart yixianqian-next-test
sleep 2
curl -sS https://next.nantou.love/healthz
```

- `-buildvcs=false`：源码归 `yxq`，root build 时避免 VCS ownership 失败。
- `staging.env` 由 systemd `EnvironmentFile` 读取（root 600）；CLI 用 `staging.cli.env`（yxq 600）。会话默认不再显式覆盖：`SESSION_TTL` 默认 10 年、`ADMIN_SESSION_TTL=0`（关闭 8h 上限）；回滚旧 binary 时保持不设置这两行即可恢复 30d/8h 默认。
- `AUTO_MIGRATE=false`：server 不再自动迁移；手工部署必须先跑新 `bin/migrate` 再 restart（自动部署已内置），migration 只增不改。
- 运维 binary（seed/token/facebackfill/thumbwarm/regionfix/mediaorphan/marginsbackfill）不随自动部署构建：需要时在源码目录跑 `make ops-build`，再把对应文件 `install` 到 `/opt/yixianqian-next/bin/`；`piirotate` 仍随部署构建（PII 轮换依赖）。
- 部署失败保留 `server.prev`；回滚见 §3。

## 3. 健康检查与回滚

```sh
# version 只在本机直连（无 X-Real-IP）返回，期望 staging-<最近一次代码部署提交>；公网只返回 status/db。
curl -sS http://127.0.0.1:8093/healthz
curl -sS https://next.nantou.love/healthz
# 注意：docs-only 提交只推进 deployed.sha，不重启；healthz 可能小于 repo HEAD。
systemctl status yixianqian-next-test --no-pager
journalctl -u yixianqian-next-test -n 50 --no-pager
```

回滚：

```sh
cd /opt/yixianqian-next
cp bin/server.prev bin/server
systemctl restart yixianqian-next-test
curl -sS https://next.nantou.love/healthz
```

- migration 只增不改；**只回滚到 post-split binary**，不要回滚 pre-split/0005 旧版；`.pii_rotated` 不阻断回滚，`.pii_rotating` 存在或本次轮换完成才拒绝回滚。
- 回滚 binary 不等于回滚 schema；不要删表/删列。消息中心回滚后旧 binary 不认 `cleared_at`/`message_reads`：已清空动态会重现、tabbar 徽标退回动态未读。

## 4. nginx、证书与请求体上限

```sh
# server1（repo 根目录）
TS=$(date +%Y%m%d-%H%M%S)
mkdir -p /var/backups/yxq-nginx
cp -a /etc/nginx/sites-available/next.nantou.love /var/backups/yxq-nginx/next.nantou.love.$TS 2>/dev/null || true
cp -a /etc/nginx/conf.d/00-yxq-next-allow.conf /var/backups/yxq-nginx/00-yxq-next-allow.conf.$TS 2>/dev/null || true
install -m 0644 deploy/nginx/conf.d/yxq-next-allow.conf /etc/nginx/conf.d/00-yxq-next-allow.conf
install -m 0644 deploy/nginx/next.nantou.love.conf /etc/nginx/sites-available/next.nantou.love
ln -sf /etc/nginx/sites-available/next.nantou.love /etc/nginx/sites-enabled/next.nantou.love
nginx -t && systemctl reload nginx

# server1 → server2 传输（server2 没有 repo 副本）
KEY=~/.ssh/yixianqian_relay
tar -C deploy/nginx -czf /tmp/yxq-nginx-next.tgz relay-next.conf snippets/relay-next-proxy.conf
scp -i "$KEY" /tmp/yxq-nginx-next.tgz root@45.125.16.205:/tmp/

# server2
TS=$(date +%Y%m%d-%H%M%S)
mkdir -p /var/backups/yxq-nginx /tmp/yxq-nginx-next
cp -a /etc/nginx/sites-available/relay-next.conf /var/backups/yxq-nginx/relay-next.conf.$TS 2>/dev/null || true
cp -a /etc/nginx/snippets/relay-next-proxy.conf /var/backups/yxq-nginx/relay-next-proxy.conf.$TS 2>/dev/null || true
tar -C /tmp/yxq-nginx-next -xzf /tmp/yxq-nginx-next.tgz
install -m 0644 /tmp/yxq-nginx-next/relay-next.conf /etc/nginx/sites-available/relay-next.conf
install -m 0644 /tmp/yxq-nginx-next/snippets/relay-next-proxy.conf /etc/nginx/snippets/relay-next-proxy.conf
ln -sf /etc/nginx/sites-available/relay-next.conf /etc/nginx/sites-enabled/relay-next.conf
nginx -t && systemctl reload nginx
```

- allow gate 用 `geo $realip_remote_addr $yxq_next_allowed`；**不要改回直接 `allow`**（global realip 会把 `$remote_addr` 改成用户 IP，导致全 403）。
- 请求体上限：server1 vhost 与 server2 relay 都必须 `96m`；注册理论上限 `9*10MiB+2MiB=92MiB`。
- 证书：server2 certbot 签 `next.nantou.love`；已配置 deploy hook 在续期后自动同步 `fullchain.pem` + `privkey.pem` 到 server1 `/etc/ssl/yxq-next/`（privkey 600）并 reload；排查看 `certbot certificates` 与 `/var/log/letsencrypt/`，不手抄私钥；server1 已安装 `yxq-db-backup`（每日）、`yxq-db-restore-check`（每周）、`yxq-watchdog`（5 分钟）timer（`systemctl list-timers 'yxq-*'` 查看）。
- server2 的 next 专用 proxy 参数在 `deploy/nginx/snippets/relay-next-proxy.conf`；静态预压缩按 br/gzip/identity 分键缓存（回源 AE 规整，无动态 brotli），不要覆盖共用 `relay-proxy.conf`。
- 改 nginx 后先在目标机 `nginx -t`，备份再 reload；护栏细节看 `tools/README.md`。

## 5. 验收 smoke

### 5.1 基础 curl

```sh
curl -sS https://next.nantou.love/healthz
curl -sk -o /dev/null -w '%{http_code} %{redirect_url}\n' https://next.nantou.love/login  # 303 …/?login=1
curl -sS -o /tmp/yxq_home.html -w '%{http_code}\n' https://next.nantou.love/     # 200
curl -sS https://next.nantou.love/register/regions | head -c 40                    # {"provinces":...
curl -sS https://next.nantou.love/register | grep -c 'data-region-field'           # ≥3（匿名源码 0 汉字）
grep -c 'applink.feishu.cn/T996FhMkTERp' /tmp/yxq_home.html                       # ≥1
grep -Eci '<img[^>]+(qr|qrcode)' /tmp/yxq_home.html                               # 0（无二维码）
curl -sk -o /dev/null -w '%{http_code}\n' https://172.245.223.118/ -H 'Host: next.nantou.love'  # 403
```

### 5.2 Playwright / API smoke

```sh
cd tools/browser
BASE_URL=https://next.nantou.love python3 public_home_smoke.py
BASE_URL=https://next.nantou.love SESSION_COOKIE=<yxq_session> python3 tab_scroll_smoke.py
BASE_URL=https://next.nantou.love SESSION_COOKIE=<yxq_session> python3 no_history_smoke.py
BASE_URL=https://next.nantou.love SESSION_COOKIE=<管理员> USER_SESSION_COOKIE=<普通用户> \
  python3 admin_native_activity_smoke.py
```

- 顶层 `/admin`（document）应 303 `/?admin=1`；iframe 请求（`Sec-Fetch-Dest: iframe`）才渲染 SSR。
- 受权媒体（照片原图、活动海报）document 直接串流是例外，应 200 `image/*`。
- HEIC：server1 需 `libheif-examples` + `libheif-plugin-libde265`（HEVC 解码插件；`heif-convert --version`）；env `HEIC_ENABLED`/`HEIF_CONVERT_PATH`/`HEIC_TIMEOUT`；`/api/media` 上传 HEIC 应 201、表单路径 303，媒体为 JPEG。
- WebP：server1 需 `webp` 包（`cwebp -version`）；env `WEBP_ENABLED`/`WEBP_QUALITY`/`WEBP_BIN`/`WEBP_TIMEOUT`；上传/回填生成 512/hero/768/1024，仅 `Accept: image/webp` 返回；缺 cwebp 自动只发 JPEG。
- 二维码：`/angel-qr` 上传后统一 JPEG q92 ≤720px；检查 `Cache-Control: max-age=3600` 与 ETag。
- 管理台页面清单：`/admin`、`/admin/users`、`/admin/users/{id}`、`/admin/matching`、`/admin/points`、
  `/admin/audit`、`/admin/reports`、`/admin/suggestions`、`/admin/roles`、`/admin/broadcasts`；`/admin/activities` 的 iframe 请求应 303 到 `/app?native_admin=1&p=group_admin`。
- 消息中心：消息页默认动态；`/legacy/api/messages/received` 返回 `messages[].unread` 与 `unread`；`POST /legacy/api/messages/read` 清零。
- 动态：`/legacy/api/notifications` 返回 `unread`/`unread_messages`；`POST /legacy/api/notifications/clear` 后重登仍为空；发送喜欢/留言后本人动态有对应条目。
- 广播：`/admin/broadcasts` 全员图文；广播图片 `/media/{id}` 对登录用户 200。
- 管理 API 兼容层：`python3 tools/admin_legacy_api_smoke.py`（管理员 200、普通用户 403）。
- 5xx/403/空页先看：`journalctl -u yixianqian-next-test -n 100 --no-pager`、`tail -n 100 /var/log/nginx/error.log`；不要靠重启碰运气。

## 6. 人脸、腾讯合规与回填

- 本地 YuNet 优先、Haar 回退；上传后检测、注册后补检测、`has_face` 门禁；observer 豁免 `has_face`，**不豁免身份证**。
- staging 已安装 `/etc/cron.d/yxq-facebackfill`，每 10 分钟增量；`profile_photos.unchecked` 应为 0。CLI/cron 用 `/opt/yixianqian-next/config/staging.cli.env`（yxq 600，必须含 `DATABASE_URL`/`SESSION_SECRET`/`PII_SECRET`，缺 `PII_SECRET` 会在 config 校验报错；与 staging.env 同值，不临时 export 到命令行/history）。`AUTO_MIGRATE=false` 后 `facebackfill`/`seed`/`token` 不再自行 migrate，依赖当前 schema。
- 黑边裁切（0016）：上传/`facebackfill` 写入 `face_margin_*`；旧照片用 `marginsbackfill` 按已存人脸几何回填（无脸无几何不参与），`faces.tb/lr` 未回填前按 `[0,0]` 兜底。

```sh
# 未检测数量（期望 0；非 0 说明 probe/回填异常）
runuser -u yxq -- psql -d yixianqian_staging -Atc \
  "select count(*) from profile_photos where not face_checked;"

# 手动增量（cron 也会跑；advisory lock 防重入）
sudo -u yxq bash -c 'set -a; . /opt/yixianqian-next/config/staging.cli.env; set +a; /opt/yixianqian-next/bin/facebackfill'

# 单用户补测
sudo -u yxq bash -c 'set -a; . /opt/yixianqian-next/config/staging.cli.env; set +a; /opt/yixianqian-next/bin/facebackfill -user U-0006'

# 黑边边距回填（先 dry-run 看候选数；R2 对象/行已删按行忽略；日志只出计数）
sudo -u yxq bash -c 'set -a; . /opt/yixianqian-next/config/staging.cli.env; set +a; /opt/yixianqian-next/bin/marginsbackfill -dry-run'
sudo -u yxq bash -c 'set -a; . /opt/yixianqian-next/config/staging.cli.env; set +a; /opt/yixianqian-next/bin/marginsbackfill'
runuser -u yxq -- psql -d yixianqian_staging -Atc \
  "select count(*) from profile_photos where face_checked and face_margin_top is null and face_center_x is not null and face_center_y is not null and face_box_w is not null and face_box_h is not null;"
```

**腾讯云合规（可选，默认关闭）**：

- `TENCENT_FACE_ENABLED=true` 时上传路径启用；tiia `DetectLabel` + iai `DetectLiveFaceAccurate`；只影响 `has_face`，几何仍用本地检测；异常 fail-open。
- 凭证只放 `/opt/yixianqian-next/config/staging.env`（600）：`TENCENT_SECRET_ID/KEY/REGION/FACE_ENABLED/FACE_TIMEOUT`；不 echo、不进 repo/日志。
- 日志（`LOG_LEVEL=info`）每次判定一行：`action=check result=pass|blocked|skipped:<code> latency_ms=... photo_id=...`；细分调用需临时 `debug`。
- 隐私：启用后照片会压到最长边 1080 的 JPEG q85 发往腾讯云；不启用则不出 R2。

**回填守卫（必须遵守）**：

```sh
# 反例：应 exit 1，且不连接 DB/R2
sudo -u yxq bash -c 'set -a; . /opt/yixianqian-next/config/staging.cli.env; set +a; /opt/yixianqian-next/bin/facebackfill -all'; echo "exit=$?"

# 正例：显式带合规开关与凭证；仅短时回填，跑完立刻置回 false
sudo -u yxq bash -c 'set -a; . /opt/yixianqian-next/config/staging.cli.env; set +a; TENCENT_FACE_BACKFILL=true /opt/yixianqian-next/bin/facebackfill -all -dry-run'
```

- 只要 `TENCENT_FACE_ENABLED`/`TENCENT_FACE_BACKFILL` 任一为 true，凭证必须齐备且 Checker 初始化成功，否则拒绝运行。
- 不带 `-all`、两个开关都为 false 的 cron 增量保持原行为。
- 回滚：`TENCENT_FACE_ENABLED=false` → restart；无需数据回滚；已判定照片保留现有 `has_face`。

## 7. 每周推荐位（D10）

服务启动时补跑本周缺失名单，之后整点检查；ISO 周切换（周一）换批。同周重跑只剔除失效并补空位，不刷新 `created_at`。

```sh
# 本周名单概况（期望 cover 人数与条目数 > 0）
runuser -u yxq -- psql -d yixianqian_staging -Atc \
  "SELECT week, count(DISTINCT user_id), count(*), max(created_at)
     FROM weekly_recommendations
    WHERE week = to_char(now() AT TIME ZONE 'Asia/Shanghai', 'IYYY-\"W\"IW')
    GROUP BY week;"

# 某人的本周名单（只输出对象 ID，不含必显原因）
runuser -u yxq -- psql -d yixianqian_staging -Atc \
  "SELECT position, target_user_id, (pinned_by_user_id IS NOT NULL)
     FROM weekly_recommendations w JOIN users u ON u.id=w.user_id
    WHERE u.legacy_user_id='U-0006'
      AND week = to_char(now() AT TIME ZONE 'Asia/Shanghai', 'IYYY-\"W\"IW')
    ORDER BY position;"
```

- 管理端 `/admin/matching` 底部有只读汇总与「重新生成本周名单」；需 `matching.run` + CSRF，审计 `admin.recommend.run`。
- 排障：`journalctl -u yixianqian-next-test | grep 'weekly recommendations'`；名单无变化且 pruned=0 时不打印日志，安静是正常的。
- 回滚：名单是派生数据，可 `DELETE FROM weekly_recommendations WHERE week='<week>'` 后重跑；旧 binary 不读该表。
- 隐私：`pinned_by_user_id` 不得导出/进管理台/接口/log。

## 8. 数据迁移附录（testapp → v2）

- 对账基线/staging 现况不写死：`runuser -u yxq -- psql -d yixianqian_staging -Atc "select (select count(*) from users), (select count(*) from activities), (select count(*) from signups), (select count(*) from profile_photos), (select count(*) from media), (select count(*) from points_ledger), (select count(*) from observer_codes);"`；来源基线查原导出库/报告。
- 导入前后用同一组 SQL 核对差异（含 observer/合并/dedupe 说明），报告归档，不把易漂移数字写进文档。
- 手机号：staging 用 `1390000xxxx` 测试号；重复手机只保留一笔（优先 U-0006/较小 legacy ID），其余分配新测试号。生产必须用真实手机号；缺失/重复人工处理并写报告，不能自动乱配。
- 微信：来源「微信号」写入 `users.wechat`；重复导入时已有非空值不被源值覆盖。
- 身份证：导入只写 `id_card_last4` 与 `id_card_valid`，**不写 ciphertext/hash**（已有密文/哈希的存量账号先 SQL 核对清单，不回填哈希）；`id_card_valid=false` 保持原样，由用户在资料页补填 18 位；不 grandfather。
- 照片映射：按 `<photos-dir>/<file_token>.<ext>` 递归匹配；缺失 token 报告并继续；`profile_photos` 行数 ≠ `media` 数（多行可引用同一 media），对账按 `media_id` 去重。
- 活动海报/观察员码：`--poster-owner-legacy-id`（默认 U-0006）指定海报属主，海报文件放 `--photos-dir/<file_token>.<ext>`；`--runtime-data-dir` 读取 observer_codes 并按 code upsert；apply 缺海报 fatal。
- 历史原图：迁移工具上传前用 Pillow 重编码（JPEG q90/PNG）、按 EXIF/eXIf 方向 auto-orient、去元数据；
  已入库存量不批量重写，需清洗时另起一次性任务并先备份/清单。
- 积分：`SUM(delta)` 对余额；`balance_after` 不作唯一依据；`redemptions`/`invites`/`historical_participants` 分开核对。
- 对账报告未归档：需补逐表来源→目标笔数、checksum、抽样、照片数与大小、积分余额，并存档。
- migration runner 会读取 `schema_migrations.name` 并与嵌入文件名比对；同一版本号但名字不同直接报错（例如旧编号曾把 `id_card_hash` 记为 `0006`）。按错误提示 `dropdb`/`createdb` 重建后重跑；当时 staging 从 v5 正常升级，不受影响。

```sh
python3 tools/migrate_testapp.py \
  --export-dir /tmp/yxq_export \
  --database-url "$DATABASE_URL" \
  --dry-run \
  --photos-dir /tmp/yxq_photos \
  --runtime-data-dir /tmp/yxq_v1_data \
  --report-out /tmp/migration-report.json
# 正式导入把 --dry-run 换成 --apply；未经 PM 批准不要 --apply
```

- 仍未自动化：身份证 ciphertext/hash、登录 auth/activation、历史 notifications、JSON invites 口径（PM 决定后另做）。
- schema 以 `migrations/` 为准；迁移报告需遮罩手机号与身份证。
- 生产大表索引如改 `CONCURRENTLY`，必须走手工窗口；迁移 runner 默认事务内普通 `CREATE INDEX`。
## 9. staging 运维备注

- PG 参数在 `postgresql.auto.conf`（同实例所有 DB 共享）：`shared_buffers=512MB`、`work_mem=8MB`、
  `random_page_cost=1.1`、`effective_io_concurrency=200`、`jit=off`、`track_io_timing=on`、`effective_cache_size` 默认 4GB；回滚 = `ALTER SYSTEM RESET <name>` + 重启。
- 缩略图缓存关闭：编辑 `staging.env` 去掉 `MEDIA_CACHE_DIR` → restart；目录可保留或删除。
- 缩略图缓存目录 `/opt/yixianqian-next/cache/thumbs` 必须存在且 `yxq` 可写：
  `install -d -o yxq -g yxq -m 700 /opt/yixianqian-next/cache/thumbs`；预热用
  `sudo -u yxq /opt/yixianqian-next/bin/thumbwarm`（并发 ≤8，只读 R2/DB）；WebP 衍生图需系统装 `cwebp`（Debian 包 `webp`，`WEBP_BIN` 可覆盖）且 `WEBP_ENABLED=true`，上传后台生成、历史照片用 `thumbwarm -variants` 回填（含 512/hero/768/1024）；关 `WEBP_ENABLED` 即回退 JPEG-only。
- 部署前确认 `staging.env` 没有残留 `MEDIA_MAX_PIXELS=12000000`；需要覆盖时用 `12500000`，或删除该行。
- 读缓存由 `READ_CACHE_*` 控制；默认 10s/1024 条/32MiB，任一为 0 关闭。
- `TRUSTED_PROXY=127.0.0.1`；server2 设 `X-Real-IP`，server1 nginx 转传；app 目前在 LA，staging 延迟不代表最终，上线前搬 HK app server（server2 只改 upstream）。
- 生产切换、DNS 切换、删数据、凭证/权限变更必须 PM 明确批准；v1 保持可回滚。
- nginx access log 在 `/var/log/nginx/yxq-next.access.log`；`/metrics` 仅 `127.0.0.1` 可访问；边缘限流 `limit_req 30r/s burst=60` + `limit_conn 20`，先看 access log 再调，不要直接关。
- `AUTO_MIGRATE=false` 后迁移由 autodeploy 在切换二进制后、restart 前执行；手工先按 §2.2 以 yxq 加载 `staging.cli.env` 跑 `bin/migrate`（root 若用 staging.env，需把 Unix-socket DSN 的 `user=yxq` 改写为 `user=root`，不要回显 DSN）；轮换/pg_dump 仍走 autodeploy 同款 root-only 顺序。
- 观测：`PPROF_ADDR=127.0.0.1:6060`（只允许 loopback；不设=关闭；数据含函数名/路径，只在本机抓）→ restart 后用
  `go tool pprof -top -seconds 30 http://127.0.0.1:6060/debug/pprof/profile` 抓 30s CPU，堆用
  `curl -so /tmp/h.pprof http://127.0.0.1:6060/debug/pprof/heap && go tool pprof -top /tmp/h.pprof`；
  `/metrics` 的 `yxq_route_*` 按 ServeMux pattern 归因（>256 个归 `other`），`Server-Timing: app;dur=<ms>` 是单请求 app 内耗时。

## 10. 备份/还原与回滚演练（cutover 前必做）

```sh
# 1) 备份（在 server1，root；不要把 dump 提交进 repo）
TS=$(date +%Y%m%d-%H%M%S); mkdir -p /var/backups/yxq-db
runuser -u postgres -- pg_dump -Fc yixianqian_staging > /var/backups/yxq-db/staging-$TS.dump

# 2) 还原到临时库并核对
runuser -u postgres -- createdb yxq_restore_check
runuser -u postgres -- pg_restore -d yxq_restore_check /var/backups/yxq-db/staging-$TS.dump
runuser -u postgres -- psql -d yxq_restore_check -Atc \
  "select (select count(*) from users), (select count(*) from media), (select max(version) from schema_migrations)"
# 与 staging 源库计数一致后 dropdb yxq_restore_check

# 3) binary 回滚演练（staging）：部署后保留 bin/server.prev
systemctl stop yixianqian-next-test
cp bin/server.prev bin/server && systemctl start yixianqian-next-test
curl -fsS http://127.0.0.1:8093/healthz
# 切回新 binary 走重新部署/构建；autodeploy 成功会清理 .next，不依赖 .next 常驻
```

- schema 只增不改；回滚 binary 不回滚 schema。迁移有 checksum，改名/改内容会被 `bin/migrate` 拒绝。
- 身份证密钥轮换（`PII_SECRET`）：部署切换前先 `bin/piirotate -dry-run` 核对 rotate/already；
  仅 rotate>0 才 stop → pg_dump（root-only）→ migrate → piirotate → start（rotate=0 走普通
  migrate→restart，不停服不 dump）。轮换前写 `.pii_rotating`，新二进制健康后删除（成功部署
  也会清陈旧标记）；拒绝回滚仅看本次轮换完成或 `.pii_rotating` 存在，`.pii_rotated` 与 DB
  `pii_rotation` 仅作信息，不永久阻断 post-split 回滚；dry-run 失败 fail-closed 不切换。
  staging 存量行数用 `select count(*) from users where id_card_ciphertext is not null` 核对。
