# 当前状态（唯一进度来源）

<!-- doc-meta
owner: maintainer
status: current
last_verified: 2026-12-19
sources: []
-->

> 本文件只写**当前**阶段、已实现/已验收、P0 与缺口。历史批次、旧快照、
> 测试输出与 commit sha 叙事看 `git log` 和 commit message。
> **不要写死运行版本/SHA/迁移/人数**；需要时跑 `make status`。
> 更新时机：阶段、P0/缺口、验收状态变化；不要每次部署后补一条 STATUS 提交。

## 1. 当前快照

| 项目 | 值 |
|---|---|
| staging 入口 | `https://next.nantou.love`（server2 HK relay → server1） |
| 运行版本/部署提交 | `make status`（`/healthz` + `deployed.sha` + `src` HEAD） |
| 自动部署 | 以 `make status` 的 autodeploy 为准；CI + Docs 绿后部署 |
| v2 生产 | 未切换；`app.nantou.love` 仍是 v1 |

本文件不记录运行版本；docs-only 提交只推进 `deployed.sha`，不重启。
smoke 以 `/healthz` 对齐最近一次**代码**部署提交，不要拿 docs tip 当运行版本。

复核命令：

```sh
make status          # 在 server1 执行；dev 机其余栏位显示 n/a
git log --oneline -20
```

## 2. 阶段

| 阶段 | 状态 |
|---|---|
| M0 基础 | Go/Postgres/R2、activation/login/session/media、staging relay、CI 已完成 |
| M1 Schema 与迁移 | schema/导入/U-0006 登录完成；对账报告未归档，账号数差异待核对 |
| M2 用户核心 | 资料/照片/门禁、卡片、喜欢/点赞/留言、通知已实现，验收未签核 |
| M3 活动与匹配 | 活动/报名/签到、分组志愿、一对一必聊已实现，验收未签核 |
| M4 麦穗与观察员 | 麦穗账本/邀请/兑换、观察员切换、公开页已实现，验收未签核 |
| M5 管理端 | 审核、活动、匹配、麦穗、举报/反馈、审计、RBAC 已实现，验收未签核 |
| M6 验收与发布 | **按 PM 点名项执行**；原 0/87 清单已由 PM 于 2026-12-15 表示简单验证过，不再作为阶段门槛；真机、cutover 等待 PM 安排 |

验收与发布口径：只有 PM 明确点名的功能才列入「待验收」并需证据；未点名功能不列 backlog、不作完工门槛。生产 cutover 仍需 PM 批准、P0 关闭、备份/还原与回滚演练完成。

## 3. 已实现 vs 已验收

| 范围 | 已实现 | 已验收 |
|---|---|---|
| 用户端：登录/注册/资料/照片/卡片/喜欢/留言/消息中心/动态/活动/分组/一对一/麦穗/通知/观察员 | 是 | 按 PM 点名维护（见 §4） |
| 管理台：审核/活动原生 SPA/匹配/麦穗/举报/反馈/角色/审计 | 是 | 否 |
| 公开页：匿名首页、登录/注册/启用/错误页扫描防护 | 是 | 否 |
| 平台：CI/自动部署/relay/R2/人脸/腾讯合规/照片每日配额 | 是 | 视对应验收项 |

「已实现」不等于「已验收」；验收只跟踪 PM 明确点名的功能（§4）；`docs/PRODUCT.md` §4 旧 87 项仅是历史参考。

## 4. P0 与缺口

- **身份证门禁（原 P0）**：死锁已解除。补填入口与服务端 403 门禁已上线；
  现存一批迁移账号 `id_card_valid=false`，可在资料页自助补填。剩余是运营补填；
  但身份证门禁仍是 P0 验收项，需 PM 验收关闭。
- **同意与密钥（2026-11-07）**：注册必选 `privacy_consent` + `consent_at/version`；微信号展示单独可选。
  身份证密钥拆 `PII_SECRET`/派生域，存量 `cmd/piirotate` 重加密；依赖升级 + CI govulncheck，公开图片解码 DoS 关闭。
