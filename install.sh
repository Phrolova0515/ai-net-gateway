#!/usr/bin/env bash
set -euo pipefail

REPO="${AINET_REPO:-Phrolova0515/ai-net-gateway}"
VERSION="${AINET_VERSION:-latest}"

fail() {
  printf '错误: %s\n' "$*" >&2
  exit 1
}

[ "$(uname -s)" = "Linux" ] || fail "此安装脚本仅用于 Linux（Windows/macOS 请前往 GitHub Releases 下载桌面安装包）。"

if [ "${EUID:-$(id -u)}" -eq 0 ] && [ -n "${SUDO_USER:-}" ]; then
  printf '提示: 检测到使用 sudo 运行。建议使用日常普通用户直接运行（无需 sudo），以免服务和配置写入 /root。\n' >&2
fi

case "$(uname -m)" in
  x86_64|amd64) ASSET="ainet-linux-amd64" ;;
  aarch64|arm64) ASSET="ainet-linux-arm64" ;;
  *) fail "暂不支持当前架构: $(uname -m)（仅支持 x86_64 与 arm64）。" ;;
esac

command -v curl >/dev/null 2>&1 || fail "未找到 curl，请先安装 curl。"

if command -v sha256sum >/dev/null 2>&1; then
  SHA_TOOL="sha256sum"
elif command -v shasum >/dev/null 2>&1; then
  SHA_TOOL="shasum -a 256"
else
  fail "未找到 sha256sum 或 shasum，无法校验安装包完整性。"
fi

if [ "$VERSION" = "latest" ]; then
  printf '正在查询 AI Net 最新正式版...\n'
  TAG=$(curl -fsSL -H "Accept: application/vnd.github+json" "https://api.github.com/repos/${REPO}/releases/latest" \
    | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)
  [ -n "$TAG" ] || fail "无法获取最新版本号，请检查网络或访问 https://github.com/${REPO}/releases"
else
  TAG="$VERSION"
fi

BASE_URL="${AINET_BASE_URL:-https://github.com/${REPO}/releases/download/${TAG}}"
TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/ainet-install.XXXXXX")"
trap 'rm -rf "$TMP_DIR"' EXIT

printf '正在下载 AI Net %s (%s)...\n' "$TAG" "$ASSET"
curl -fL --progress-bar -o "${TMP_DIR}/${ASSET}" "${BASE_URL}/${ASSET}"
curl -fsSL -o "${TMP_DIR}/SHA256SUMS.txt" "${BASE_URL}/SHA256SUMS.txt"

EXPECTED=$(awk -v f="$ASSET" '{ name=$2; sub(/^\*/, "", name); if (name == f) { print tolower($1); exit } }' "${TMP_DIR}/SHA256SUMS.txt")
[ -n "$EXPECTED" ] || fail "未在 SHA256SUMS.txt 中找到 ${ASSET} 的校验值。"

ACTUAL=$($SHA_TOOL "${TMP_DIR}/${ASSET}" | awk '{ print tolower($1) }')
[ "$ACTUAL" = "$EXPECTED" ] || fail "SHA-256 校验失败，已中止安装（期望 ${EXPECTED}，实际 ${ACTUAL}）。"

chmod 700 "${TMP_DIR}/${ASSET}"

# Test whether a controlling terminal can actually be opened for read/write.
if (exec 3<>/dev/tty) 2>/dev/null; then
  printf '校验通过，正在进入 AI Net 安装向导...\n\n'
  "${TMP_DIR}/${ASSET}" </dev/tty >/dev/tty 2>&1
else
  OUT="./${ASSET}"
  if (set -C; cat "${TMP_DIR}/${ASSET}" > "$OUT") 2>/dev/null; then
    chmod 755 "$OUT"
    printf '校验通过。当前无控制终端，已将程序保存到 %s\n请手动运行 %s 进入安装菜单。\n' "$OUT" "$OUT"
  else
    ALT="$(mktemp "./${ASSET}.${TAG}.XXXXXX")"
    cat "${TMP_DIR}/${ASSET}" > "$ALT"
    chmod 755 "$ALT"
    printf '校验通过。当前无控制终端，且 %s 已存在（未覆盖原文件），已将新程序保存到 %s\n请手动运行 %s 进入安装菜单。\n' "$OUT" "$ALT" "$ALT"
  fi
fi
