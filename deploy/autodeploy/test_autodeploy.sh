#!/usr/bin/env bash
# autodeploy.sh 沙箱单测：用临时 git 远端 + 假 gh/go/gofmt/curl/df/systemctl 覆盖全部分支。
# 不接触生产 /opt、不重启真实服务、不访问网络。
#
# 运行：bash deploy/autodeploy/test_autodeploy.sh [-v]
set -uo pipefail

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# 仓库内是 deploy/autodeploy/；在 server 上安装为 /opt/yixianqian-next/tests/（脚本在上层）。
if [[ -x $HERE/autodeploy.sh ]]; then
  AUTODEPLOY=$HERE/autodeploy.sh
else
  AUTODEPLOY=$(cd "$HERE/.." && pwd)/autodeploy.sh
fi
VERBOSE=${VERBOSE:-0}
[[ ${1:-} == -v ]] && VERBOSE=1

PASS=0
FAIL=0
ok() { PASS=$((PASS + 1)); printf 'PASS  %s\n' "$1"; }
bad() {
  FAIL=$((FAIL + 1))
  printf 'FAIL  %s\n' "$1"
  [[ -n ${2:-} ]] && printf '      %s\n' "$2"
}
assert_eq() { [[ $1 == "$2" ]] && ok "$3" || bad "$3" "期望 '$1'，实际 '$2'"; }
assert_contains() { grep -qF -- "$1" "$2" 2>/dev/null && ok "$3" || bad "$3" "在 $2 未找到 '$1'"; }
assert_no_file() { [[ ! -e $1 ]] && ok "$2" || bad "$2" "不应存在：$1"; }
assert_empty_or_absent() { [[ ! -s $1 ]] && ok "$2" || bad "$2" "$1 非空：$(cat "$1")"; }
assert_not_contains() { grep -qF -- "$1" "$2" 2>/dev/null && bad "$3" "$2 含 '$1'" || ok "$3"; }

# go.log 中每次 `go build ... -o <out> ./cmd/<name>` 的 <name>，排序后空格分隔。
built_cmds() {
  sed -n 's|^go build .*\./cmd/\([A-Za-z0-9_]*\)$|\1|p' "$SB/go.log" | sort | tr '\n' ' ' | sed 's/ $//'
}

SB=''
setup() {
  SB=$(mktemp -d /tmp/yxq-autodeploy-test.XXXXXX)
  mkdir -p "$SB/root/bin" "$SB/root/config" "$SB/fakebin" "$SB/home"
  printf 'OLD-BINARY\n' >"$SB/root/bin/server"
  printf 'OLD-SEED\n' >"$SB/root/bin/seed"
  printf 'AUTO_MIGRATE=false\nDATABASE_URL=postgres://test/test\n' >"$SB/root/config/staging.env"
  : >"$SB/log"

  # 假远端 + 工作副本
  git init -q --bare -b main "$SB/origin.git"
  git init -q -b main "$SB/work"
  git -C "$SB/work" config user.email test@example.com
  git -C "$SB/work" config user.name test
  printf 'package main\n' >"$SB/work/main.go"
  mkdir -p "$SB/work/docs" "$SB/work/cmd/server" "$SB/work/internal/httpserver"
  printf '# 文档\n' >"$SB/work/docs/a.md"
  printf 'package httpserver\n\nconst assetVersion = "abc123"\n' >"$SB/work/internal/httpserver/asset_version_generated.go"
  git -C "$SB/work" add -A
  git -C "$SB/work" commit -qm '初始提交'
  git -C "$SB/work" remote add origin "$SB/origin.git"
  git -C "$SB/work" push -q origin main
  C1=$(git -C "$SB/work" rev-parse HEAD)

  git clone -q "$SB/origin.git" "$SB/root/src"
  printf '%s\n' "$C1" >"$SB/root/deployed.sha"
  write_health "staging-${C1:0:7}"

  cat >"$SB/fakebin/go" <<'EOF'
#!/usr/bin/env bash
SB=$(cd "$(dirname "$0")/.." && pwd)
printf 'go %s\n' "$*" >>"$SB/go.log"
out=''; prev=''
for a in "$@"; do [[ $prev == -o ]] && out=$a; prev=$a; done
if [[ -n $out ]]; then
  case "$(basename "$out")" in
    piirotate*)
      cat >"$out" <<'SH'
#!/usr/bin/env bash
SB=$(cd "$(dirname "$0")/../.." && pwd)
printf '%s|%s\n' "$(basename "$0")" "$*" >>"$SB/bin_exec.log"
if [[ ${1:-} == -dry-run ]]; then
  if [[ ${FAKE_PII_DRYRUN_FAIL:-0} == 1 ]]; then
    echo "piirotate: dry-run failed" >&2
    exit 1
  fi
  echo "piirotate: dry-run rotate=${FAKE_PII_DRYRUN_N:-0} already=${FAKE_PII_DRYRUN_ALREADY:-0} (no writes)" >&2
  exit 0
fi
if [[ ${FAKE_PII_ROTATE_FAIL:-0} == 1 ]]; then
  echo "piirotate: simulated rotate failure" >&2
  exit 1
fi
echo "piirotate: rotated=${FAKE_PII_DRYRUN_N:-0} already=0" >&2
exit 0
SH
      ;;
    *)
      printf '#!/bin/sh\necho fake-binary\n' >"$out"
      ;;
  esac
  chmod 755 "$out"
fi
exit 0
EOF
  cat >"$SB/fakebin/gofmt" <<'EOF'
