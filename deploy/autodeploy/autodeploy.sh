#!/usr/bin/env bash
# 一线牵 v2 staging 自动部署守护。
#
# 模型：git push → GitHub CI/Docs 绿 → 本机定时检查 → 构建/切换/健康校验（失败自动回滚）。
# 只作用于 staging（/opt/yixianqian-next + systemd yixianqian-next-test），不涉及生产。
#
# 用法：
#   autodeploy.sh              # 实际部署（systemd timer 调用）
#   autodeploy.sh --dry-run    # 只判断并打印计划，不改动任何文件/服务
#   autodeploy.sh --force      # 忽略失败退避，立即重试同一 SHA
#
# 退出码：0 = 无动作/等待下一轮/部署成功；1 = 硬失败（CI 红、构建失败、健康失败已回滚）；2 = 用法或环境保护错误。
#
# 环境变量覆盖仅用于测试/排障（生产默认值即可）：
#   YXQ_DEPLOY_ROOT, YXQ_SRC_DIR, YXQ_LOG_FILE, YXQ_LOCK_FILE, YXQ_HEALTH_URL,
#   YXQ_REPO, YXQ_BRANCH, YXQ_SERVICE, YXQ_SERVICE_USER, YXQ_BIN_OWNER,
#   YXQ_MIN_FREE_MB, YXQ_HEALTH_TIMEOUT, YXQ_FAIL_BACKOFF, YXQ_MISSING_GRACE,
#   YXQ_REQUIRED_JOBS, YXQ_REQUIRE_DOCS, YXQ_REQUIRE_REVIEW,
#   YXQ_SIMULATE_CI（仅 --dry-run）, YXQ_PII_MARKER, YXQ_PII_ROTATING。
# 脚本不读取、不打印任何密钥；staging.env 由 systemd 注入 app，与本脚本无关。

set -Eeuo pipefail

