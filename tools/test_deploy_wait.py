#!/usr/bin/env python3
"""Unit tests for tools/agent/deploy_wait.sh (stdlib only, no network)."""

from __future__ import annotations

import json
import os
import re
import stat
import subprocess
import tempfile
import time
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / "agent" / "deploy_wait.sh"
LOOPBACK_URL = "http://127.0.0.1:8093/healthz"
PUBLIC_URL = "https://next.nantou.love/healthz"

CURL_STUB = """#!/bin/sh
set -u
url=""
for arg in "$@"; do
  case "$arg" in
    http://*|https://*) url=$arg ;;
  esac
done
printf 'curl %s\\n' "$url" >> "$STUB_LOG"
key=$(printf '%s' "$url" | tr -c 'A-Za-z0-9' '_')
count_file="$CURL_STUB_DIR/count_$key"
n=0
if [ -f "$count_file" ]; then
  n=$(cat "$count_file")
fi
n=$((n + 1))
printf '%s' "$n" > "$count_file"
if [ -f "$CURL_STUB_DIR/fail_$key" ]; then
  for i in $(cat "$CURL_STUB_DIR/fail_$key"); do
    if [ "$i" = "$n" ]; then
      exit 7
    fi
  done
fi
resp="$CURL_STUB_DIR/resp_${key}_$n"
if [ ! -f "$resp" ]; then
  resp="$CURL_STUB_DIR/resp_${key}_default"
fi
if [ ! -f "$resp" ]; then
  exit 7
fi
cat "$resp"
exit 0
"""

GH_STUB = """#!/bin/sh
printf 'gh %s\\n' "$*" >> "$STUB_LOG"
exit 1
"""


def url_key(url: str) -> str:
    return re.sub(r"[^A-Za-z0-9]", "_", url)