#!/usr/bin/env bash
[[ ${GOFMT_DIRTY:-0} == 1 ]] && echo main.go
exit 0
EOF
  cat >"$SB/fakebin/systemctl" <<'EOF'
#!/usr/bin/env bash
SB=$(cd "$(dirname "$0")/.." && pwd)
printf 'systemctl %s\n' "$*" >>"$SB/systemctl.log"
exit 0
EOF
  cat >"$SB/fakebin/curl" <<'EOF'
#!/usr/bin/env bash
SB=$(cd "$(dirname "$0")/.." && pwd)
printf 'curl %s\n' "$*" >>"$SB/curl.log"
[[ ${CURL_FAIL:-0} == 1 ]] && exit 7
cat "$SB/health.json"
EOF
  cat >"$SB/fakebin/df" <<'EOF'
#!/usr/bin/env bash
printf 'Filesystem 1M-blocks Used Available Capacity Mounted on\n/dev/vda2 58000 50000 %s 95%% /\n' "${DF_FREE_MB:-5000}"
EOF
  cat >"$SB/fakebin/pg_dump" <<'EOF'
#!/usr/bin/env bash
SB=$(cd "$(dirname "$0")/.." && pwd)
printf 'pg_dump %s\n' "$*" >>"$SB/pg_dump.log"
[[ ${PG_DUMP_FAIL:-0} == 1 ]] && exit 1
out=''; prev=''
for a in "$@"; do [[ $prev == -f ]] && out=$a; prev=$a; done
[[ -n $out ]] && printf 'FAKE-DUMP\n' >"$out"
exit 0
EOF

cat >"$SB/fakebin/gh" <<'EOF'
#!/usr/bin/env bash
SB=$(cd "$(dirname "$0")/.." && pwd)
printf 'gh %s\n' "$*" >>"$SB/gh.log"
sha=''; prev=''
for a in "$@"; do [[ $prev == --commit ]] && sha=$a; prev=$a; done
if [[ ${1:-} == run && ${2:-} == list ]]; then
  out='['
  first=1
  ci_status=${GH_CI_STATUS:-completed}
  ci_concl=${GH_CI_CONCL:-success}
  if [[ ${GH_CI:-ok} != missing ]] && { [[ -z ${GH_CI_ONLY_SHA:-} ]] || [[ $sha == "$GH_CI_ONLY_SHA" ]]; }; then
    [[ $first == 0 ]] && out+=','
    out+=$(printf '{"workflowName":"CI","status":"%s","conclusion":"%s","headSha":"%s","databaseId":101}' \
      "$ci_status" "$ci_concl" "$sha")
    first=0
  fi
  ds_status=${GH_DOCS_STATUS:-completed}
  ds_concl=${GH_DOCS_CONCL:-success}
  if [[ ${GH_DOCS:-ok} != missing && ${GH_DOCS_MISSING_SHA:-} != "$sha" ]]; then
    [[ $first == 0 ]] && out+=','
    out+=$(printf '{"workflowName":"Docs","status":"%s","conclusion":"%s","headSha":"%s","databaseId":202}' \
      "$ds_status" "$ds_concl" "$sha")
  fi
  out+=']'
  printf '%s\n' "$out"
  exit 0
fi
if [[ ${1:-} == run && ${2:-} == view ]]; then
  if [[ ${GH_JOBS:-ok} == fail ]]; then
    printf '%s\n' '{"jobs":[{"name":"lint-build","conclusion":"success"},{"name":"unit","conclusion":"failure"},{"name":"integration","conclusion":"success"}]}'
  else
    printf '%s\n' '{"jobs":[{"name":"lint-build","conclusion":"success"},{"name":"unit","conclusion":"success"},{"name":"integration","conclusion":"success"}]}'
  fi
  exit 0
fi
printf '[]\n'
EOF
  chmod 755 "$SB/fakebin/"*
}

write_health() {
  printf '{"db":"ok","status":"ok","time":"2026-10-24T00:00:00Z","version":"%s"}\n' "$1" >"$SB/health.json"
}

reset_run_logs() {
  : >"$SB/log"
  : >"$SB/go.log"
  : >"$SB/systemctl.log"
  : >"$SB/gh.log"
  : >"$SB/pg_dump.log"
  : >"$SB/bin_exec.log"
  : >"$SB/curl.log"
}

TEST_BIN_OWNER=${TEST_BIN_OWNER:-$(id -un):$(id -un)}

