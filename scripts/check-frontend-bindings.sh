#!/usr/bin/env bash
#
# Static guard for the Web UI: a button must have exactly one click owner.
#
# History: in 1.4.1 the "virtual keyboard" button was bound twice - once in
# screen.js and once in capabilities/uhid_keyboard.js. Because the handler is a
# *toggle*, one click opened and immediately closed the panel, which users
# reported as "clicking the virtual keyboard does nothing". The clipboard button
# had the same problem (two stacked dialogs).
#
# This script fails when screen.js starts binding one of those buttons again.
#
set -u

cd "$(dirname "$0")/.." || exit 2

SCREEN_JS="public/static/screen.js"
CAPS_DIR="public/static/capabilities"
fail=0

# Buttons owned by capability modules (screen.js may only toggle their disabled
# state, never their click handler).
owned_buttons="btnVirtualKeyboard:uhid_keyboard.js btnClipboard:clipboard.js btnUhidKeyboard:uhid_keyboard.js btnUhidMouse:uhid_mouse.js btnUhidGamepad:uhid_gamepad.js btnScreenOff:backlight.js"

for pair in $owned_buttons; do
	id=${pair%%:*}
	owner=${pair##*:}
	if [ ! -f "$CAPS_DIR/$owner" ]; then
		echo "FAIL: missing capability module $CAPS_DIR/$owner" >&2
		fail=1
		continue
	fi
	if grep -Fq "$id.addEventListener('click'" "$SCREEN_JS" 2>/dev/null; then
		echo "FAIL: $SCREEN_JS binds click on #$id, but $owner already owns it (double binding)" >&2
		fail=1
	fi
	if ! grep -Fq "$id" "$CAPS_DIR/$owner"; then
		echo "FAIL: $owner does not reference #$id any more (owner list is stale)" >&2
		fail=1
	fi
done

# screen.js must not call the virtual-keyboard toggle itself either.
if grep -Fq "WSVirtualKeyboard.toggle()" "$SCREEN_JS" 2>/dev/null; then
	echo "FAIL: $SCREEN_JS calls WSVirtualKeyboard.toggle() directly; the capability module owns it" >&2
	fail=1
fi

if [ "$fail" -ne 0 ]; then
	echo "frontend binding check: FAIL" >&2
	exit 1
fi
echo "frontend binding check: OK"