class DeployWaitTest(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory(prefix="deploy-wait-test-")
        self.addCleanup(self._tmp.cleanup)
        self.root = Path(self._tmp.name)
        self.bin_dir = self.root / "bin"
        self.stub_dir = self.root / "curl"
        self.repo = self.root / "repo"
        self.log = self.root / "stub.log"
        self.bin_dir.mkdir()
        self.stub_dir.mkdir()
        self.repo.mkdir()
        (self.root / "gitconfig").write_text("", encoding="utf-8")
        for name, content in (("curl", CURL_STUB), ("gh", GH_STUB)):
            path = self.bin_dir / name
            path.write_text(content, encoding="utf-8", newline="\n")
            path.chmod(path.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
        self.git_env = self._env()
        self._git("init", "-q")
        self._git("config", "user.name", "Test")
        self._git("config", "user.email", "test@example.com")
        self._git("config", "commit.gpgsign", "false")
        (self.repo / "README.md").write_text("# test\n", encoding="utf-8")
        self._git("add", "README.md")
        self._git("commit", "-q", "-m", "init")
        (self.repo / "main.go").write_text("package main\n", encoding="utf-8")
        self._git("add", "main.go")
        self._git("commit", "-q", "-m", "code")
        self.sha = self._git("rev-parse", "HEAD").strip()
        self.short = self.sha[:7]

    def _env(self, **extra: object) -> dict[str, str]:
        env = dict(os.environ)
        env["PATH"] = str(self.bin_dir) + os.pathsep + env.get("PATH", "")
        env["STUB_LOG"] = str(self.log)
        env["CURL_STUB_DIR"] = str(self.stub_dir)
        env["GIT_CONFIG_NOSYSTEM"] = "1"
        env["GIT_CONFIG_GLOBAL"] = str(self.root / "gitconfig")
        env["GIT_TERMINAL_PROMPT"] = "0"
        env["LC_ALL"] = "C"
        for key in ("HEALTH_URL", "YXQ_HEALTH_URL", "REPO", "SHA"):
            env.pop(key, None)
        env.update({key: str(value) for key, value in extra.items()})
        return env

    def _git(self, *args: str) -> str:
        proc = subprocess.run(
            ["git", *args],
            cwd=self.repo,
            env=self.git_env,
            capture_output=True,
            text=True,
            check=True,
        )
        return proc.stdout

    def set_response(self, url: str, body: str, call: int | None = None) -> None:
        key = url_key(url)
        suffix = "default" if call is None else str(call)
        (self.stub_dir / f"resp_{key}_{suffix}").write_text(body, encoding="utf-8")

    def set_fail(self, url: str, *calls: int) -> None:
        key = url_key(url)
        (self.stub_dir / f"fail_{key}").write_text(
            " ".join(str(call) for call in calls), encoding="utf-8"
        )

    def stub_curl_urls(self) -> list[str]:
        if not self.log.exists():
            return []
        urls = []
        for line in self.log.read_text(encoding="utf-8").splitlines():
            if line.startswith("curl "):
                urls.append(line[len("curl "):])
        return urls

    def run_deploy(
        self,
        args: tuple[str, ...] = (),
        extra_env: dict[str, object] | None = None,
        timeout: float = 10.0,
    ) -> tuple[subprocess.CompletedProcess[str], float]:
        env = self._env(**(extra_env or {}))
        start = time.monotonic()
        proc = subprocess.run(
            ["bash", str(SCRIPT), *args],
            cwd=self.repo,
            env=env,
            capture_output=True,
            text=True,
            timeout=timeout,
        )
        return proc, time.monotonic() - start

    def staging_body(self) -> str:
        return json.dumps(
            {"status": "ok", "db": "ok", "version": f"staging-{self.short}"}
        )

    def test_auto_selects_loopback_when_version_matches(self) -> None:
        self.set_response(LOOPBACK_URL, self.staging_body())
        proc, elapsed = self.run_deploy()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertLess(elapsed, 5.0)
        urls = self.stub_curl_urls()
        self.assertTrue(urls)
        self.assertTrue(all(url == LOOPBACK_URL for url in urls), urls)
        self.assertNotIn(PUBLIC_URL, urls)
        self.assertIn(f"staging-{self.short}", proc.stdout)

    def test_public_status_json_without_version_fails_fast(self) -> None:
        self.set_fail(LOOPBACK_URL, 1)
        self.set_response(PUBLIC_URL, '{"status":"ok","db":"ok"}')
        proc, elapsed = self.run_deploy()
        self.assertEqual(proc.returncode, 1)
        self.assertLess(elapsed, 5.0)
        self.assertIn("隐藏 version", proc.stderr)
        self.assertIn("127.0.0.1:8093", proc.stderr)
        urls = self.stub_curl_urls()
        self.assertIn(LOOPBACK_URL, urls)
        self.assertIn(PUBLIC_URL, urls)

    def test_yxq_health_url_overrides_loopback_probe(self) -> None:
        explicit = "http://explicit.example/healthz"
        self.set_response(LOOPBACK_URL, self.staging_body())
        self.set_response(explicit, '{"status":"ok","db":"ok"}')
        proc, elapsed = self.run_deploy(
            extra_env={"YXQ_HEALTH_URL": explicit}
        )
        self.assertEqual(proc.returncode, 1)
        self.assertLess(elapsed, 5.0)
        self.assertIn("隐藏 version", proc.stderr)
        self.assertEqual(self.stub_curl_urls(), [explicit])

    def test_health_url_overrides_yxq_health_url(self) -> None:
        primary = "http://primary.example/healthz"
        secondary = "http://secondary.example/healthz"
        self.set_response(primary, self.staging_body())
        self.set_response(secondary, '{"status":"ok","db":"ok"}')
        self.set_response(LOOPBACK_URL, self.staging_body())
        proc, elapsed = self.run_deploy(
            extra_env={"HEALTH_URL": primary, "YXQ_HEALTH_URL": secondary}
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertLess(elapsed, 5.0)
        urls = self.stub_curl_urls()
        self.assertTrue(urls)
        self.assertEqual(set(urls), {primary})

    def test_empty_and_unreachable_responses_wait_for_timeout(self) -> None:
        # Loopback is unreachable; public is reachable but returns an empty
        # body. Neither may trigger the hidden-version fast-fail path.
        self.set_fail(LOOPBACK_URL, 1)
        self.set_response(PUBLIC_URL, "")
        proc, elapsed = self.run_deploy(
            extra_env={"HEALTH_TIMEOUT": 2, "POLL": 1}, timeout=15.0
        )
        self.assertEqual(proc.returncode, 1)
        self.assertIn("healthz 超时", proc.stderr)
        self.assertNotIn("隐藏 version", proc.stderr)
        self.assertGreaterEqual(elapsed, 1.0)
        self.assertLess(elapsed, 8.0)
        urls = self.stub_curl_urls()
        self.assertIn(LOOPBACK_URL, urls)
        self.assertGreaterEqual(urls.count(PUBLIC_URL), 2)

    def test_all_unreachable_responses_wait_for_timeout(self) -> None:
        # No response files configured: every curl exits non-zero (unreachable).
        proc, elapsed = self.run_deploy(
            extra_env={"HEALTH_TIMEOUT": 2, "POLL": 1}, timeout=15.0
        )
        self.assertEqual(proc.returncode, 1)
        self.assertIn("healthz 超时", proc.stderr)
        self.assertNotIn("隐藏 version", proc.stderr)
        self.assertGreaterEqual(elapsed, 1.0)
        self.assertLess(elapsed, 8.0)
        urls = self.stub_curl_urls()
        self.assertIn(LOOPBACK_URL, urls)
        self.assertGreaterEqual(urls.count(PUBLIC_URL), 2)

    def test_initial_empty_then_staging_sha_passes(self) -> None:
        staging = self.staging_body()
        self.set_response(LOOPBACK_URL, staging, call=1)  # selection probe
        self.set_response(LOOPBACK_URL, "", call=2)  # initial health check
        self.set_response(LOOPBACK_URL, staging, call=3)  # next poll
        proc, elapsed = self.run_deploy(
            extra_env={"HEALTH_TIMEOUT": 5, "POLL": 1}
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertLess(elapsed, 5.0)
        self.assertIn("PASS healthz=", proc.stdout)
        self.assertIn(f"staging-{self.short}", proc.stdout)
        urls = self.stub_curl_urls()
        self.assertTrue(urls)
        self.assertTrue(all(url == LOOPBACK_URL for url in urls), urls)


if __name__ == "__main__":
    unittest.main()