run_ad() {
  env -i \
    PATH="$SB/fakebin:/usr/local/bin:/usr/bin:/bin" \
    HOME="$SB/home" \
    YXQ_DEPLOY_ROOT="$SB/root" \
    YXQ_SRC_DIR="$SB/root/src" \
    YXQ_LOG_FILE="$SB/log" \
    YXQ_LOCK_FILE="$SB/lock" \
    YXQ_HEALTH_URL="http://127.0.0.1:9/healthz" \
    YXQ_SERVICE="yxq-test" \
    YXQ_SERVICE_USER="$(id -un)" \
    YXQ_BIN_OWNER="$TEST_BIN_OWNER" \
    YXQ_MIN_FREE_MB=1 \
    YXQ_HEALTH_TIMEOUT=4 \
    YXQ_FAIL_BACKOFF=900 \
    YXQ_GH_BIN="$SB/fakebin/gh" \
    YXQ_GO_BIN="$SB/fakebin/go" \
    YXQ_GOFMT_BIN="$SB/fakebin/gofmt" \
    YXQ_PG_DUMP="$SB/fakebin/pg_dump" \
    ${PG_DUMP_FAIL:+PG_DUMP_FAIL="$PG_DUMP_FAIL"} \
    FAKE_PII_DRYRUN_N="${FAKE_PII_DRYRUN_N:-0}" \
    FAKE_PII_DRYRUN_ALREADY="${FAKE_PII_DRYRUN_ALREADY:-3}" \
    FAKE_PII_DRYRUN_FAIL="${FAKE_PII_DRYRUN_FAIL:-0}" \
    GH_CI="${GH_CI:-ok}" \
    GH_CI_STATUS="${GH_CI_STATUS:-completed}" \
    GH_CI_CONCL="${GH_CI_CONCL:-success}" \
    GH_DOCS="${GH_DOCS:-ok}" \
    GH_DOCS_STATUS="${GH_DOCS_STATUS:-completed}" \
    GH_DOCS_CONCL="${GH_DOCS_CONCL:-success}" \
    ${GH_DOCS_MISSING_SHA:+GH_DOCS_MISSING_SHA="$GH_DOCS_MISSING_SHA"} \
    ${FAKE_PII_ROTATE_FAIL:+FAKE_PII_ROTATE_FAIL="$FAKE_PII_ROTATE_FAIL"} \
    GH_JOBS="${GH_JOBS:-ok}" \
    ${GH_CI_ONLY_SHA:+GH_CI_ONLY_SHA="$GH_CI_ONLY_SHA"} \
    GOFMT_DIRTY="${GOFMT_DIRTY:-0}" \
    CURL_FAIL="${CURL_FAIL:-0}" \
    DF_FREE_MB="${DF_FREE_MB:-5000}" \
    ${YXQ_FAKE_REMOTE:+YXQ_FAKE_REMOTE="$YXQ_FAKE_REMOTE"} \
    ${YXQ_SIMULATE_CI:+YXQ_SIMULATE_CI="$YXQ_SIMULATE_CI"} \
    bash "$AUTODEPLOY" "$@"
}

commit_new() { # $1=type(code|docs) $2=message [$3=noreview]
  local file
  if [[ $1 == docs ]]; then
    file="docs/doc-$(date +%s%N).md"
  else
    file="main.go"
  fi
  printf '%s %s\n' "$1" "$(date +%s%N)" >>"$SB/work/$file"
  git -C "$SB/work" add -A
  if [[ ${3:-} == review || ( $1 == code && ${3:-} != noreview ) ]]; then
    git -C "$SB/work" commit -qm "$2" -m 'Reviewed-By: reviewer'
  else
    git -C "$SB/work" commit -qm "$2"
  fi
  git -C "$SB/work" push -q origin main
  git -C "$SB/work" rev-parse HEAD
}

commit_team() { # $1=message：.team/* 从 docs-only 移除，应按代码提交处理
  mkdir -p "$SB/work/.team"
  printf 'state %s\n' "$(date +%s%N)" >"$SB/work/.team/state-$(date +%s%N).txt"
  git -C "$SB/work" add -A
  git -C "$SB/work" commit -qm "$1" -m 'Reviewed-By: reviewer'
  git -C "$SB/work" push -q origin main
  git -C "$SB/work" rev-parse HEAD
}

echo "== autodeploy 沙箱单测 =="
setup

# 1) 已部署 == origin：不动作
reset_run_logs
run_ad --dry-run
rc=$?
assert_eq 0 "$rc" "S1 已最新时退出码 0"
assert_contains "已是最新" "$SB/log" "S1 日志说明已最新"
assert_empty_or_absent "$SB/go.log" "S1 未调用 go"
assert_empty_or_absent "$SB/systemctl.log" "S1 未重启服务"

# 2) 落后一个提交 + dry-run：只打印计划，不执行
C2=$(commit_new code '第二次提交')
reset_run_logs
run_ad --dry-run
rc=$?
assert_eq 0 "$rc" "S2 dry-run 退出码 0"
assert_contains "DRY-RUN 计划" "$SB/log" "S2 打印部署计划"
assert_contains "staging-${C2:0:7}" "$SB/log" "S2 计划包含目标版本"
assert_contains "build server/migrate/piirotate" "$SB/log" "S2 计划只构建 server/migrate/piirotate"
for app in seed token facebackfill thumbwarm regionfix; do
  assert_not_contains "$app" "$SB/log" "S2 计划未列运维 binary $app"
done
assert_eq "$C1" "$(cat "$SB/root/deployed.sha")" "S2 未更新 deployed.sha"
assert_eq "OLD-BINARY" "$(cat "$SB/root/bin/server")" "S2 未替换二进制"
assert_empty_or_absent "$SB/go.log" "S2 未构建"
assert_empty_or_absent "$SB/systemctl.log" "S2 未重启"

# 3) docs-only：只更新标记，不构建不重启（先把 C2 标记为已部署，模拟上一轮已部署）
printf '%s\n' "$C2" >"$SB/root/deployed.sha"
printf 'yaml\n' >"$SB/work/docs/only.md"
git -C "$SB/work" add -A
git -C "$SB/work" commit -qm '只改文档'
git -C "$SB/work" push -q origin main
C3=$(git -C "$SB/work" rev-parse HEAD)
reset_run_logs
run_ad
rc=$?
assert_eq 0 "$rc" "S3 docs-only 退出码 0"
assert_eq "$C3" "$(cat "$SB/root/deployed.sha")" "S3 已更新 deployed.sha"
assert_contains "CI 闸门通过" "$SB/log" "S3 docs-only 也过 CI/Docs 闸门"
assert_contains "已更新 deployed.sha" "$SB/log" "S3 日志说明只更新标记"
assert_contains "--commit $C2" "$SB/gh.log" "S3 docs-only CI 查最近 code commit"
assert_contains "--commit $C3" "$SB/gh.log" "S3 docs-only Docs 查当前 tip"
assert_empty_or_absent "$SB/go.log" "S3 docs-only 不构建"
assert_empty_or_absent "$SB/systemctl.log" "S3 docs-only 不重启"