readonly PROG=${0##*/}

ROOT=${YXQ_DEPLOY_ROOT:-/opt/yixianqian-next}
SRC=${YXQ_SRC_DIR:-$ROOT/src}
BIN=$ROOT/bin
LOG=${YXQ_LOG_FILE:-/var/log/yxq-autodeploy.log}
LOCK=${YXQ_LOCK_FILE:-/run/yxq-autodeploy.lock}
HEALTH_URL=${YXQ_HEALTH_URL:-http://127.0.0.1:8093/healthz}
REPO=${YXQ_REPO:-7310C7310C/yixianqian}
BRANCH=${YXQ_BRANCH:-main}
SERVICE=${YXQ_SERVICE:-yixianqian-next-test}
SVC_USER=${YXQ_SERVICE_USER:-yxq}
ENV_FILE=${YXQ_ENV_FILE:-$ROOT/config/staging.env}
MIN_FREE_MB=${YXQ_MIN_FREE_MB:-1500}
HEALTH_TIMEOUT=${YXQ_HEALTH_TIMEOUT:-40}
FAIL_BACKOFF=${YXQ_FAIL_BACKOFF:-900}
MISSING_GRACE=${YXQ_MISSING_GRACE:-3600}
REQUIRED_JOBS=${YXQ_REQUIRED_JOBS:-lint-build unit integration}
REQUIRE_DOCS=${YXQ_REQUIRE_DOCS:-1}
REQUIRE_REVIEW=${YXQ_REQUIRE_REVIEW:-1}
PUBLIC_BASE_URL=${YXQ_PUBLIC_BASE_URL:-https://next.nantou.love}
WARM_TIMEOUT=${YXQ_WARM_TIMEOUT:-4}
GH_BIN=${YXQ_GH_BIN:-gh}
LOG_MAX_BYTES=${YXQ_LOG_MAX_BYTES:-20971520}
GO_BIN=${YXQ_GO_BIN:-go}
GOFMT_BIN=${YXQ_GOFMT_BIN:-gofmt}
PG_DUMP_BIN=${YXQ_PG_DUMP:-pg_dump}
PSQL_BIN=${YXQ_PSQL:-psql}
PII_MARKER_FILE=${YXQ_PII_MARKER:-$ROOT/.pii_rotated}
PII_ROTATING_FILE=${YXQ_PII_ROTATING:-$ROOT/.pii_rotating}
BIN_OWNER=${YXQ_BIN_OWNER:-root:root}
PII_ROTATED=0
PII_ROTATE_NEEDED=0
FAILURE_RECORDED=0
ARM_FAILURE=0

DRY_RUN=0
FORCE=0
MODE=live

log() {
  local line
  line="$(date -Is) [$MODE] $*"
  printf '%s\n' "$line"
  printf '%s\n' "$line" >>"$LOG" 2>/dev/null || true
}

die() { log "错误：$*"; exit 2; }

# load_env_file exports KEY=value lines from staging.env into the current shell.
# It is used only by root during deploy; no value is printed or logged.
load_env_file() {
  [[ -r "$ENV_FILE" ]] || return 1
  set -a
  while IFS= read -r line; do
    case "$line" in ''|'#'*) continue ;; esac
    key=${line%%=*}
    value=${line#*=}
    export "$key=$value"
  done <"$ENV_FILE" || { set +a; return 1; }
  set +a
  return 0
}

# maintenance_dsn rewrites the service DSN (user=yxq) to root for the
# deploy-time migrate/rotate/backup commands. They run as root; Unix-socket
# peer auth as yxq would be rejected. The app's systemd env is unchanged.
maintenance_dsn() {
  local dsn=$1 sep after
  # Only rewrite an exact Unix-socket host and an exact user=yxq token.
  # Prefixes such as user=yxq_app or a TCP DSN must be left untouched.
  if [[ $dsn =~ ([?&])host=/var/run/postgresql([&]|$) ]]; then
    if [[ $dsn =~ ([?&])user=yxq([&]|$) ]]; then
      sep=${BASH_REMATCH[1]}
      after=${BASH_REMATCH[2]}
      local token="${sep}user=yxq${after}"
      local prefix=${dsn%%"$token"*}
      local suffix=${dsn#*"$token"}
      dsn="${prefix}${sep}user=root${after}${suffix}"
    fi
  fi
  printf '%s' "$dsn"
}

# write_pg_service converts DATABASE_URL into a root-only libpq service file,
# so pg_dump never receives the DSN (and any password) in its argv.
write_pg_service() {
  local out=$1
  DATABASE_URL="$DATABASE_URL" python3 - >"$out" <<'PY'
import os, urllib.parse
u = urllib.parse.urlparse(os.environ["DATABASE_URL"])
q = urllib.parse.parse_qs(u.query)
def emit(key, value):
    if value:
        print(f"{key}={value}")
def qval(key, fallback=None):
    # parse_qs already percent-decodes query values; do not unquote twice.
    if q.get(key):
        return q[key][0]
    return fallback
print("[yxq]")
emit("dbname", urllib.parse.unquote(u.path.lstrip("/")))
emit("host", qval("host", u.hostname))
emit("port", u.port)
emit("user", qval("user", urllib.parse.unquote(u.username) if u.username else None))
emit("password", qval("password", urllib.parse.unquote(u.password) if u.password else None))
for key in ("sslmode", "connect_timeout", "sslcert", "sslkey", "sslrootcert", "options", "application_name"):
    emit(key, qval(key))
PY
  chmod 600 "$out"
}

usage() {
  sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'
}

parse_args() {
  while (($# > 0)); do
    case "$1" in
      --dry-run) DRY_RUN=1; MODE=dry-run ;;
      --force) FORCE=1 ;;
      -h|--help) usage; exit 0 ;;
      *) die "未知参数：$1（可用 --dry-run/--force/--help）" ;;
    esac
    shift
  done
}

# 日志自截断（logrotate 之外的兜底）：超过上限时只保留最后 2000 行。
rotate_log() {
  [[ -f $LOG ]] || return 0
  local size
  size=$(stat -c %s "$LOG" 2>/dev/null || echo 0)
  ((size > LOG_MAX_BYTES)) || return 0
  local tmp
  tmp=$(mktemp "${LOG}.XXXXXX") || return 0
  tail -n 2000 "$LOG" >"$tmp" 2>/dev/null || true
  cat "$tmp" >"$LOG" 2>/dev/null || true
  rm -f "$tmp"
  log "日志超过 ${LOG_MAX_BYTES} 字节，已自截断为最后 2000 行"
}

# 读取 healthz，输出 "version status"；失败输出空。
health_probe() {
  local body
  body=$(curl -fsS --max-time 3 "$HEALTH_URL" 2>/dev/null) || return 1
  python3 -c 'import json,sys
try:
    d=json.loads(sys.stdin.read())
except Exception:
    raise SystemExit(1)
print(d.get("version",""), d.get("status",""))' <<<"$body"
}

# 部署后预热 HK 边缘缓存。assetVersion 每次部署变化，新版本资源在首位访客
# 到达前是边缘 MISS（跨洋回源 200-355ms，偶发 upstream timeout）。这里在健康
# 检查通过后用公网入口把关键静态资源（br+gzip 两种变体）各拉一遍；失败不阻断
# 部署（缓存会由后续真实请求填充），只写日志。
warm_edge_cache() {
  local av base path enc tmpdir ok fail
  av=$(sed -n 's/^const assetVersion = "\([0-9a-f]*\)"$/\1/p' "$SRC/internal/httpserver/asset_version_generated.go" 2>/dev/null | head -1 || true)
  if [[ -z $av ]]; then
    log "边缘预热跳过：未读取 assetVersion"
    return 0
  fi
  base=${PUBLIC_BASE_URL%/}
  local paths=(
    /static/home.js /static/home.css /static/register.css
    /static/legacy/app.css /static/legacy/lib/vant.min.css
    /static/legacy/lib/vue.global.prod.js /static/legacy/app.render.js /static/legacy/app.min.js
    /static/legacy/lib/vant.min.js
    /static/legacy/pages/likes.render.js /static/legacy/pages/home.render.js
    /static/legacy/pages/profile.render.js /static/legacy/pages/detail.render.js
    /static/legacy/pages/group.render.js
  )
  tmpdir=$(mktemp -d /tmp/yxq-warm.XXXXXX) || { log "边缘预热跳过：mktemp 失败"; return 0; }
  # 6 路并发（每请求 --max-time 4s）：28 个资源典型 ~3-8s 完成，避免串行等满
  # 跨洋 RTT 触发 deadline；失败不阻断部署。
  for path in "${paths[@]}"; do
    for enc in br gzip; do
      printf '%s|%s\n' "$enc" "$base$path?v=$av"
    done
  done | xargs -P 6 -I{} bash -c '
    spec=$1; enc=${spec%%|*}; url=${spec#*|}
    if curl -fsS --max-time "$2" -H "Accept-Encoding: $enc" -o /dev/null "$url" 2>/dev/null; then
      echo ok
    else
      echo fail
    fi
  ' _ '{}' "$WARM_TIMEOUT" >"$tmpdir/results" 2>/dev/null || true
  ok=$(grep -c '^ok$' "$tmpdir/results" 2>/dev/null || true)
  fail=$(grep -c '^fail$' "$tmpdir/results" 2>/dev/null || true)
  rm -rf "$tmpdir"
  log "边缘预热完成：ok=$ok fail=$fail assetVersion=$av"
  return 0
}

# 等待 healthz 版本等于 $1；可选第二参数为期望 status（默认 ok）。
wait_health_version() {
  local want=$1 deadline now got
  deadline=$(($(date +%s) + HEALTH_TIMEOUT))
  while :; do
    got=$(health_probe || true)
    if [[ ${got%% *} == "$want" && ${got#* } == ok ]]; then
      return 0
    fi
    now=$(date +%s)
    ((now < deadline)) || return 1
    sleep 2
  done
}

wait_health_any_ok() {
  local deadline now got
  deadline=$(($(date +%s) + HEALTH_TIMEOUT))
  while :; do
    got=$(health_probe || true)
    if [[ -n $got && ${got#* } == ok ]]; then
      return 0
    fi
    now=$(date +%s)
    ((now < deadline)) || return 1
    sleep 2
  done
}

write_marker() {
  printf '%s\n' "$1" >"$ROOT/.deployed.sha.tmp" && mv -f "$ROOT/.deployed.sha.tmp" "$ROOT/deployed.sha"
}

record_failure() {
  FAILURE_RECORDED=1
  printf '%s %s %s\n' "$REMOTE" "$(date +%s)" "$1" >"$ROOT/autodeploy.failed"
}

clear_failure() { rm -f "$ROOT/autodeploy.failed"; }

# 超时/信号/异常退出时清掉未完成的 .next 与临时文件，避免留下半成品；
# 已显式 record_failure 的路径不覆盖原因。
cleanup_partials() {
  local rc=$?
  rm -f "$BIN"/*.next "$ROOT/.deployed.sha.tmp" "$ROOT"/backups/.pg_service.* 2>/dev/null || true
  if (( rc != 0 && DRY_RUN == 0 && ARM_FAILURE == 1 && FAILURE_RECORDED == 0 )); then
    record_failure "异常退出（rc=$rc）"
  fi
}
on_signal() {
  log "收到信号 $1，清理未完成构建并退出"
  exit "$2"
}
trap cleanup_partials EXIT
trap 'on_signal TERM 143' TERM
trap 'on_signal INT 130' INT

# 最近一次失败是否属于同一 SHA 且在退避窗口内。
failure_backoff_active() {
  [[ -f $ROOT/autodeploy.failed && $FORCE -eq 0 ]] || return 1
  local fsha fts freason now age
  read -r fsha fts freason <"$ROOT/autodeploy.failed" || return 1
  [[ $fsha == "$REMOTE" ]] || return 1
  now=$(date +%s)
  age=$((now - fts))
  if ((age < FAIL_BACKOFF)); then
    log "跳过：$SHORT 上次失败（${freason:-未知}）于 ${age}s 前，${FAIL_BACKOFF}s 内不重试；--force 可忽略"
    return 0
  fi
  return 1
}

gh_runs_json() {
  # NO_COLOR/GH_FORCE_TTY：gh 在 pty 下会给 --json 输出加 ANSI 颜色，影响解析。
  local sha=${1:-$REMOTE}
  NO_COLOR=1 GH_FORCE_TTY=0 GH_PROMPT_DISABLED=1 \
    "$GH_BIN" run list --repo "$REPO" --commit "$sha" --event push --limit 5 \
    --json workflowName,status,conclusion,headSha,databaseId 2>/dev/null
}

# 单个 workflow 的状态：ok/pending/fail/missing/error|原因|run id
workflow_state() {
  local name=$1 sha=${2:-$REMOTE} json out
  if ! json=$(gh_runs_json "$sha"); then
    printf 'error|gh run list 调用失败|0\n'
    return 0
  fi
  out=$(python3 - "$json" "$name" <<'PY'
import json, re, sys

raw, name = re.sub(r"\x1b\[[0-9;]*m", "", sys.argv[1]), sys.argv[2]
try:
    runs = json.loads(raw)
except Exception:
    print("error|无法解析 gh run list 输出|0")
    raise SystemExit
mine = [r for r in runs if r.get("workflowName") == name]
if not mine:
    print("missing|无 %s run（可能 workflow 未触发）|0" % name)
    raise SystemExit
mine.sort(key=lambda r: r.get("databaseId") or 0)
run = mine[-1]
rid = run.get("databaseId") or 0
status, concl = run.get("status"), run.get("conclusion")
if status != "completed":
    print("pending|%s %s|%s" % (name, status, rid))
elif concl == "success":
    print("ok|%s success|%s" % (name, rid))
else:
    print("fail|%s %s|%s" % (name, concl, rid))
PY
)
  printf '%s\n' "$out"
}

# CI run 内 job 级校验：ok|原因
jobs_state() {
  local rid=$1 json out
  if ! json=$(NO_COLOR=1 GH_FORCE_TTY=0 "$GH_BIN" run view "$rid" --repo "$REPO" --json jobs 2>/dev/null); then
    printf 'error|gh run view 失败\n'
    return 0
  fi
  out=$(python3 - "$json" "$REQUIRED_JOBS" <<'PY'
import json, re, sys

raw, required = re.sub(r"\x1b\[[0-9;]*m", "", sys.argv[1]), sys.argv[2].split()
try:
    data = json.loads(raw)
except Exception:
    print("error|无法解析 jobs 输出")
    raise SystemExit
jobs = {j.get("name"): (j.get("conclusion") or j.get("status")) for j in data.get("jobs", [])}
bad = [n for n in required if jobs.get(n) != "success"]
if bad:
    print("fail|required job 未 success：%s" % ", ".join("%s=%s" % (n, jobs.get(n, "missing")) for n in bad))
else:
    print("ok|required jobs success：%s" % ", ".join(required))
PY
)
  printf '%s\n' "$out"
}

commit_age() {
  local ct
  ct=$(git -C "$SRC" -c safe.directory="$SRC" show -s --format=%ct "$1" 2>/dev/null) || { echo 999999999; return; }
  echo $(($(date +%s) - ct))
}

# 汇总 CI + Docs 闸门；结果写入全局 GATE/GATE_REASON。
check_gate() {
  GATE=wait
  GATE_REASON=""

  if [[ -n ${YXQ_SIMULATE_CI:-} ]]; then
    if ((DRY_RUN == 0)); then
      log "错误：YXQ_SIMULATE_CI 只允许与 --dry-run 一起使用，拒绝在实跑模式模拟"
      exit 2
    fi
    case "$YXQ_SIMULATE_CI" in
      ok) GATE=ok; GATE_REASON="（dry-run 模拟）CI/Docs 均 success" ;;
      fail) GATE=fail; GATE_REASON="（dry-run 模拟）CI 失败" ;;
      pending) GATE=wait; GATE_REASON="（dry-run 模拟）CI 仍在运行" ;;
      *) die "YXQ_SIMULATE_CI 取值只能是 ok|fail|pending" ;;
    esac
    return 0
  fi

  local ci docs jobs wf rid ci_sha=$REMOTE
  # CI workflow 的 paths-ignore 跳过 docs-only push。若 tip 是 docs-only，
  # 用最近一个 code commit 的 CI run，避免白等 10 分钟直到 MISSING_GRACE。
  if ! commit_has_code "$ci_sha"; then
    if ci_sha=$(latest_code_commit "$REMOTE" "$DEPLOYED"); then
      log "CI 闸门：tip $SHORT 是 docs-only，改用 code commit ${ci_sha:0:7}"
    elif ci_sha=$(latest_code_commit "$REMOTE"); then
      # 纯 docs-only 部署：DEPLOYED 已是最近 code commit，CI 未再触发；
      # 复核最近 code commit 的历史 CI，Docs 仍查当前 tip（docs.yml 每次 push 必跑）。
      log "CI 闸门：tip $SHORT 是 docs-only，沿用最近 code commit ${ci_sha:0:7}"
    else
      GATE=fail
      GATE_REASON="tip $SHORT 是 docs-only，且找不到 code commit"
      return 0
    fi
  fi
  wf=$(workflow_state CI "$ci_sha")
  IFS='|' read -r ci GATE_REASON rid <<<"$wf"
  case "$ci" in
    ok) ;;
    pending)
      GATE=wait
      return 0
      ;;
    fail)
      GATE=fail
      return 0
      ;;
    missing)
      if (($(commit_age "$ci_sha") > MISSING_GRACE)); then
        GATE=fail
        GATE_REASON="无 CI run 且提交已超过 ${MISSING_GRACE}s（workflow 未触发？sha=${ci_sha:0:7}）"
      else
        GATE=wait
        GATE_REASON="等待 CI run 出现（sha=${ci_sha:0:7}）"
      fi
      return 0
      ;;
    *)
      GATE=wait
      GATE_REASON="CI 状态未知：$GATE_REASON"
      return 0
      ;;
  esac

  local jobs
  IFS='|' read -r jobs GATE_REASON <<<"$(jobs_state "$rid")"
  if [[ $jobs != ok ]]; then
    if [[ $jobs == fail ]]; then GATE=fail; else GATE=wait; fi
    return 0
  fi

  if ((DOCS_CHANGED == 1 || REQUIRE_DOCS == 1)); then
    local docs_state docs_reason docs_sha=$REMOTE
    IFS='|' read -r docs_state docs_reason _ <<<"$(workflow_state Docs "$docs_sha")"
    # Docs 始终校验当前 tip；docs-only 时即使旧 code commit 的 Docs 是 green，
    # 也不能回退查询旧 sha（否则 tip Docs missing/failed 会被旧 run 绕过）。
    case "$docs_state" in
      ok)
        GATE=ok
        GATE_REASON="CI + Docs 均 success"
        ;;
      pending)
        GATE=wait
        GATE_REASON="Docs 仍在运行"
        ;;
      fail)
        GATE=fail
        GATE_REASON="Docs 失败：$docs_reason"
        ;;
      missing)
        if (($(commit_age "$docs_sha") > MISSING_GRACE)); then
          GATE=fail
          GATE_REASON="无 Docs run 且提交已超过 ${MISSING_GRACE}s（sha=${docs_sha:0:7}）"
        else
          GATE=wait
          GATE_REASON="等待 Docs run 出现（sha=${docs_sha:0:7}）"
        fi
        ;;
      *)
        GATE=wait
        GATE_REASON="Docs 状态未知：$docs_reason"
        ;;
    esac
    return 0
  fi

  GATE=ok
  GATE_REASON="CI success（docs 未变更，Docs 门禁按配置跳过）"
}

rollback() {
  # 只有本次进程完成过轮换（PII_ROTATED=1）或轮换进行中标记仍在时才拒绝
  # 回滚；永久 .pii_rotated 仅作信息记录，不再阻断回滚到上一版 post-split
  # 二进制（否则一次健康轮换后所有未来回滚都被永久拒绝）。
  if [[ ${PII_ROTATED:-0} == 1 ]] || [[ -f $PII_ROTATING_FILE ]]; then
    log "拒绝回滚：PII 轮换进行中或本次已完成，旧二进制无法识别新 hash；请修好新二进制或从 $ROOT/backups 恢复"
    return 1
  fi
  log "开始回滚：用 server.prev 覆盖 server 并重启 $SERVICE"
  if [[ ! -s $BIN/server.prev ]]; then
    log "回滚失败：$BIN/server.prev 不存在或为空，需人工介入"
    return 1
  fi
  if ! cp -f "$BIN/server.prev" "$BIN/server"; then
    log "回滚失败：复制 server.prev 出错，需人工介入"
    return 1
  fi
  if ! systemctl restart "$SERVICE"; then
    log "回滚重启失败，需人工介入"
    return 1
  fi
  if wait_health_any_ok; then
    log "回滚完成：服务已恢复（healthz version=$(health_probe | awk '{print $1}')）"
    return 0
  fi
  log "回滚后健康检查仍失败，需人工介入"
  return 1
}

# 部署闸：代码提交（非 docs-only）必须带 Reviewed-By trailer。
# 独立 Reviewer 的 PASS 以 commit trailer 落地，防止 CI 绿但未审的提交自动上 staging。
has_reviewed_by() {
  local sha=$1
  git -C "$SRC" -c safe.directory="$SRC" show -s --format=%B "$sha" 2>/dev/null \
    | grep -qiE '^Reviewed-By:[[:space:]]*[^[:space:]]+'
}

# 单个提交是否含非 docs 文件变更（与 ci.yml paths-ignore 对齐：docs/*、*.md
# 才视为 docs-only；.team/* 仍算代码提交，需评审/CI）。
commit_has_code() {
  local sha=$1 f
  while IFS= read -r f; do
    [[ -n $f ]] || continue
    case "$f" in
      docs/*|*.md) ;;
      *) return 0 ;;
    esac
  done < <(git -C "$SRC" -c safe.directory="$SRC" diff-tree --no-commit-id --name-only -r -m "$sha" 2>/dev/null)
  return 1
}

# 从 tip 往前找最近的 code commit（跳过 docs-only tip）。
# CI workflow 的 paths-ignore 会跳过 docs-only push，闸门必须用这个 SHA 查 run。
latest_code_commit() {
  local tip=$1 base=${2:-} sha commits
  if [[ -n $base ]]; then
    commits=$(git -C "$SRC" -c safe.directory="$SRC" rev-list "$tip" --not "$base" 2>/dev/null || true)
  else
    commits=$(git -C "$SRC" -c safe.directory="$SRC" rev-list -n 50 "$tip" 2>/dev/null || true)
  fi
  while IFS= read -r sha; do
    [[ -n $sha ]] || continue
    if commit_has_code "$sha"; then
      printf '%s\n' "$sha"
      return 0
    fi
  done <<<"$commits"
  return 1
}

# 输出 DEPLOYED..REMOTE（无 DEPLOYED 时只看 tip）中缺 Reviewed-By 的代码提交。
missing_review_commits() {
  local deployed=$1 tip=$2 sha
  local commits
  if [[ -n $deployed ]]; then
    commits=$(git -C "$SRC" -c safe.directory="$SRC" rev-list --reverse "$deployed..$tip" 2>/dev/null || true)
  else
    commits=$tip
  fi
  while IFS= read -r sha; do
    [[ -n $sha ]] || continue
    commit_has_code "$sha" || continue
    has_reviewed_by "$sha" || printf '%s\n' "$sha"
  done <<<"$commits"
}

print_plan() {
  local count=$1
  log "DRY-RUN 计划（不执行任何改动）："
  log "  1) cd $SRC && git reset --hard $REMOTE"
  log "  2) $GO_BIN generate ./...（生成 web/static/**/*.br）"
  log "  3) $GOFMT_BIN -l .（必须为空）+ $GO_BIN vet ./..."
  log "  4) build server/migrate/piirotate → bin/*.next（version=staging-$SHORT；运维 binary 不构建，按需 make ops-build）"
  log "  5) cp bin/server bin/server.prev；mv bin/server.next bin/server；chown $BIN_OWNER；chmod 755（bin 目录 root 只读）"
  log "  6) PII_SECRET 时先 piirotate.next -dry-run：rotate=0 跳过停服/备份/轮换；>0 才 stop→pg_dump→migrate→piirotate→start"
  log "  7) 非轮换分支：先跑 bin/migrate，再 systemctl restart；失败不切换/回滚"
  log "  8) 轮询 $HEALTH_URL 等待 version=staging-$SHORT（最多 ${HEALTH_TIMEOUT}s）；成功后清 .pii_rotating"
  log "  9) 成功写 deployed.sha；失败 cp server.prev → server 并重启回滚，不写 deployed.sha"
  log "DRY-RUN 结束：共 $count 个变更文件，无任何实际动作"
}

main() {
  parse_args "$@"
  rotate_log

  exec 9>"$LOCK" || die "无法创建锁文件 $LOCK"
  if ! flock -n 9; then
    log "已有 autodeploy 实例在运行，本次跳过"
    exit 0
  fi

  [[ -d $SRC/.git ]] || die "$SRC 不是 git 仓库"
  [[ -d $BIN ]] || die "$BIN 不存在"

  log "开始检查：repo=$REPO branch=$BRANCH（$MODE）"
  if ! git -C "$SRC" -c safe.directory="$SRC" fetch --quiet origin "$BRANCH"; then
    log "git fetch 失败，等待下一轮"
    exit 0
  fi
  REMOTE=$(git -C "$SRC" -c safe.directory="$SRC" rev-parse "origin/$BRANCH")
  if [[ -n ${YXQ_FAKE_REMOTE:-} ]]; then
    if ((DRY_RUN == 0)); then
      die "YXQ_FAKE_REMOTE 只允许与 --dry-run 一起使用，拒绝在实跑模式伪造提交"
    fi
    REMOTE=$YXQ_FAKE_REMOTE
    log "测试模式：把 origin/$BRANCH 当作 $REMOTE"
  fi
  SHORT=${REMOTE:0:7}
  ARM_FAILURE=1

  local DEPLOYED=""
  if [[ -f $ROOT/deployed.sha ]]; then
    DEPLOYED=$(tr -d '[:space:]' <"$ROOT/deployed.sha")
  else
    # 首次启用：能从 healthz 推出当前版本就不重复部署。
    local hv
    hv=$(health_probe 2>/dev/null | awk '{print $1}' || true)
    if [[ $hv == staging-* ]]; then
      local cand=${hv#staging-}
      if git -C "$SRC" -c safe.directory="$SRC" rev-parse --verify --quiet "$cand^{commit}" >/dev/null; then
        DEPLOYED=$(git -C "$SRC" -c safe.directory="$SRC" rev-parse "$cand^{commit}")
        log "缺少 deployed.sha，按运行版本 $hv 推断为 $DEPLOYED"
        if ((DRY_RUN == 0)); then
          write_marker "$DEPLOYED"
        fi
      fi
    fi
  fi

  if [[ -n $DEPLOYED && $DEPLOYED == "$REMOTE" ]]; then
    log "已是最新（$SHORT），无动作"
    exit 0
  fi

  if failure_backoff_active; then
    exit 0
  fi

  local CHANGED=""
  if [[ -n $DEPLOYED ]]; then
    CHANGED=$(git -C "$SRC" -c safe.directory="$SRC" diff --name-only "$DEPLOYED..$REMOTE")
  else
    CHANGED=$(git -C "$SRC" -c safe.directory="$SRC" ls-tree -r --name-only "$REMOTE")
    log "无部署标记，按全量变更处理"
  fi

  local f count=0
  CODE_CHANGED=0
  DOCS_CHANGED=0
  while IFS= read -r f; do
    [[ -n $f ]] || continue
    count=$((count + 1))
    case "$f" in
      docs/*|*.md) DOCS_CHANGED=1 ;;
      *) CODE_CHANGED=1 ;;
    esac
  done <<<"$CHANGED"

  log "待部署：$SHORT（已部署 ${DEPLOYED:0:7}${DEPLOYED:+…}），变更 $count 个文件：code=$CODE_CHANGED docs=$DOCS_CHANGED"

  if ((CODE_CHANGED == 0)); then
    log "变更仅含 docs/*、*.md（docs-only）：仍需通过 CI+Docs 闸门，不构建不重启"
    check_gate
    case "$GATE" in
      ok) log "CI 闸门通过：$GATE_REASON" ;;
      wait)
        log "CI 闸门未就绪：$GATE_REASON；等待下一轮"
        exit 0
        ;;
      *)
        log "CI 闸门失败：$GATE_REASON；不更新 deployed.sha（已记录，${FAIL_BACKOFF}s 内不重试）"
        if ((DRY_RUN == 0)); then
          record_failure "CI: $GATE_REASON"
        fi
        exit 1
        ;;
    esac
    if ((DRY_RUN == 1)); then
      log "DRY-RUN：将写入 deployed.sha=$REMOTE（docs-only）"
    else
      write_marker "$REMOTE"
      clear_failure
      log "已更新 deployed.sha=$REMOTE（未重启服务）"
    fi
    exit 0
  fi

  if ((REQUIRE_REVIEW == 1)); then
    local missing missing_list
    missing=$(missing_review_commits "$DEPLOYED" "$REMOTE")
    if [[ -z $missing ]]; then
      log "部署闸：$SHORT 范围内代码提交均含 Reviewed-By trailer"
    else
      missing_list=$(printf '%s\n' "$missing" | cut -c1-7 | tr '\n' ' ')
      if ((FORCE == 1)); then
        log "警告：以下提交缺少 Reviewed-By trailer：${missing_list}；--force 例外继续（仅限回滚/热修）"
      else
        log "拒绝部署：以下代码提交缺少 Reviewed-By trailer：${missing_list}（代码提交需独立 Reviewer PASS；docs-only 豁免；--force 例外）"
        if ((DRY_RUN == 0)); then
          record_failure "missing Reviewed-By"
        fi
        exit 1
      fi
    fi
  fi

  log "CI 闸门检查中（要求 $REQUIRED_JOBS；Docs=$REQUIRE_DOCS）"
  check_gate
  case "$GATE" in
    ok) log "CI 闸门通过：$GATE_REASON" ;;
    wait)
      log "CI 闸门未就绪：$GATE_REASON；等待下一轮"
      exit 0
      ;;
    *)
      log "CI 闸门失败：$GATE_REASON；不部署（已记录，${FAIL_BACKOFF}s 内不重试）"
      if ((DRY_RUN == 0)); then
        record_failure "CI: $GATE_REASON"
      fi
      exit 1
      ;;
  esac

  if ((DRY_RUN == 1)); then
    print_plan "$count"
    exit 0
  fi

  local free_mb
  free_mb=$(df -Pm "$ROOT" | awk 'NR==2{print $4}')
  if ((free_mb < MIN_FREE_MB)); then
    log "磁盘可用 ${free_mb}MB < ${MIN_FREE_MB}MB，拒绝部署（避免写满根分区）"
    record_failure "磁盘不足"
    exit 1
  fi

  local dirty
  dirty=$(git -C "$SRC" -c safe.directory="$SRC" status --porcelain --untracked-files=no)
  if [[ -n $dirty ]]; then
    log "源码目录有未提交改动，拒绝自动部署（请人工处理）："
    log "$dirty"
    record_failure "src 有未提交改动"
    exit 1
  fi

  if ! git -C "$SRC" -c safe.directory="$SRC" reset --hard --quiet "$REMOTE"; then
    log "git reset --hard $REMOTE 失败，不部署"
    record_failure "git reset 失败"
    exit 1
  fi
  log "源码已同步到 $REMOTE"

  # web/embed.go 的 go:generate 生成 web/static/**/*.br（构建产物，不提交）；
  # 必须早于 vet/build，否则 embed 里没有 brotli 变体。
  if ! (cd "$SRC" && "$GO_BIN" generate ./...); then
    log "go generate 失败，不部署"
    record_failure "go generate"
    exit 1
  fi

  local fmt
  fmt=$(cd "$SRC" && "$GOFMT_BIN" -l . 2>/dev/null || true)
  if [[ -n $fmt ]]; then
    log "gofmt 未通过，不部署："
    log "$fmt"
    record_failure "gofmt"
    exit 1
  fi
  if ! (cd "$SRC" && "$GO_BIN" vet ./... >/dev/null 2>&1); then
    log "go vet 失败，不部署"
    record_failure "go vet"
    exit 1
  fi

  local VERSION="staging-$SHORT"
  # 部署只构建运行/迁移/轮换所需 binary（server+migrate+piirotate）；seed/token/
  # facebackfill/thumbwarm/regionfix 改由 make ops-build 按需构建，避免每次部署
  # 重复编译全部运维工具。piirotate 仍随部署构建：PII_SECRET 时 restart 前要跑它。
  log "构建 $VERSION（server/migrate/piirotate；运维 binary 按需 make ops-build）"
  local app
  if ! (cd "$SRC" && "$GO_BIN" build -buildvcs=false -trimpath \
        -ldflags "-X github.com/7310C7310C/yixianqian/internal/platform.Version=$VERSION" \
        -o "$BIN/server.next" ./cmd/server); then
    log "构建 server 失败，不切换"
    rm -f "$BIN"/server.next
    record_failure "build server"
    exit 1
  fi
  for app in migrate piirotate; do
    if ! (cd "$SRC" && "$GO_BIN" build -buildvcs=false -trimpath -o "$BIN/$app.next" "./cmd/$app"); then
      log "构建 $app 失败，不切换"
      rm -f "$BIN"/server.next "$BIN"/*.next
      record_failure "build $app"
      exit 1
    fi
  done

  if ! chown "$BIN_OWNER" "$BIN" "$BIN"/*.next || ! chmod 755 "$BIN" "$BIN"/*.next; then
    log "设置 bin 权限失败（$BIN_OWNER，755），不切换"
    rm -f "$BIN"/*.next
    record_failure "chown/chmod"
    exit 1
  fi

  if [[ ! -s $BIN/server ]]; then
    log "当前 bin/server 不存在，无法备份 server.prev，拒绝部署"
    rm -f "$BIN"/*.next
    record_failure "缺少当前 server"
    exit 1
  fi
  cp -f "$BIN/server" "$BIN/server.prev"

  # Validate the env file before switching binaries. If it is missing or
  # unreadable, leave bin/server as the old binary so a later systemd restart
  # cannot load new code against an un-migrated schema.
  if [[ ! -f "$ENV_FILE" ]]; then
    log "未找到 $ENV_FILE：不切换二进制（fail-closed）"
    rm -f "$BIN"/*.next
    record_failure "migrate env missing"
    exit 1
  fi
  if ! load_env_file; then
    log "读取 $ENV_FILE 失败：不切换二进制（fail-closed）"
    rm -f "$BIN"/*.next
    record_failure "migrate env unreadable"
    exit 1
  fi
  DATABASE_URL=$(maintenance_dsn "$DATABASE_URL")
  export DATABASE_URL

  # 切换前先看还有没有需要轮换的行：已全部轮换（rotate=0）时走普通
  # migrate→restart，不再每次部署都停服+全库 pg_dump。dry-run 失败或输出
  # 不符合预期一律 fail closed，不切换二进制。
  PII_ROTATE_NEEDED=0
  if [[ -n ${PII_SECRET:-} ]]; then
    local dry_out
    if ! dry_out=$("$BIN/piirotate.next" -dry-run 2>&1); then
      log "PII 轮换 dry-run 失败，不切换：$dry_out"
      record_failure "piirotate dry-run"
      exit 1
    fi
    if [[ ! $dry_out =~ piirotate:[[:space:]]+dry-run[[:space:]]+rotate=([0-9]+)[[:space:]]+already=([0-9]+) ]]; then
      log "PII 轮换 dry-run 输出不符合预期，不切换（fail-closed）：$dry_out"
      record_failure "piirotate dry-run 输出异常"
      exit 1
    fi
    PII_ROTATE_NEEDED=${BASH_REMATCH[1]}
    log "PII 轮换预检：rotate=${PII_ROTATE_NEEDED} already=${BASH_REMATCH[2]}"
  fi

  log "切换二进制并重启 $SERVICE"
  mv -f "$BIN/server.next" "$BIN/server"
  for app in migrate piirotate; do
    mv -f "$BIN/$app.next" "$BIN/$app"
  done

  # AUTO_MIGRATE=false 后，schema 变更必须先于新二进制启动。迁移只前滚；
  # 失败就不切换（旧二进制仍在跑，additive migration 通常兼容）。
  if [[ -n ${PII_SECRET:-} && ${PII_ROTATE_NEEDED:-0} -gt 0 ]]; then
    # Rotating while the old binary is still serving creates a window where
    # old code writes legacy hashes into a new-hash table. Stop first, take a
    # consistent backup, rotate in one transaction, then start only the new
    # binary. The backup is root-only because it contains PII.
    log "停止 $SERVICE（轮换期间不允许旧二进制写库）"
    if ! systemctl stop "$SERVICE"; then
      log "停止服务失败，不轮换"
      rollback || true
      record_failure "stop before piirotate"
      exit 1
    fi
    mkdir -p -m 700 "$ROOT/backups"
    chmod 700 "$ROOT/backups"
    dump="$ROOT/backups/piirotate-$SHORT-$(date +%Y%m%d-%H%M%S).dump"
    pgsvc="$ROOT/backups/.pg_service.$$"
    log "PII 轮换前备份数据库到 $dump"
    if ! (
      umask 077
      write_pg_service "$pgsvc" || exit 1
      PGSERVICEFILE="$pgsvc" PGSERVICE=yxq "$PG_DUMP_BIN" -Fc -f "$dump"
    ) || [[ ! -s $dump ]]; then
      rm -f "$pgsvc"
      log "数据库备份失败或为空，不轮换、不重启"
      rollback || true
      record_failure "pii backup"
      exit 1
    fi
    rm -f "$pgsvc"
    chmod 600 "$dump"
    log "运行数据库迁移（$BIN/migrate）"
    if ! "$BIN/migrate"; then
      log "迁移失败，重启旧二进制"
      rollback || true
      record_failure "migrate"
      exit 1
    fi
    # 只有 stop→pg_dump→migrate 全部成功、真正要执行轮换前才写「轮换进行中」
    # 标记；此前任何失败都允许自动回滚旧二进制并重启（marker 不存在）。
    if ! (umask 077 && : >"$PII_ROTATING_FILE"); then
      log "创建轮换进行中标记失败，不轮换"
      rollback || true
      record_failure "pii rotating marker"
      exit 1
    fi
    log "已写入轮换进行中标记 $PII_ROTATING_FILE（新二进制健康后删除）"
    log "运行 PII 轮换（$BIN/piirotate）"
    if ! "$BIN/piirotate"; then
      log "PII 轮换失败，重启旧二进制（事务已回滚）"
      rollback || true
      record_failure "piirotate"
      exit 1
    fi
    PII_ROTATED=1
    : >"$PII_MARKER_FILE"
    chmod 600 "$PII_MARKER_FILE" 2>/dev/null || true
    log "PII 轮换完成；启动新二进制"
    if ! systemctl start "$SERVICE"; then
      log "PII 已轮换，拒绝回滚旧二进制；服务未启动，需人工介入"
      record_failure "start after piirotate"
      exit 1
    fi
  else
    if [[ -n ${PII_SECRET:-} ]]; then
      log "PII 轮换预检 rotate=0：跳过停止服务/备份/轮换，仅运行迁移并重启"
    else
      log "未设置 PII_SECRET：跳过轮换，仅运行迁移"
    fi
    if ! "$BIN/migrate"; then
      log "迁移失败，回滚二进制"
      rollback || true
      record_failure "migrate"
      exit 1
    fi
    if ! systemctl restart "$SERVICE"; then
      log "systemctl restart 失败，回滚"
      rollback || true
      record_failure "restart 失败"
      exit 1
    fi
  fi

  if ! wait_health_version "$VERSION"; then
    local got
    got=$(health_probe 2>/dev/null || true)
    log "健康检查失败：期望 version=$VERSION status=ok，实际 '${got:-无响应}'"
    if [[ ${PII_ROTATED:-0} == 1 ]]; then
      log "PII 已轮换，拒绝回滚旧二进制；请修好新二进制或从 $ROOT/backups 恢复"
      record_failure "healthz after piirotate"
      exit 1
    fi
    rollback || true
    record_failure "healthz 未匹配"
    exit 1
  fi

  rm -f "$PII_ROTATING_FILE" 2>/dev/null || true
  write_marker "$REMOTE"
  clear_failure
  warm_edge_cache || true
  log "部署成功：$SHORT（version=$VERSION，healthz ok）"
  exit 0
}

main "$@"
