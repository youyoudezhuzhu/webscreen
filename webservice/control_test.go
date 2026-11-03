package webservice

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func thDecodeControlView(t *testing.T, body []byte) ControlView {
	t.Helper()
	var view ControlView
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatalf("cannot decode ControlView: %v; body=%s", err, body)
	}
	return view
}

func TestControlStateWithoutSession(t *testing.T) {
	wm := thNewWM(t)
	router := thRouter(t, wm)

	w := thDo(t, router, http.MethodGet, "/api/control/state?device_identifier=missing", "", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("GET state without an active session = %d, want 404: %s", w.Code, w.Body.String())
	}

	w = thDo(t, router, http.MethodGet, "/api/control/state", "", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("GET state without device_identifier = %d, want 400", w.Code)
	}

	w = thDo(t, router, http.MethodPost, "/api/control/take", `{"device_identifier":"missing","receipt":0}`, nil)
	if w.Code != http.StatusConflict {
		t.Fatalf("take without an active session = %d, want 409: %s", w.Code, w.Body.String())
	}

	w = thDo(t, router, http.MethodPost, "/api/control/take", "{bad json", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("take with invalid JSON = %d, want 400", w.Code)
	}

	w = thDo(t, router, http.MethodPost, "/api/control/mode", `{"device_identifier":"missing","mode":"single"}`, nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("mode without an active session = %d, want 400", w.Code)
	}
}