# 3b) docs-only 但 Docs 红：拒绝更新 deployed.sha 并记录失败
printf 'yaml\n' >"$SB/work/docs/only-fail.md"
git -C "$SB/work" add -A
git -C "$SB/work" commit -qm '只改文档（Docs 会红）'
git -C "$SB/work" push -q origin main
C3B=$(git -C "$SB/work" rev-parse HEAD)
reset_run_logs
GH_DOCS_CONCL=failure run_ad
rc=$?
assert_eq 1 "$rc" "S3b docs-only Docs 红退出码 1"
assert_contains "CI 闸门失败" "$SB/log" "S3b 日志记录闸门失败"
assert_contains "Docs 失败" "$SB/log" "S3b 日志说明 Docs 失败"
assert_eq "$C3" "$(cat "$SB/root/deployed.sha")" "S3b deployed.sha 未变"
assert_empty_or_absent "$SB/go.log" "S3b 不构建"
assert_empty_or_absent "$SB/systemctl.log" "S3b 不重启"
assert_contains "$C3B" "$SB/root/autodeploy.failed" "S3b 记录失败退避"

# 3c) docs-only 且 Docs 仍在跑：等待下一轮，不写标记
printf 'yaml\n' >"$SB/work/docs/only-wait.md"
git -C "$SB/work" add -A
git -C "$SB/work" commit -qm '只改文档（Docs 进行中）'
git -C "$SB/work" push -q origin main
reset_run_logs
GH_DOCS_STATUS=in_progress run_ad
rc=$?
assert_eq 0 "$rc" "S3c docs-only Docs pending 退出码 0"
assert_contains "等待下一轮" "$SB/log" "S3c 等待下一轮"
assert_eq "$C3" "$(cat "$SB/root/deployed.sha")" "S3c deployed.sha 未变"

# 3e) docs-only tip 的 Docs run 尚未出现（旧 code commit Docs 为 success）：
#     必须等待当前 tip 的 Docs run，不能回退查询旧 sha 绕过门禁。
printf 'yaml\n' >"$SB/work/docs/only-missing.md"
git -C "$SB/work" add -A
git -C "$SB/work" commit -qm '只改文档（Docs run 尚未出现）'
git -C "$SB/work" push -q origin main
C3E=$(git -C "$SB/work" rev-parse HEAD)
reset_run_logs
GH_DOCS_MISSING_SHA="$C3E" run_ad
rc=$?
assert_eq 0 "$rc" "S3e Docs tip run missing 退出码 0（等待）"
assert_contains "等待 Docs run 出现（sha=${C3E:0:7}）" "$SB/log" "S3e 等待当前 tip 的 Docs run"
assert_contains "--commit $C3E" "$SB/gh.log" "S3e Docs 查询当前 tip（非旧 code commit）"
assert_eq "$C3" "$(cat "$SB/root/deployed.sha")" "S3e deployed.sha 未变"
assert_empty_or_absent "$SB/go.log" "S3e 不构建"

# 3d) .team/* 不算 docs-only：按代码变更走评审/CI（这里 dry-run 只看计划）
C3D=$(commit_team 'team 状态不算 docs-only')
reset_run_logs
run_ad --dry-run
rc=$?
assert_eq 0 "$rc" "S3d .team 变更 dry-run 退出码 0"
assert_contains "code=1" "$SB/log" "S3d .team 计为代码变更"
assert_contains "DRY-RUN 计划" "$SB/log" "S3d .team 变更打印部署计划"
assert_empty_or_absent "$SB/go.log" "S3d dry-run 不构建"

# 4) CI 红：不部署，退出码 1
C4=$(commit_new code '会红的提交')
reset_run_logs
GH_CI_CONCL=failure run_ad
rc=$?
assert_eq 1 "$rc" "S4 CI 红退出码 1"
assert_contains "CI 闸门失败" "$SB/log" "S4 记录 CI 闸门失败"
assert_eq "$C3" "$(cat "$SB/root/deployed.sha")" "S4 未更新 deployed.sha"
assert_eq "OLD-BINARY" "$(cat "$SB/root/bin/server")" "S4 未替换二进制"
assert_empty_or_absent "$SB/go.log" "S4 CI 红不构建"
assert_empty_or_absent "$SB/systemctl.log" "S4 CI 红不重启"

# 5) CI 未完成：等待下一轮，退出码 0
reset_run_logs
GH_CI_STATUS=in_progress run_ad --force
rc=$?
assert_eq 0 "$rc" "S5 CI 未完成退出码 0"
assert_contains "等待下一轮" "$SB/log" "S5 日志说明等待"
assert_empty_or_absent "$SB/go.log" "S5 未构建"
assert_empty_or_absent "$SB/systemctl.log" "S5 未重启"

