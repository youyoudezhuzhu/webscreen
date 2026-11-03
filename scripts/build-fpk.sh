#!/bin/bash
# 构建 fnOS .fpk 包：编译 webscreen（linux/amd64）→ 取 adb → 生成图标 → fnpack 打包
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${ROOT}"

# 版本号唯一来源是 manifest（.version 仅作兼容保留）
VERSION="$(sed -n 's/^version[[:space:]]*=[[:space:]]*//p' fnpack/manifest | head -1 | tr -d '[:space:]')"
if ! printf '%s' "${VERSION}" | grep -E '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9]+)?$' >/dev/null; then
    echo "manifest 版本号非法：'${VERSION}'（必须形如 1.4.0 或 1.4.0-1）" >&2
    exit 1
fi
printf '%s\n' "${VERSION}" > fnpack/app/.version

PLATFORM_TOOLS_URL="https://dl.google.com/android/repository/platform-tools-latest-linux.zip"
BIN_DIR="fnpack/app/bin"

echo "== [1/6] 编译 webscreen (linux/amd64，含内嵌 recorder)，版本 ${VERSION} =="
mkdir -p "${BIN_DIR}"
# 必须走项目自带 Makefile：sdriver/linux/driver.go 用 //go:embed bin/recorder 内嵌
# sdriver/linux/bin/recorder，而该二进制被 .gitignore 忽略、只在构建时生成。
# 直接 go build 在干净检出里必然失败（pattern bin/recorder: no matching files found）。
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 make ci DIST_DIR=dist SUFFIX=-linux-amd64
cp -f dist/webscreen-linux-amd64 "${BIN_DIR}/webscreen"
file "${BIN_DIR}/webscreen"

echo "== [2/6] 准备 adb（Android platform-tools）=="
# adb 属于 Android platform-tools（Google），不提交进仓库，构建时下载后打进包内。
if [ ! -x "${BIN_DIR}/adb" ]; then
    tmp="$(mktemp -d)"
    curl -fsSL -o "${tmp}/platform-tools.zip" "${PLATFORM_TOOLS_URL}"
    python3 - "${tmp}/platform-tools.zip" "${BIN_DIR}" <<'PY'
import sys, zipfile, os
zip_path, out_dir = sys.argv[1], sys.argv[2]
os.makedirs(out_dir, exist_ok=True)
with zipfile.ZipFile(zip_path) as z:
    for name in ("platform-tools/adb", "platform-tools/NOTICE.txt"):
        info = z.getinfo(name)
        target = os.path.join(out_dir, os.path.basename(name))
        with z.open(info) as src, open(target, "wb") as dst:
            dst.write(src.read())
        if name.endswith("adb"):
            os.chmod(target, 0o755)
        print("extracted:", target)
PY
    rm -rf "${tmp}"
fi
# 注意：不要用 `adb version | head` —— 在 set -o pipefail 下 adb 会因 SIGPIPE 让整条流水线失败
adb_info="$("${BIN_DIR}/adb" version 2>&1 || true)"
printf '%s\n' "${adb_info}" | sed -n '1,2p'

echo "== [3/6] 生成应用图标 =="
python3 scripts/make-fpk-icons.py fnpack

echo "== [4/6] 权限修正 =="
chmod +x fnpack/cmd/* fnpack/fnpack-1.2.3-linux-amd64 "${BIN_DIR}/adb"

echo "== [5/6] 在独立暂存目录打包（不在仓库目录直接 fnpack build）=="
# fnpack 会把被处理目录封成 0000 ACL（连属主都删不掉），且会把它自己与历史
# .fpk 一起打进包里。因此复制到暂存目录再打包，产物再拷回来。
STAGE="$(mktemp -d)"
cleanup() {
    chmod -R u+rwX "${STAGE}" 2>/dev/null || true
    rm -rf "${STAGE}" 2>/dev/null || true
}
trap cleanup EXIT

mkdir -p "${STAGE}/webscreen"
cp -r fnpack/. "${STAGE}/webscreen/"
# 复制后立即修正权限：源目录带 TrimACL 时 cp -r 出来的目录可能是 d---------
chmod -R u+rwX "${STAGE}/webscreen"
# 不要把 fnpack 自身、历史产物、以及暂存残留打进包里
rm -f "${STAGE}/webscreen/fnpack-1.2.3-linux-amd64" "${STAGE}/webscreen"/*.fpk "${STAGE}/webscreen"/*.tgz \
      "${STAGE}/webscreen"/*.tar "${STAGE}/webscreen"/*.rotating.* 2>/dev/null || true

# fnpack 二进制从仓库取回（它不进包，但需要它来打包）
cp -f fnpack/fnpack-1.2.3-linux-amd64 "${STAGE}/fnpack" 2>/dev/null || true
chmod +x "${STAGE}/fnpack"

PACK_LOG="${STAGE}/pack.log"
( cd "${STAGE}/webscreen" && "${STAGE}/fnpack" build ) > "${PACK_LOG}" 2>&1 || true
# ⚠️ fnpack build 失败时仍可能返回 0，必须解析输出确认
if ! grep -q "Packing successfully" "${PACK_LOG}"; then
    echo "fnpack 打包失败：" >&2
    cat "${PACK_LOG}" >&2
    exit 1
fi
grep -E "Packing successfully|version" "${PACK_LOG}" || true

echo "== [6/6] 校验并回填产物 =="
FPK_PATH="$(find "${STAGE}/webscreen" -maxdepth 1 -name '*.fpk' | head -1)"
if [ -z "${FPK_PATH}" ]; then
    echo "未生成 .fpk" >&2
    exit 1
fi
cp -f "${FPK_PATH}" "fnpack/$(basename "${FPK_PATH}")"
FINAL="fnpack/$(basename "${FPK_PATH}")"
ls -la "${FINAL}"

# 双层 tar 校验：外层包含 manifest/cmd/config/wizard/ICON/app.tgz，
# 内层 app.tgz 必须含 bin/webscreen 与 ui/config
tar tzf "${FINAL}" | grep -E '^(manifest|cmd/main|config/privilege|ICON\.PNG|app\.tgz)$' >/dev/null \
    || { echo "fpk 外层结构不完整" >&2; tar tzf "${FINAL}" >&2; exit 1; }
# 注意：这里不能用 `grep -q`：它在匹配后立即关闭管道，tar 收到 SIGPIPE（141），
# 在 `set -o pipefail` 下整条管道判定失败 —— 表现为「明明有 bin/webscreen 却说缺少」。
APP_TGZ_LISTING="$(tar xzOf "${FINAL}" app.tgz | tar tzf -)"
printf '%s\n' "${APP_TGZ_LISTING}" | grep -E '^bin/webscreen$' >/dev/null \
    || { echo "app.tgz 内缺少 bin/webscreen" >&2; printf '%s\n' "${APP_TGZ_LISTING}" >&2; exit 1; }
printf '%s\n' "${APP_TGZ_LISTING}" | grep -E '^ui/config$' >/dev/null \
    || { echo "app.tgz 内缺少 ui/config" >&2; exit 1; }

echo "构建完成：版本 ${VERSION} → ${FINAL}"