- **验收口径**：不维护 `0/87` 进度；PM 2026-12-15 表示原清单已简单验证过（简审证据：`.team/analysis/2026-12-15-product-acceptance-simple-audit.md`；71 V / 7 过时项已改 / 9 需真机/外部/补数据）；仅 PM 明确点名的功能进入待验收。
- **待验收（PM 明确点名）**：当前无；此前 B7/E7/L9 的口径以 PRODUCT 修正文案与 DECISIONS §2.4/§2.5 为准。
- **真机与性能**：首屏遮挡已改为 hero 在 App 骨架挂载后立即交接（不再等 5–6s）；iOS/Android/微信、Via/Kiwi/荣耀真机、旧设备宽度、首屏/图片性能仍未完成 PM 复验。
- **运维演练**：2026-11-07 已完成 staging 备份/还原核对与旧 binary 副本回滚演练
  （轮换后按 runbook 禁止回滚 pre-split binary）；安全终审 Reviewer PASS，生产 cutover 仍需 PM 批准。
- **E2E**：HTTP 整合主链 `TestIntegrationMainChainHTTP` 覆盖登录→卡片→喜欢→留言→活动报名→分组→结果→麦穗；Playwright UI 主链 `tools/browser/e2e_main_chain.py` 已在 staging 实跑（2026-12-15：7 阶段通过，分组结果页缺数据显式记 SKIP，HTTP 主链覆盖结果）；汇总输出 `PASS 主链路: N 阶段通过，M 项 SKIP`，`E2E_STRICT=1` 有 SKIP 退出 3，不再写“全部通过”。
- **部署与运维**：PII 轮换先 `piirotate -dry-run`，仅 rotate>0 才停服备份轮换；`.pii_rotating` 阻断回滚、健康后清，`.pii_rotated` 仅信息；docs-only 仍过 CI+Docs 闸门；`bin/` root 只读执行 + systemd 沙箱。
- **facebackfill cron**：`facebackfill`/`seed`/`token` 仅在 `AUTO_MIGRATE=true` 时迁移（`AUTO_MIGRATE=false` 依赖 `bin/migrate` 先行）；`staging.cli.env` 必须含 `PII_SECRET`（缺会启动校验失败），补齐同值后先 `-dry-run` 复验增量。
- **备份/证书/监控**：server1 已装 `yxq-db-backup`（每日→本地 14 份+R2 30 天）、`yxq-db-restore-check`（每周）、`yxq-watchdog`（5 分钟）；server2 certbot deploy hook 自动同步证书到 server1 并 reload；告警 webhook 通道待 PM 配置（`/etc/yxq-alert.env`）。
- **人脸照片缺口**：部分 active 普通用户没有 `has_face=true` 照片；可通过资料页上传修复，不是死锁。
- **内容合规历史照片**：`facebackfill` 默认不调用腾讯；历史照片未按新规则重判，
  如需纠正必须显式 `TENCENT_FACE_BACKFILL=true` 短时回填（按次计费）。
- **裁切**：v1 黑边裁切已移植（`face_margin_*` / `faces.tb/lr`）；旧照片用 `cmd/marginsbackfill` 回填，未回填前默认 `[0,0]`。
- **媒体孤儿（P3）**：非属主删除最后一个 `profile_photos` 引用时保留 media/R2 对象；提供 `cmd/mediaorphan` 离线清理（先 `-dry-run` 看数），未接定时任务。
- **管理员核对/账号数**：v1 `ADMIN_OPEN_IDS` 不在 Bitable 导出；迁移记录与 staging 账号数存在差异，待核对。
- **生产切换**：v2 未切生产；`app.nantou.love` 仍是 v1。

## 5. 待 PM 决策 / 下一步

1. PM 如需验收，明确点名功能；未点名功能不列入待验收清单。
2. PM 在 Android Via/Kiwi/荣耀真机复验虚拟历史栈与可视区域修复。
3. 生产 cutover 是否启动；启动前对照 `.team/cutover-checklist.md` 完成备份/回滚演练与安全终审。
4. 历史照片腾讯合规回填按 PM 2026-12-15 指示不做（不浪费额度）。
5. watchdog 外网告警通道（`YXQ_ALERT_WEBHOOK`）待 PM 提供；生产 cutover 前复核 timer/证书/备份。

## 6. 维护规则

- 本文件是唯一「当前进度」来源；README 只写稳定事实；`docs/PRODUCT.md` §4 是历史参考清单，不是验收目标或待验收 backlog。
- 不得无证据写「已可用」；部署/人脸/数据事实必须用上方命令重新查询。
- 人脸、`/admin` 入口、迁移计数等易漂移事实，以最近一次实测为准；旧 runbook 与历史文档不得当现状。
- 不写死运行版本/SHA/迁移/人数；不因每次部署补一条 STATUS 提交；需要时跑 `make status`。
- 更新 `last_verified` 为实际复核日期；不追加批次历史。