# 6) run 级 success 但 unit job 失败：不部署
reset_run_logs
GH_JOBS=fail run_ad --force
rc=$?
assert_eq 1 "$rc" "S6 job 失败退出码 1"
assert_contains "required job 未 success" "$SB/log" "S6 报出失败 job"
assert_eq "$C3" "$(cat "$SB/root/deployed.sha")" "S6 未更新 deployed.sha"
assert_empty_or_absent "$SB/systemctl.log" "S6 未重启"

# 7) 健康检查失败：自动回滚，标记不变
C7=$(commit_new code '会导致健康失败')
reset_run_logs
write_health "staging-${C3:0:7}" # 新二进制永远不会匹配
run_ad --force
rc=$?
assert_eq 1 "$rc" "S7 健康失败退出码 1"
assert_contains "健康检查失败" "$SB/log" "S7 记录健康失败"
assert_contains "回滚完成" "$SB/log" "S7 回滚完成"
assert_eq "OLD-BINARY" "$(cat "$SB/root/bin/server")" "S7 server 已回滚"
assert_eq "$C3" "$(cat "$SB/root/deployed.sha")" "S7 deployed.sha 未变"
assert_eq 2 "$(grep -c 'systemctl restart' "$SB/systemctl.log")" "S7 重启两次（部署+回滚）"

# 8) 正常部署成功
C8=$(commit_new code '正常部署')
reset_run_logs
write_health "staging-${C8:0:7}"
run_ad
rc=$?
assert_eq 0 "$rc" "S8 部署成功退出码 0"
assert_eq "$C8" "$(cat "$SB/root/deployed.sha")" "S8 deployed.sha 已更新"
assert_contains "部署成功" "$SB/log" "S8 日志记录成功"
assert_contains "边缘预热完成：ok=28 fail=0 assetVersion=abc123" "$SB/log" "S8 边缘预热 14 路径×br/gzip"
assert_eq 28 "$(grep -c 'Accept-Encoding: br\|Accept-Encoding: gzip' "$SB/curl.log")" "S8 预热发出 28 次请求"
assert_contains "v=abc123" "$SB/curl.log" "S8 预热使用当版 assetVersion 查询串"
assert_eq 1 "$(grep -c 'systemctl restart' "$SB/systemctl.log")" "S8 只重启一次"
assert_eq "migrate piirotate server" "$(built_cmds)" "S8 部署构建清单仅 migrate/piirotate/server"
[[ -x $SB/root/bin/migrate && -x $SB/root/bin/piirotate ]] \
  && ok "S8 migrate/piirotate 已安装" || bad "S8 migrate/piirotate 未安装"
assert_eq "OLD-SEED" "$(cat "$SB/root/bin/seed")" "S8 未覆盖既有 seed（部署不构建运维 binary）"
[[ ! -e $SB/root/bin/token && ! -e $SB/root/bin/facebackfill && ! -e $SB/root/bin/thumbwarm && ! -e $SB/root/bin/regionfix ]] \
  && ok "S8 未安装 token/facebackfill/thumbwarm/regionfix" || bad "S8 部署误建了运维 binary"
assert_contains "fake-binary" "$SB/root/bin/server" "S8 server 已替换（占位内容）"

# 8b) docs-only tip：CI paths-ignore 不跑 tip；必须用前一个 code commit 的 CI run 部署
C8B_CODE=$(commit_new code '待部署代码')
C8B_TIP=$(commit_new docs 'docs-only tip')
reset_run_logs
write_health "staging-${C8B_TIP:0:7}"
GH_CI_ONLY_SHA="$C8B_CODE" run_ad
rc=$?
assert_eq 0 "$rc" "S8b docs-only tip 退出码 0"
assert_contains "改用 code commit ${C8B_CODE:0:7}" "$SB/log" "S8b 使用 code commit 查 CI"
assert_eq "$C8B_TIP" "$(cat "$SB/root/deployed.sha")" "S8b deployed.sha 已更新到 docs tip"
assert_eq 1 "$(grep -c 'systemctl restart' "$SB/systemctl.log")" "S8b 只重启一次"

# 9) 单实例：持锁时第二次调用直接跳过
(
  exec 9>"$SB/lock"
  flock 9
  sleep 3
) &
HOLDER=$!
sleep 1
reset_run_logs
run_ad --dry-run
rc=$?
assert_eq 0 "$rc" "S9 抢锁失败退出码 0"
assert_contains "已有 autodeploy 实例" "$SB/log" "S9 日志说明已有实例"
assert_empty_or_absent "$SB/gh.log" "S9 未访问 gh"
kill "$HOLDER" 2>/dev/null
wait "$HOLDER" 2>/dev/null

# 10) 源码脏：拒绝自动部署
C10=$(commit_new code '脏树测试')
printf 'local hotfix\n' >>"$SB/root/src/main.go"
reset_run_logs
write_health "staging-${C10:0:7}"
run_ad --force
rc=$?
assert_eq 1 "$rc" "S10 脏树退出码 1"
assert_contains "未提交改动" "$SB/log" "S10 日志说明脏树"
assert_eq "$C8B_TIP" "$(cat "$SB/root/deployed.sha")" "S10 未更新 deployed.sha"
assert_empty_or_absent "$SB/systemctl.log" "S10 未重启"
git -C "$SB/root/src" checkout -- . 2>/dev/null

# 11) dry-run 模拟 CI 红：只报告不执行
reset_run_logs
YXQ_SIMULATE_CI=fail run_ad --dry-run --force
rc=$?
assert_eq 1 "$rc" "S11 模拟 CI 红退出码 1"
assert_contains "模拟" "$SB/log" "S11 日志标注模拟"
assert_empty_or_absent "$SB/go.log" "S11 未构建"
assert_empty_or_absent "$SB/systemctl.log" "S11 未重启"
assert_eq "$C8B_TIP" "$(cat "$SB/root/deployed.sha")" "S11 未更新 deployed.sha"

