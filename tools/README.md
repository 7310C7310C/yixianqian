# tools — 生成物与性能护栏

<!-- doc-meta
owner: maintainer
status: current
last_verified: 2026-12-19
sources:
  - tools/spa_minify/**
  - tools/spa_precompile/**
  - tools/spa_vendor/**
  - tools/css_split/**
  - tools/perf/**
-->

> 这些工具只在开发期运行；生成物已提交，部署/CI 不需要 Node。
> 壳内主脚本用 `fetchpriority=low` 预下载，执行仍由壳内脚本在首帧后按序注入；spa_minify 门禁只校验生成物与 ASSETS 顺序。
> 规则入口是 `AGENTS.md`；性能判定口径见本文件 §3 与 `tools/perf/budgets.json`。

## 1. 生成物与重建顺序

| 源 | 生成物 | 工具 |
|---|---|---|
| `web/static/legacy/app.js` | `app.min.js` + manifest | `tools/spa_minify` |
| `index.html`（`#app` 模板仅构建期使用，服务端剥离）+ `pages/*.html` | `app.render.js` + `pages/*.render.js` + manifest | `tools/spa_precompile` |
| Vant 4.8.7 | `lib/vant.subset.min.{js,css}` | `tools/spa_vendor` |
| `app.css` | `app.critical.css`（壳以 `media=print data-async-css` 异步加载） | `tools/css_split` |
| `web/static/**` | 内容哈希 → `asset_version_generated.go`；文本资源 → `.gz`（提交）+ `.br`（构建生成、不提交） | `tools/assetversion` + `make static-gzip` + `make static-brotli` |

改完静态源的固定顺序：

```sh
# 1) 改 app.js
cd tools/spa_minify && npm ci && npm run build && cd ../..
# 2) 改模板
cd tools/spa_precompile && npm ci && npm run build && cd ../..
# 3) 改 Vant 子集
cd tools/spa_vendor && npm ci && npm run build && cd ../..
# 4) 改 CSS（如需 critical）
cd tools/css_split && python3 build.py && cd ../..
# 5) 重生 .gz/.br、assetVersion 与门禁
make static-gzip
make static-brotli
go generate ./...          # 重写 internal/httpserver/asset_version_generated.go
make spa-check
make static-gzip-check
make static-brotli-check
make ci
```

- `assetVersion` 是 `web/static` 的内容哈希（排序路径 + NUL + 内容，跳过 `.gz`/`.br`，SHA-256 前 6 位），由 `tools/assetversion` 生成；不要再手工改常量或给 admin CSS 加 `@import` 版本参数。
- `make prepush`/`make ci` 先跑 `asset-version-check` 再 `go generate`：生成文件过期时先红，避免 generate 静默修好；随后 `static-brotli-check`（`.br` 仍 gitignore）。
- `make spa-check` 用 Go/Python 校验 manifest/sha/bytes，不依赖 Node；`make spa-check-node` 只在开发机重建后复核。生成物必须提交；不要手改 `app.min.js`、`app.render.js`、`pages/*.render.js`、manifest、`.gz`、`asset_version_generated.go` 或 `.br`（`.br` 构建生成）。

## 2. 常见陷阱

- `app.js` 必须是 classic script：用 esbuild `transform`，不要 bundle 成 IIFE/ESM；否则顶层全局会变作用域。
- `@vue/compiler-dom` 必须与 `web/static/legacy/lib/vue.global.prod.js` 完全一致（当前 3.4.27，`package-lock.json` 锁定）；升级 Vue 必须同步重建。
- 不要生成 sourcemap 到 `web/`（会被 `go:embed` 发布）；需要时写 `/tmp`。
- 模板/文案/布局等静态源改动同样会改变首载 gzip：按固定顺序重建，并用 `python3 tools/perf/check_budget.py` 核对后把实测旧→新记入 budgets.json notes。
- 不要退回 `vant.full.min.*`；不要把 25 个页面模板塞回根包；不要静态 `defer` 主脚本或把大段 CSS/JS 内联回壳。
- 模板改动未重建会让 `TestPageChunksMatchTemplates`、`TestGeneratedBundleHashes`、`TestVantSubsetCoversTemplate` 变红；`web/static` 改动未重生成会让 `TestAssetVersionMatchesStaticContent` 与 `asset-version-check` 变红。

## 3. 性能护栏

```sh
make perf-budget          # 静态预算 + 21 项 nginx 断言（含单条 Vary 去重；CI/prepush）
make perf-guard-test      # 31 个自测：合成超限/删除 nginx 指令必红
make perf-bench PERF_SOURCE=edge PERF_N=10 PERF_WARMUP=3
make perf-lcp PERF_LCP_RUNS=3   # 需 BASE_URL + SESSION_COOKIE + Playwright
```

- 预算在 `tools/perf/budgets.json`，每项 = 基线 +10%；只能手工修改并走 Review，没有自动更新。改预算时 `notes` 与 commit 都必须记录旧值→新值、实测值与理由；基线抬高不得只为凑上限（新增真实功能、UI 迭代、视觉/交互修复（含查看器/过渡/通知/红点/未读计数/全览卡片浮层（列表带全量卡面/打开即完整/复用 deck 卡/左右切卡/平滑自动定位（打开即触发）/卡外收卡/人脸裁切/上下滑入口/跟手过场（进入盖上来/返回滑走/牵线页同步位移+缩放/回牵线不重播切卡动画/桌面滚动条跟随主题）/独立筛选/回牵线手势/上滑向上离场））按实测重设 baseline，连续迭代每次记录实测值，不得复用旧 baseline 掩盖回归）。当前值与变更记录查该文件的 `limits`/`notes`，不在本文件复制数值。
- 采集点：`edge` 在 server2 本机、`origin`/`app` 在 server1；浏览器参考主机固定 390×844、CPU×4、1.6Mbps/150ms。
- HTTP：N≥10、warmup≥3；p95 = 排序后第 `ceil(0.95n)` 个；记录 p50/p95、N、主机、时间。
- LCP：N≥3（正式对比建议 5），取中位并记录 min–max；冷/热分开。
- 参考目标：边缘静态 HIT p95 ≤50ms、边缘 API p95 ≤220ms、冷 LCP 中位 ≤2.5s、热 LCP 中位 ≤1.8s；同机回归 p95 不得比基线差 >10%。
- 不得给 `/legacy/api` 加边缘 `proxy_cache`；`proxy_cache_key` 不得含 `$cookie_`；`/static/` 缓存键必须含 `$yxq_static_enc`（br/gzip/identity），回源 AE 用 `$yxq_upstream_ae`，边缘不做动态 brotli。
- 热路径改动给 `make perf-bench`/`make perf-lcp` 前后 p50/p95 与 N、主机、时间；p95 不得比基线差 >10%。
- cookie 只从 `--cookie-env`/`--cookie-file`/`SESSION_COOKIE` 读取；不打印、不进 JSON/commit；临时文件 `0600`。
- 更详细的采集点、判定与产物约定见本文件 §3 与 `tools/perf/` 下的脚本。
