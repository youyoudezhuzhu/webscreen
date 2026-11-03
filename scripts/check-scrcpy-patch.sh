#!/usr/bin/env bash
# Verify that the committed scrcpy-server binary is the patched build:
#   - the patch file exists,
#   - the embedded dex contains the secure_capture option,
#   - the server version string is still 5.0.1 (protocol compatibility).
set -u
cd "$(dirname "$0")/.." || exit 2

PATCH="sdriver/scrcpy/patch/root-secure-capture.patch"
BIN="sdriver/scrcpy/bin/scrcpy-server-v5.0.1"
fail=0

[ -s "$PATCH" ] || { echo "FAIL: missing $PATCH" >&2; exit 1; }
grep -q "WEBScreen privileged mode" "$PATCH" || { echo "FAIL: patch does not contain the secure display branch" >&2; exit 1; }
[ -s "$BIN" ] || { echo "FAIL: missing $BIN" >&2; exit 1; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
unzip -p "$BIN" classes.dex > "$TMP/classes.dex" 2>/dev/null || { echo "FAIL: $BIN has no classes.dex" >&2; exit 1; }
grep -aq "secure_capture" "$TMP/classes.dex" || { echo "FAIL: embedded server is not the patched build" >&2; fail=1; }
grep -aq "5\.0\.1" "$TMP/classes.dex" || { echo "FAIL: embedded server version is not 5.0.1" >&2; fail=1; }

if [ "$fail" -ne 0 ]; then
	echo "scrcpy-server patch check: FAIL" >&2
	exit 1
fi
echo "scrcpy-server patch check: OK"