# 12) 模拟参数不带 --dry-run：拒绝执行
reset_run_logs
YXQ_SIMULATE_CI=fail run_ad --force
rc=$?
assert_eq 2 "$rc" "S12 实跑禁止模拟退出码 2"
assert_empty_or_absent "$SB/systemctl.log" "S12 未重启"

# 13) 代码提交缺 Reviewed-By：拒绝部署
C13=$(commit_new code '缺少 Reviewed-By' noreview)
reset_run_logs
run_ad
rc=$?
assert_eq 1 "$rc" "S13 缺 Reviewed-By 退出码 1"
assert_contains "缺少 Reviewed-By trailer" "$SB/log" "S13 日志说明部署闸拒绝"
assert_eq "$C8B_TIP" "$(cat "$SB/root/deployed.sha")" "S13 未更新 deployed.sha"
assert_empty_or_absent "$SB/go.log" "S13 未构建"
assert_empty_or_absent "$SB/systemctl.log" "S13 未重启"

# 14) --force 例外：缺 Reviewed-By 仍可 dry-run 计划（提示警告）
reset_run_logs
run_ad --dry-run --force
rc=$?
assert_eq 0 "$rc" "S14 --force 例外退出码 0"
assert_contains "缺少 Reviewed-By trailer" "$SB/log" "S14 记录 --force 例外"
assert_contains "DRY-RUN 计划" "$SB/log" "S14 仍打印部署计划"
assert_empty_or_absent "$SB/go.log" "S14 未构建"
assert_empty_or_absent "$SB/systemctl.log" "S14 未重启"

# 15) 范围中间提交缺 trailer：tip 是已审 docs，仍必须拒绝
C15=$(commit_new docs '已审 docs' review)
reset_run_logs
run_ad
rc=$?
assert_eq 1 "$rc" "S15 中间代码提交缺 trailer 退出码 1"
assert_contains "拒绝部署" "$SB/log" "S15 部署闸拒绝"
assert_contains "${C13:0:7}" "$SB/log" "S15 日志点名 C13"
assert_eq "$C8B_TIP" "$(cat "$SB/root/deployed.sha")" "S15 未更新 deployed.sha"
assert_empty_or_absent "$SB/go.log" "S15 未构建"
assert_empty_or_absent "$SB/systemctl.log" "S15 未重启"

# 16) 旧已部署提交缺 trailer 不阻塞新提交（只检查 DEPLOYED..REMOTE）
printf '%s\n' "$C13" >"$SB/root/deployed.sha"
C16=$(commit_new code '已审新提交')
reset_run_logs
run_ad --dry-run
rc=$?
assert_eq 0 "$rc" "S16 旧提交缺 trailer 不误拒退出码 0"
assert_contains "范围内代码提交均含 Reviewed-By" "$SB/log" "S16 部署闸通过"
assert_contains "DRY-RUN 计划" "$SB/log" "S16 打印部署计划"
assert_empty_or_absent "$SB/go.log" "S16 未构建"
assert_empty_or_absent "$SB/systemctl.log" "S16 未重启"

# 16c) PII dry-run 失败：fail closed，不切换二进制、不重启
printf 'PII_SECRET=test-pii-secret-0123456789abcdef0123456789abcdef\n' >>"$SB/root/config/staging.env"
C16C=$(commit_new code 'PII dry-run 失败')
DEPLOYED_BEFORE_DRYRUN=$(cat "$SB/root/deployed.sha")
printf 'OLD-BINARY\n' >"$SB/root/bin/server"
reset_run_logs
write_health "staging-${C16C:0:7}"
FAKE_PII_DRYRUN_FAIL=1 run_ad
rc=$?
assert_eq 1 "$rc" "S16c dry-run 失败退出码 1"
assert_contains "dry-run 失败" "$SB/log" "S16c 日志记录 dry-run 失败"
assert_eq "$DEPLOYED_BEFORE_DRYRUN" "$(cat "$SB/root/deployed.sha")" "S16c deployed.sha 未变"
assert_eq "OLD-BINARY" "$(cat "$SB/root/bin/server")" "S16c 未切换 server"
assert_empty_or_absent "$SB/systemctl.log" "S16c 未重启/停服"
assert_contains "piirotate.next|-dry-run" "$SB/bin_exec.log" "S16c 调用 piirotate.next -dry-run"
! compgen -G "$SB/root/bin/*.next" >/dev/null \
  && ok "S16c 失败后不残留 *.next" || bad "S16c 失败后残留 *.next"

