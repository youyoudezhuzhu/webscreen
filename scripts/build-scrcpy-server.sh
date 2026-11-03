#!/usr/bin/env bash
#
# Rebuild the embedded scrcpy-server with the WebScreen "root secure capture"
# patch (opt-in privileged capture of FLAG_SECURE windows).
#
#   ./scripts/build-scrcpy-server.sh
#
# Requirements:
#   - ANDROID_HOME pointing at an SDK with platforms;android-36 and build-tools;36.0.0
#     (scrcpy 5.0.1 references API 35/36 symbols; older platforms do not compile)
#   - JDK 17+ (javac), python3, curl, unzip, patch
#
# The result is written to sdriver/scrcpy/bin/scrcpy-server-v5.0.1 (the file that
# //go:embed includes). The produced server keeps the upstream version string
# "5.0.1", so the Go client protocol is unchanged.
#
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

SCRCPY_VERSION="5.0.1"
PLATFORM="${ANDROID_PLATFORM:-36}"
BUILD_TOOLS="${ANDROID_BUILD_TOOLS:-36.0.0}"
ANDROID_HOME="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}"
PATCH_FILE="$ROOT/sdriver/scrcpy/patch/root-secure-capture.patch"
OUT="$ROOT/sdriver/scrcpy/bin/scrcpy-server-v${SCRCPY_VERSION}"

if [ -z "$ANDROID_HOME" ]; then
    echo "ANDROID_HOME (or ANDROID_SDK_ROOT) must point at an Android SDK" >&2
    exit 1
fi
for p in "$ANDROID_HOME/platforms/android-$PLATFORM/android.jar" "$ANDROID_HOME/build-tools/$BUILD_TOOLS/d8"; do
    if [ ! -e "$p" ]; then
        echo "missing SDK component: $p" >&2
        echo "install with: sdkmanager \"platforms;android-$PLATFORM\" \"build-tools;$BUILD_TOOLS\"" >&2
        exit 1
    fi
done
if [ ! -f "$PATCH_FILE" ]; then
    echo "patch file not found: $PATCH_FILE" >&2
    exit 1
fi

WORK="$(mktemp -d "${TMPDIR:-/tmp}/webscreen-scrcpy.XXXXXX")"
cleanup() { chmod -R u+rwX "$WORK" 2>/dev/null || true; rm -rf "$WORK" 2>/dev/null || true; }
trap cleanup EXIT

echo "== [1/4] fetching scrcpy v$SCRCPY_VERSION source (pinned) =="
curl -fsSL -o "$WORK/src.tar.gz" \
    "https://codeload.github.com/Genymobile/scrcpy/tar.gz/refs/tags/v$SCRCPY_VERSION"
tar -xzf "$WORK/src.tar.gz" -C "$WORK"
SRC="$(find "$WORK" -maxdepth 1 -type d -name "scrcpy-$SCRCPY_VERSION" | head -1)"
if [ -z "$SRC" ]; then
    echo "unexpected scrcpy source layout" >&2
    exit 1
fi
echo "   source: $SRC"

echo "== [2/4] applying WebScreen patch =="
( cd "$SRC" && patch -p1 --forward < "$PATCH_FILE" )
grep -q "WEBScreen privileged mode" "$SRC/server/src/main/java/com/genymobile/scrcpy/video/ScreenCapture.java" \
    || { echo "patch did not apply as expected" >&2; exit 1; }

echo "== [3/4] building server (platform-$PLATFORM, build-tools $BUILD_TOOLS) =="
( cd "$SRC/server" && \
  ANDROID_HOME="$ANDROID_HOME" ANDROID_PLATFORM="$PLATFORM" ANDROID_BUILD_TOOLS="$BUILD_TOOLS" \
  BUILD_DIR="$WORK/build" bash build_without_gradle.sh > "$WORK/build.log" 2>&1 ) \
  || { echo "server build failed:" >&2; tail -40 "$WORK/build.log" >&2; exit 1; }
SERVER_BIN="$WORK/build/scrcpy-server"
[ -s "$SERVER_BIN" ] || { echo "server binary not produced" >&2; tail -40 "$WORK/build.log" >&2; exit 1; }

# Sanity: the server is a zip containing classes.dex, so inspect the dex
# (grep on the zip itself would only see compressed bytes).
DEX_DUMP="$WORK/classes.dex"
unzip -p "$SERVER_BIN" classes.dex > "$DEX_DUMP" 2>/dev/null || { echo "no classes.dex in built server" >&2; exit 1; }
if ! grep -aq "secure_capture" "$DEX_DUMP"; then
    echo "built server does not contain the WebScreen patch" >&2
    exit 1
fi
if ! grep -aq "5\.0\.1" "$DEX_DUMP"; then
    echo "built server version mismatch (expected 5.0.1)" >&2
    exit 1
fi

echo "== [4/4] installing $OUT =="
cp -f "$SERVER_BIN" "$OUT"
chmod 644 "$OUT"
ls -l "$OUT"
sha256sum "$OUT"
echo "done: scrcpy-server v$SCRCPY_VERSION + root-secure-capture patch"