func TestControlOwnershipLifecycle(t *testing.T) {
	wm := thNewWM(t)
	router := thRouter(t, wm)
	thInjectBroadcaster(t, wm, thDeviceID, 0, 1, 2)

	// Default mode is multi: every viewer may operate.
	w := thDo(t, router, http.MethodGet, "/api/control/state?device_identifier="+thDeviceID+"&receipt=1", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET state = %d: %s", w.Code, w.Body.String())
	}
	view := thDecodeControlView(t, w.Body.Bytes())
	if view.Mode != ControlModeMulti || !view.CanControl || view.IsController {
		t.Fatalf("default state = %+v, want multi/can_control", view)
	}
	if view.YourReceipt != 1 || view.LeaseTTLSeconds != int(controlLeaseTTL.Seconds()) ||
		view.RenewSeconds != int(controlLeaseRenew.Seconds()) {
		t.Fatalf("default state metadata = %+v", view)
	}

	// Invalid mode value.
	w = thDo(t, router, http.MethodPost, "/api/control/mode",
		`{"device_identifier":"`+thDeviceID+`","mode":"bogus"}`, nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid mode = %d, want 400", w.Code)
	}

	// Read-only mode rejects control.
	w = thDo(t, router, http.MethodPost, "/api/control/mode",
		`{"device_identifier":"`+thDeviceID+`","mode":"readonly"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("set readonly mode = %d: %s", w.Code, w.Body.String())
	}
	if v := thDecodeControlView(t, w.Body.Bytes()); v.Mode != ControlModeReadOnly {
		t.Fatalf("mode after set = %q, want readonly", v.Mode)
	}
	w = thDo(t, router, http.MethodPost, "/api/control/take",
		`{"device_identifier":"`+thDeviceID+`","receipt":1}`, nil)
	if w.Code != http.StatusConflict {
		t.Fatalf("take in readonly mode = %d, want 409: %s", w.Code, w.Body.String())
	}
	w = thDo(t, router, http.MethodGet, "/api/control/state?device_identifier="+thDeviceID+"&receipt=1", "", nil)
	view = thDecodeControlView(t, w.Body.Bytes())
	if view.CanControl || !strings.Contains(view.Reason, "read-only") {
		t.Fatalf("readonly state = %+v, want can_control=false with read-only reason", view)
	}

	// Single-controller mode: first take wins, others get 409 unless force.
	w = thDo(t, router, http.MethodPost, "/api/control/mode",
		`{"device_identifier":"`+thDeviceID+`","mode":"single"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("set single mode = %d", w.Code)
	}
	w = thDo(t, router, http.MethodPost, "/api/control/take",
		`{"device_identifier":"`+thDeviceID+`","receipt":1}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("take as receipt 1 = %d: %s", w.Code, w.Body.String())
	}
	view = thDecodeControlView(t, w.Body.Bytes())
	if !view.HasController || view.ControllerReceipt != 1 || !view.IsController || !view.CanControl {
		t.Fatalf("take view = %+v, want controller receipt 1", view)
	}

	w = thDo(t, router, http.MethodPost, "/api/control/take",
		`{"device_identifier":"`+thDeviceID+`","receipt":2}`, nil)
	if w.Code != http.StatusConflict {
		t.Fatalf("take by non-controller without force = %d, want 409: %s", w.Code, w.Body.String())
	}
	w = thDo(t, router, http.MethodPost, "/api/control/take",
		`{"device_identifier":"`+thDeviceID+`","receipt":2,"force":true}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("forced take = %d: %s", w.Code, w.Body.String())
	}
	view = thDecodeControlView(t, w.Body.Bytes())
	if view.ControllerReceipt != 2 {
		t.Fatalf("forced take view = %+v, want controller receipt 2", view)
	}

	// A session cannot take the lease on behalf of a receipt that does not
	// exist on this device.
	w = thDo(t, router, http.MethodPost, "/api/control/take",
		`{"device_identifier":"`+thDeviceID+`","receipt":99,"force":true}`, nil)
	if w.Code != http.StatusConflict {
		t.Fatalf("take with unknown receipt = %d, want 409", w.Code)
	}

	// Release/heartbeat are owner-only.
	w = thDo(t, router, http.MethodPost, "/api/control/release",
		`{"device_identifier":"`+thDeviceID+`","receipt":1}`, nil)
	if w.Code != http.StatusConflict {
		t.Fatalf("release by non-owner = %d, want 409", w.Code)
	}
	w = thDo(t, router, http.MethodPost, "/api/control/heartbeat",
		`{"device_identifier":"`+thDeviceID+`","receipt":2}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("heartbeat by owner = %d: %s", w.Code, w.Body.String())
	}
	view = thDecodeControlView(t, w.Body.Bytes())
	if !view.IsController || !view.CanControl {
		t.Fatalf("heartbeat view = %+v, want renewed lease", view)
	}
	w = thDo(t, router, http.MethodPost, "/api/control/heartbeat",
		`{"device_identifier":"`+thDeviceID+`","receipt":1}`, nil)
	if w.Code != http.StatusConflict {
		t.Fatalf("heartbeat by non-owner = %d, want 409", w.Code)
	}

	w = thDo(t, router, http.MethodPost, "/api/control/release",
		`{"device_identifier":"`+thDeviceID+`","receipt":2}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("release by owner = %d: %s", w.Code, w.Body.String())
	}
	view = thDecodeControlView(t, w.Body.Bytes())
	if view.HasController || view.ControllerReceipt != 0 {
		t.Fatalf("release view = %+v, want no controller", view)
	}
	w = thDo(t, router, http.MethodGet, "/api/control/state?device_identifier="+thDeviceID+"&receipt=2", "", nil)
	view = thDecodeControlView(t, w.Body.Bytes())
	if view.CanControl || view.HasController || view.Mode != ControlModeSingle {
		t.Fatalf("state after release = %+v, want single mode without controller", view)
	}

	// Switching back to multi restores universal control.
	w = thDo(t, router, http.MethodPost, "/api/control/mode",
		`{"device_identifier":"`+thDeviceID+`","mode":"multi"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("set multi mode = %d", w.Code)
	}
	view = thDecodeControlView(t, w.Body.Bytes())
	if view.Mode != ControlModeMulti || !view.CanControl {
		t.Fatalf("multi view = %+v", view)
	}
}

func TestControlAuditLogInDiagnostics(t *testing.T) {
	wm := thNewWM(t)
	router := thRouter(t, wm)
	thInjectBroadcaster(t, wm, thDeviceID, 0)

	if w := thDo(t, router, http.MethodPost, "/api/control/take",
		`{"device_identifier":"`+thDeviceID+`","receipt":0}`, nil); w.Code != http.StatusOK {
		t.Fatalf("take = %d: %s", w.Code, w.Body.String())
	}

	w := thDo(t, router, http.MethodGet, "/api/diagnostics", "", nil)
	var report DiagnosticsReport
	thDecodeInto(t, w, &report)
	if len(report.AuditLog) == 0 {
		t.Fatal("control.take must appear in the diagnostics audit log")
	}
	var found bool
	for _, entry := range report.AuditLog {
		if entry.Action == "control.take" && entry.Success {
			found = true
		}
	}
	if !found {
		t.Fatalf("audit log = %+v, want a successful control.take entry", report.AuditLog)
	}
}

func TestAllowControlDirect(t *testing.T) {
	wm := thNewWM(t)
	id := thDeviceID
	b := thInjectBroadcaster(t, wm, id, 0, 1)

	if ok, reason := wm.WebRTCManager.AllowControl("missing", 0); ok || reason == "" {
		t.Fatalf("AllowControl(unknown) = %v/%q, want false with reason", ok, reason)
	}
	if ok, reason := wm.WebRTCManager.AllowControl(id, 0); !ok || reason != "" {
		t.Fatalf("AllowControl(multi) = %v/%q, want true", ok, reason)
	}

	if _, err := wm.WebRTCManager.SetControlMode(id, ControlModeSingle); err != nil {
		t.Fatalf("SetControlMode(single): %v", err)
	}
	// First input auto-acquires in single mode; the second viewer is refused.
	if ok, _ := wm.WebRTCManager.AllowControl(id, 1); !ok {
		t.Fatal("first input in single mode must acquire control")
	}
	if ok, reason := wm.WebRTCManager.AllowControl(id, 0); ok || !strings.Contains(reason, "another client") {
		t.Fatalf("second viewer = %v/%q, want false/another client", ok, reason)
	}
	if view, _ := wm.WebRTCManager.ControlState(id, 1); !view.IsController {
		t.Fatalf("ControlState owner = %+v", view)
	}

	// An expired lease is no lease: another viewer may take over immediately.
	b.Lock.Lock()
	b.Control.ExpiresAt = time.Now().Add(-time.Second)
	b.Lock.Unlock()
	if ok, reason := wm.WebRTCManager.AllowControl(id, 0); !ok {
		t.Fatalf("expired lease must allow takeover, got %q", reason)
	}

	// A disconnected owner releases the lease so nobody waits for the TTL.
	wm.WebRTCManager.releaseControlOfSubscriber(b, 0)
	if view, _ := wm.WebRTCManager.ControlState(id, 0); view.HasController {
		t.Fatalf("lease still held after owner disconnect: %+v", view)
	}

	if _, err := wm.WebRTCManager.SetControlMode(id, ControlModeReadOnly); err != nil {
		t.Fatalf("SetControlMode(readonly): %v", err)
	}
	if ok, reason := wm.WebRTCManager.AllowControl(id, 1); ok || !strings.Contains(reason, "read-only") {
		t.Fatalf("readonly AllowControl = %v/%q", ok, reason)
	}
}
