#!/usr/bin/env python3
"""静态资源版本门禁：generated assetVersion 必须与 web/static 内容一致。

assetVersion 不再是手工常量：`tools/assetversion` 会对 `web/static` 做确定性
内容哈希（排序路径 + NUL + 内容，跳过 `.gz`/`.br`，SHA-256 前 6 位）并写入
`internal/httpserver/asset_version_generated.go`。改了静态文件却没重跑
`go generate` 时，浏览器/边缘会继续命中旧 URL 的长期缓存，所以 CI 必须在
`go generate` **之前** 跑本门禁，避免 generate 静默把过期文件修好。

单一实现：本脚本只调用 `go run ./tools/assetversion -check`，不在 Python 里
复制哈希算法；CI 的 lint-build 在 setup-go 之后直接跑同一命令。

CLI 兼容：保留 `--repo`/`--base`。`--base` 只为历史调用方接受，不再做逐提交
「改了 web/static 必须手工 bump」检查（该检查随手工常量一起删除）。
"""
from __future__ import annotations

import argparse
import os
import subprocess
import sys
from pathlib import Path

DEFAULT_REPO = Path(__file__).resolve().parents[1]
GENERATED = "internal/httpserver/asset_version_generated.go"
GO_TOOL = "./tools/assetversion"


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument(
        "--base",
        default=os.environ.get("ASSET_VERSION_BASE", ""),
        help="兼容参数（不再参与判断；版本由内容哈希生成，无需手工 bump）",
    )
    ap.add_argument("--repo", default=str(DEFAULT_REPO), help="仓库路径（测试用）")
    args = ap.parse_args(argv)

    repo = Path(args.repo).resolve()
    if not (repo / "go.mod").is_file():
        print(f"asset-version: {repo} 不是 Go module（缺少 go.mod）", file=sys.stderr)
        return 1
    if not (repo / "tools/assetversion/main.go").is_file():
        print(f"asset-version: 缺少 tools/assetversion（{repo}）", file=sys.stderr)
        return 1
    if not (repo / GENERATED).exists():
        # 让 Go 工具给出与本地一致的「缺失/过期」信息，同时提前指出路径。
        print(f"asset-version: {GENERATED} 缺失；先运行 go generate ./...", file=sys.stderr)
        return 1

    try:
        proc = subprocess.run(
            ["go", "run", GO_TOOL, "-check"],
            cwd=repo,
            capture_output=True,
            text=True,
            timeout=300,
        )
    except FileNotFoundError:
        print("asset-version: 未找到 go；请安装 Go 或改用 make asset-version-check", file=sys.stderr)
        return 1
    except subprocess.TimeoutExpired:
        print("asset-version: go run ./tools/assetversion -check 超时", file=sys.stderr)
        return 1

    if proc.stdout:
        print(proc.stdout, end="")
    if proc.returncode != 0:
        if proc.stderr:
            print(proc.stderr, end="", file=sys.stderr)
        return 1

    base = f", base={args.base}" if args.base else ""
    print(f"asset-version ok{base}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
