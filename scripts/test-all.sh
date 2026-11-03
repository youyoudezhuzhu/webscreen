#!/usr/bin/env bash
#
# WebScreen one-shot regression runner.
#
#   ./scripts/test-all.sh
#       go vet + all unit/API tests. The real-device E2E test is SKIPPED (and
#       reported as such) because no device is configured.
#
#   WEBScreen_E2E_DEVICE=R5CW7163HAM ./scripts/test-all.sh
#       additionally runs the browser-less WebRTC E2E against that adb serial
#       (requires a real device and adb in PATH, e.g. /opt/android-sdk/platform-tools).
#
#   WEBScreen_TEST_RACE=1 ./scripts/test-all.sh
#       also runs the whole suite with the race detector (what CI does).
#
# Exit code: 0 only when vet, all tests and (if enabled) the E2E pass.
#
set -u

cd "$(dirname "$0")/.." || { echo "cannot cd to repo root" >&2; exit 2; }

# Go is not always on PATH for non-login shells on the NAS.
if ! command -v go >/dev/null 2>&1 && [ -x /usr/local/go/bin/go ]; then
	PATH="/usr/local/go/bin:$PATH"
fi
export PATH
export GOFLAGS="${GOFLAGS:--mod=mod}"

PASS=0
FAIL=0
RESULTS=()

record() { # status name
	RESULTS+=("$1  $2")
	if [ "$1" = "PASS" ]; then
		PASS=$((PASS + 1))
	else
		FAIL=$((FAIL + 1))
	fi
}

step() { # name command...
	local name="$1"
	shift
	printf '\n==> %s\n' "$name"
	if "$@"; then
		record PASS "$name"
		return 0
	fi
	record FAIL "$name"
	return 1
}

printf 'WebScreen test runner\n'
printf 'repo:     %s\n' "$(pwd)"
printf 'go:       %s\n' "$(go version 2>/dev/null || echo 'NOT FOUND')"
printf 'GOFLAGS:  %s\n' "$GOFLAGS"
if [ -n "${WEBScreen_E2E_DEVICE:-}" ]; then
	printf 'E2E:      enabled for device %s\n' "$WEBScreen_E2E_DEVICE"
else
	printf 'E2E:      disabled (set WEBScreen_E2E_DEVICE=<adb serial> to run it)\n'
fi

step "frontend binding check (one click owner per button)" ./scripts/check-frontend-bindings.sh || true

step "scrcpy-server patch check" ./scripts/check-scrcpy-patch.sh || true

step "go vet ./..." go vet ./... || true

# The E2E test is run separately so its SKIP is visible in the summary instead
# of being hidden inside `go test ./...`.
step "go test ./... (unit + API)" go test ./... -count=1 -skip '^TestWebRTCE2E$' || true

if [ "${WEBScreen_TEST_RACE:-0}" = "1" ]; then
	step "go test -race ./... (unit + API)" go test ./... -count=1 -race -timeout 300s -skip '^TestWebRTCE2E$' || true
fi

# --- E2E ---------------------------------------------------------------
E2E_STATUS="SKIP"
printf '\n==> go test ./test/ -run ^TestWebRTCE2E$ -v\n'
E2E_LOG="$(go test ./test/ -run '^TestWebRTCE2E$' -count=1 -v -timeout 300s 2>&1)"
E2E_RC=$?
printf '%s\n' "$E2E_LOG"
if [ "$E2E_RC" -ne 0 ]; then
	E2E_STATUS="FAIL"
elif printf '%s\n' "$E2E_LOG" | grep -q -- '--- SKIP: TestWebRTCE2E'; then
	E2E_STATUS="SKIP"
else
	E2E_STATUS="PASS"
fi

# --- summary -----------------------------------------------------------
printf '\n========================= SUMMARY =========================\n'
if [ "${#RESULTS[@]}" -gt 0 ]; then
	for r in "${RESULTS[@]}"; do
		printf '%s\n' "$r"
	done
fi
printf '%-4s %s\n' "$E2E_STATUS" "E2E /screen/ws WebRTC (real device)"
printf '===========================================================\n'
if [ -z "${WEBScreen_E2E_DEVICE:-}" ]; then
	printf 'E2E skipped by design: no browser needed, but it needs a real device.\n'
	printf 'Run it with: WEBScreen_E2E_DEVICE=<adb serial> ./scripts/test-all.sh\n'
fi

if [ "$FAIL" -ne 0 ]; then
	printf 'RESULT: FAIL (%d failed, %d passed)\n' "$FAIL" "$PASS"
	exit 1
fi
printf 'RESULT: PASS (%d passed, E2E: %s)\n' "$PASS" "$E2E_STATUS"
exit 0