# 17) PII_SECRET 存在且 dry-run rotate>0：必须先备份、stop、migrate、piirotate，再 start 新二进制
C17=$(commit_new code 'PII rotate deploy')
reset_run_logs
write_health "staging-${C17:0:7}"
FAKE_PII_DRYRUN_N=2 run_ad
rc=$?
assert_eq 0 "$rc" "S17 PII 轮换部署退出码 0"
assert_contains "PII 轮换预检：rotate=2" "$SB/log" "S17 切换前 dry-run 预检"
assert_contains "piirotate.next|-dry-run" "$SB/bin_exec.log" "S17 dry-run 在切换前执行"
assert_contains "piirotate|" "$SB/bin_exec.log" "S17 执行实际轮换"
assert_contains "PII 轮换前备份" "$SB/log" "S17 先备份"
assert_contains "pii_rotating" "$SB/log" "S17 日志说明轮换进行中标记"
assert_contains "停止 yxq-test" "$SB/log" "S17 停止旧服务"
assert_contains "运行 PII 轮换" "$SB/log" "S17 执行轮换"
assert_contains "systemctl stop yxq-test" "$SB/systemctl.log" "S17 先 stop"
assert_contains "systemctl start yxq-test" "$SB/systemctl.log" "S17 后 start"
assert_eq 0 "$(grep -c 'systemctl restart' "$SB/systemctl.log")" "S17 不再 restart"
assert_contains "pg_dump" "$SB/pg_dump.log" "S17 轮换前 pg_dump"
assert_eq "$C17" "$(cat "$SB/root/deployed.sha")" "S17 deployed.sha 已更新"
assert_no_file "$SB/root/.pii_rotating" "S17 成功后删除 .pii_rotating"
[[ -f $SB/root/.pii_rotated ]] && ok "S17 保留 .pii_rotated 信息标记" || bad "S17 缺 .pii_rotated 信息标记"

# 18) PII 轮换成功后健康失败：拒绝回滚旧 binary
C18=$(commit_new code 'PII rotate health fail')
reset_run_logs
write_health "staging-${C17:0:7}" # 新版本永远不匹配
FAKE_PII_DRYRUN_N=2 run_ad
rc=$?
assert_eq 1 "$rc" "S18 轮换后健康失败退出码 1"
assert_contains "拒绝回滚" "$SB/log" "S18 拒绝回滚旧 binary"
assert_eq 0 "$(grep -c 'systemctl restart' "$SB/systemctl.log")" "S18 未 restart 回滚"
assert_eq "$C17" "$(cat "$SB/root/deployed.sha")" "S18 deployed.sha 未变"
[[ -f $SB/root/.pii_rotating ]] && ok "S18 轮换进行中标记保留" || bad "S18 轮换进行中标记丢失"

# 19) env 文件缺失：切换二进制之前就失败，bin/server 保持旧内容
C19=$(commit_new code 'env missing before switch')
printf 'SENTINEL-BINARY\n' >"$SB/root/bin/server"
mv "$SB/root/config/staging.env" "$SB/root/config/staging.env.bak"
reset_run_logs
run_ad
rc=$?
assert_eq 1 "$rc" "S19 env 缺失退出码 1"
assert_eq "SENTINEL-BINARY" "$(cat "$SB/root/bin/server")" "S19 未切换 server"
assert_empty_or_absent "$SB/systemctl.log" "S19 未重启服务"
mv "$SB/root/config/staging.env.bak" "$SB/root/config/staging.env"

# 20) PII dry-run rotate=0：不停服、不备份、不跑 piirotate；成功后清陈旧 .pii_rotating
C20=$(commit_new code 'PII rotate=0 普通部署')
reset_run_logs
write_health "staging-${C20:0:7}"
FAKE_PII_DRYRUN_N=0 run_ad
rc=$?
assert_eq 0 "$rc" "S20 rotate=0 部署退出码 0"
assert_contains "PII 轮换预检：rotate=0" "$SB/log" "S20 预检 rotate=0"
assert_contains "跳过停止服务/备份/轮换" "$SB/log" "S20 说明跳过轮换分支"
assert_contains "piirotate.next|-dry-run" "$SB/bin_exec.log" "S20 仅执行 dry-run"
assert_not_contains "piirotate|" "$SB/bin_exec.log" "S20 未执行实际 piirotate"
assert_empty_or_absent "$SB/pg_dump.log" "S20 未跑 pg_dump"
assert_not_contains "systemctl stop" "$SB/systemctl.log" "S20 未停服"
assert_contains "systemctl restart yxq-test" "$SB/systemctl.log" "S20 走普通 restart"
assert_eq "$C20" "$(cat "$SB/root/deployed.sha")" "S20 deployed.sha 已更新"
assert_no_file "$SB/root/.pii_rotating" "S20 成功部署清除陈旧 .pii_rotating"
[[ -f $SB/root/.pii_rotated ]] && ok "S20 永久 .pii_rotated 仍在但仅作信息" || bad "S20 .pii_rotated 丢失"

# 20b) 有永久 .pii_rotated 但无 .pii_rotating：允许回滚到上一版 post-split 二进制
C20B=$(commit_new code 'post-split rollback allowed')
reset_run_logs
write_health "staging-${C20:0:7}" # 新版本不匹配，触发回滚
FAKE_PII_DRYRUN_N=0 run_ad
rc=$?
assert_eq 1 "$rc" "S20b 健康失败退出码 1"
assert_contains "开始回滚" "$SB/log" "S20b 开始回滚"
assert_not_contains "拒绝回滚" "$SB/log" "S20b 永久 .pii_rotated 不阻断回滚"
assert_contains "回滚完成" "$SB/log" "S20b 回滚完成"
assert_eq 2 "$(grep -c 'systemctl restart' "$SB/systemctl.log")" "S20b 部署+回滚两次 restart"
assert_eq "$C20" "$(cat "$SB/root/deployed.sha")" "S20b deployed.sha 未变"

