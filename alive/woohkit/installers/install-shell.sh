#!/bin/sh
# @@APP_NAME@@ desktop shell installer (macOS) — 只装壳的那一条。
#
#   curl -fsSL https://raw.githubusercontent.com/@@REPO@@/main/install-shell.sh | @@ENV@@_SHELL_URL=https://… sh
#
# 只装 @@APP_NAME@@.app（完整安装里自带的那个小浏览器：没有工具栏、整窗毛玻璃），
# 前后端和自启一样不动。壳要打开的地址由 @@ENV@@_SHELL_URL 给，写进
# ~/.@@APP_ID@@/shell-url；壳开机先读它，读不到才退回它在构建时预设的地址，再退回
# 本机 @@DEFAULT_PORT@@ 端口的服务。
#
# 环境变量：
#   @@ENV@@_SHELL_URL   壳要打开的地址（不填=沿用壳里预设的那一个）
#   @@ENV@@_SHELL_HOME  壳放到哪个目录（默认 ~/Desktop）
#
# 本文件由 woohkit 在 release 时按项目配置渲染生成，勿手改。
set -eu

BASE="https://github.com/@@REPO@@/releases/latest/download"
ASSET="@@ASSET_SHELL_DARWIN@@"
APP="@@APP_NAME@@"
ID="@@APP_ID@@"
STATE_DIR="$HOME/.$ID"
SHELL_HOME="${@@ENV@@_SHELL_HOME:-$HOME/Desktop}"
DEST="$SHELL_HOME/$APP.app"

say() { printf '[%s] %s\n' "$ID" "$*"; }
die() { printf '[%s] %s\n' "$ID" "$*" >&2; exit 1; }

[ "$(uname -s)" = "Darwin" ] || die "这是 macOS 的壳安装器；Windows 用 install-shell.ps1"
[ -n "$ASSET" ] || die "这个项目还没有单独的壳包；完整版用 install.sh"
command -v curl >/dev/null 2>&1 || die "curl not found"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

say "downloading the desktop shell ($ASSET) ..."
curl -fsSL -o "$WORK/$ASSET" "$BASE/$ASSET" || die "download failed"
curl -fsSL -o "$WORK/SHA256SUMS" "$BASE/SHA256SUMS" || die "checksum manifest download failed"

say "verifying checksum ..."
expect="$(awk -v n="$ASSET" 'NF==2 && $2==n {print $1}' "$WORK/SHA256SUMS")"
[ -n "$expect" ] || die "$ASSET is not listed in SHA256SUMS"
if command -v sha256sum >/dev/null 2>&1; then
  actual="$(sha256sum "$WORK/$ASSET" | awk '{print $1}')"
else
  actual="$(shasum -a 256 "$WORK/$ASSET" | awk '{print $1}')"
fi
[ "$actual" = "$expect" ] || die "checksum mismatch (got $actual)"

say "installing the shell ..."
mkdir -p "$WORK/extract" "$SHELL_HOME"
tar -xzf "$WORK/$ASSET" -C "$WORK/extract"
[ -d "$WORK/extract/$APP.app" ] || die "archive is missing $APP.app"
rm -rf "$DEST"
cp -R "$WORK/extract/$APP.app" "$DEST"
# 浏览器/中转下载会带隔离属性：清掉，并重签一次（失败无妨）。
xattr -dr com.apple.quarantine "$DEST" 2>/dev/null || true
codesign --force -s - "$DEST" >/dev/null 2>&1 || true

# 壳要打开的地址：写进运行时那一份，壳开机先读它。
if [ -n "${@@ENV@@_SHELL_URL:-}" ]; then
  mkdir -p "$STATE_DIR"
  printf '%s\n' "${@@ENV@@_SHELL_URL}" > "$STATE_DIR/shell-url"
  say "the shell will open ${@@ENV@@_SHELL_URL}"
else
  say "no ${@@ENV@@}_SHELL_URL given — 壳沿用自己预设的那个地址"
fi

say "done — open $DEST"