# 20c) .pii_rotating 存在：拒绝回滚
touch "$SB/root/.pii_rotating"
C20C=$(commit_new code 'rotating marker blocks rollback')
reset_run_logs
write_health "staging-${C20:0:7}"
FAKE_PII_DRYRUN_N=0 run_ad
rc=$?
assert_eq 1 "$rc" "S20c 健康失败退出码 1"
assert_contains "拒绝回滚" "$SB/log" "S20c .pii_rotating 阻断回滚"
assert_eq 1 "$(grep -c 'systemctl restart' "$SB/systemctl.log")" "S20c 仅部署 restart，未回滚重启"
assert_eq "$C20" "$(cat "$SB/root/deployed.sha")" "S20c deployed.sha 未变"
[[ -f $SB/root/.pii_rotating ]] && ok "S20c .pii_rotating 保留" || bad "S20c .pii_rotating 丢失"

# 20d) 轮换分支备份失败：尚未创建 .pii_rotating，必须自动回滚旧 binary 并重启
rm -f "$SB/root/.pii_rotating"
C20D=$(commit_new code 'PII backup fail')
reset_run_logs
write_health "staging-${C20:0:7}"
FAKE_PII_DRYRUN_N=2 PG_DUMP_FAIL=1 run_ad
rc=$?
assert_eq 1 "$rc" "S20d 备份失败退出码 1"
assert_contains "数据库备份失败" "$SB/log" "S20d 记录备份失败"
assert_contains "systemctl stop yxq-test" "$SB/systemctl.log" "S20d 已 stop"
assert_contains "开始回滚" "$SB/log" "S20d 备份失败自动回滚旧 binary"
assert_contains "回滚完成" "$SB/log" "S20d 回滚完成并重启"
assert_eq 0 "$(grep -c 'systemctl start' "$SB/systemctl.log")" "S20d 未 start 新二进制"
assert_eq "$C20" "$(cat "$SB/root/deployed.sha")" "S20d deployed.sha 未变"
assert_no_file "$SB/root/.pii_rotating" "S20d 备份失败未创建 .pii_rotating（允许回滚）"

# 20e) 轮换步骤本身失败：marker 已创建，保持 fail-closed，不回滚旧 binary
rm -f "$SB/root/.pii_rotating"
C20E=$(commit_new code 'PII rotate fail')
reset_run_logs
write_health "staging-${C20E:0:7}"
FAKE_PII_DRYRUN_N=2 FAKE_PII_ROTATE_FAIL=1 run_ad
rc=$?
assert_eq 1 "$rc" "S20e piirotate 失败退出码 1"
assert_contains "PII 轮换失败" "$SB/log" "S20e 记录轮换失败"
assert_contains "拒绝回滚" "$SB/log" "S20e piirotate 失败保持 fail-closed"
assert_eq 0 "$(grep -c 'systemctl start' "$SB/systemctl.log")" "S20e 未 start 新二进制"
assert_eq "$C20" "$(cat "$SB/root/deployed.sha")" "S20e deployed.sha 未变"
[[ -f $SB/root/.pii_rotating ]] && ok "S20e 轮换失败保留 .pii_rotating" || bad "S20e .pii_rotating 丢失"
rm -f "$SB/root/.pii_rotating"

# 21) Makefile：ops-build 覆盖运维 binary；ci/prepush 不调用它（部署侧的构建清单由 S8 断言）
REPO_ROOT=''
for cand in "$(dirname "$AUTODEPLOY")" "$(dirname "$AUTODEPLOY")/src" "$HERE/../.." "$(dirname "$AUTODEPLOY")/../.."; do
  if [[ -f $cand/Makefile && -d $cand/cmd/seed ]]; then REPO_ROOT=$(cd "$cand" && pwd); break; fi
done
if [[ -z $REPO_ROOT ]]; then
  bad "S21 找不到含 Makefile 的源码目录" "AUTODEPLOY=$AUTODEPLOY"
else
  ops_plan=$(make -C "$REPO_ROOT" --no-print-directory -n ops-build 2>/dev/null)
  for app in seed token facebackfill thumbwarm regionfix; do
    grep -qF -- "-o bin/$app ./cmd/$app" <<<"$ops_plan" \
      && ok "S21 ops-build 构建 $app" || bad "S21 ops-build 缺 $app"
  done
  grep -qE -- "-o bin/(server|migrate|piirotate) " <<<"$ops_plan" \
    && bad "S21 ops-build 混入部署 binary" || ok "S21 ops-build 不含 server/migrate/piirotate"
  for target in ci prepush; do
    plan=$(make -C "$REPO_ROOT" --no-print-directory -n "$target" 2>/dev/null)
    grep -qF -- 'ops-build' <<<"$plan" \
      && bad "S21 $target 调用了 ops-build" || ok "S21 $target 不调用 ops-build"
  done
  unit="$REPO_ROOT/deploy/systemd/yixianqian-next-test.service"
  for line in 'RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6' 'CapabilityBoundingSet=' \
              'ProtectKernelTunables=true' 'ProtectKernelModules=true' 'ProtectControlGroups=true' \
              'LockPersonality=true' 'UMask=0077'; do
    assert_contains "$line" "$unit" "S22 systemd 含 $line"
  done
  grep -qE '^ReadWritePaths=.*/bin' "$unit" \
    && bad "S22 ReadWritePaths 仍含 bin" || ok "S22 ReadWritePaths 不含 bin"
  assert_contains 'BIN_OWNER=${YXQ_BIN_OWNER:-root:root}' "$AUTODEPLOY" "S22 bin 默认属主 root:root"
fi

echo
printf '总计：%d PASS / %d FAIL\n' "$PASS" "$FAIL"
if ((FAIL > 0)); then
  echo "沙箱目录保留：$SB"
  exit 1
fi
rm -rf "$SB"
exit 0
