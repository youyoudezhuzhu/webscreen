package webservice

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gin-gonic/gin"

	sagent "webscreen/streamAgent"
	"webscreen/utils"
)

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// thNewWM builds an isolated WebMaster for a test: the data directory (PIN,
// JWT key, device registry) is redirected to a temp dir so tests never touch
// the real deployment state. The returned instance has no background
// goroutines (supervisor/adb manager are not started).
func thNewWM(t *testing.T) *WebMaster {
	t.Helper()
	t.Setenv("webscreen_datadir", t.TempDir())
	// Health/status mode assertions must not depend on another test having
	// toggled the process-wide local-root flag.
	prevLocalRoot := utils.IsLocalRootMode()
	utils.SetLocalRootMode(false)
	t.Cleanup(func() { utils.SetLocalRootMode(prevLocalRoot) })
	return New(WebMasterConfig{}, fstest.MapFS{})
}

func thRouter(t *testing.T, wm *WebMaster) *gin.Engine {
	t.Helper()
	wm.setRouter()
	if wm.router == nil {
		t.Fatal("setRouter did not set wm.router")
	}
	return wm.router
}

func thDo(t *testing.T, h http.Handler, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return thDoFrom(t, h, "192.0.2.1:1234", method, target, body, headers)
}

func thDoFrom(t *testing.T, h http.Handler, remoteAddr, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr *strings.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	} else {
		rdr = strings.NewReader("")
	}
	req := httptest.NewRequest(method, target, rdr)
	req.RemoteAddr = remoteAddr
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func thDecodeMap(t *testing.T, w *httptest.ResponseRecorder) map[string]json.RawMessage {
	t.Helper()
	var out map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("response is not a JSON object (status %d): %v; body=%q", w.Code, err, w.Body.String())
	}
	return out
}

func thRequireKeys(t *testing.T, obj map[string]json.RawMessage, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if _, ok := obj[k]; !ok {
			t.Fatalf("response is missing key %q; body keys=%v", k, thKeys(obj))
		}
	}
}

func thKeys(obj map[string]json.RawMessage) []string {
	out := make([]string, 0, len(obj))
	for k := range obj {
		out = append(out, k)
	}
	return out
}

func thDecodeInto(t *testing.T, w *httptest.ResponseRecorder, v any) {
	t.Helper()
	if err := json.Unmarshal(w.Body.Bytes(), v); err != nil {
		t.Fatalf("cannot decode response into %T (status %d): %v; body=%q", v, w.Code, err, w.Body.String())
	}
}

// thInjectBroadcaster registers a device pipeline directly in the manager.
// It is the unit-test stand-in for a real /screen/ws negotiation: everything
// above this layer (HTTP handlers, summaries, control ownership) behaves
// exactly as with a real subscriber.
func thInjectBroadcaster(t *testing.T, wm *WebMaster, deviceIdentifier string, receipts ...uint32) *DeviceBroadcaster {
	t.Helper()
	b := &DeviceBroadcaster{
		DeviceID:    "R5CW7163HAM",
		DeviceType:  "android",
		CodecKey:    "video/H264+audio/opus",
		Subscribers: make(map[uint32]*Subscriber, len(receipts)),
	}
	for _, r := range receipts {
		b.Subscribers[r] = &Subscriber{CreatedAt: time.Now()}
	}
	wm.WebRTCManager.Lock()
	wm.WebRTCManager.broadcasters[deviceIdentifier] = b
	wm.WebRTCManager.Unlock()
	return b
}

const thDeviceID = "android_R5CW7163HAM_127.0.0.1_0"

// ---------------------------------------------------------------------------
// /healthz
// ---------------------------------------------------------------------------

func TestHealthzEndpoint(t *testing.T) {
	wm := thNewWM(t)
	router := thRouter(t, wm)
	wm.health.setState(StateRunning, "ready")

	cases := []struct {
		state    ServerState
		httpCode int
		status   string
	}{
		{StateRunning, http.StatusOK, "ok"},
		{StateStarting, http.StatusOK, "ok"},
		{StateDegraded, http.StatusOK, "degraded"},
		{StateRecovering, http.StatusOK, "degraded"},
		{StateStopped, http.StatusServiceUnavailable, "error"},
		{StateStopping, http.StatusServiceUnavailable, "error"},
		{StateError, http.StatusServiceUnavailable, "error"},
	}
	for _, tc := range cases {
		wm.health.setState(tc.state, "test")
		w := thDo(t, router, http.MethodGet, "/healthz", "", nil)
		if w.Code != tc.httpCode {
			t.Errorf("state %s: /healthz HTTP %d, want %d (body=%s)", tc.state, w.Code, tc.httpCode, w.Body.String())
			continue
		}
		obj := thDecodeMap(t, w)
		thRequireKeys(t, obj, "status", "state", "version", "uptime_seconds", "time", "mode")
		var body struct {
			Status   string  `json:"status"`
			State    string  `json:"state"`
			Version  string  `json:"version"`
			Uptime   float64 `json:"uptime_seconds"`
			Time     string  `json:"time"`
			Mode     string  `json:"mode"`
			DataDir  string  `json:"data_dir"`
			Home     string  `json:"home"`
			Devices  any     `json:"devices"`
			Sessions any     `json:"sessions"`
			PIN      any     `json:"pin"`
		}
		thDecodeInto(t, w, &body)
		if body.Status != tc.status {
			t.Errorf("state %s: status = %q, want %q", tc.state, body.Status, tc.status)
		}
		if body.State != string(tc.state) {
			t.Errorf("state %s: state field = %q", tc.state, body.State)
		}
		if body.Version != AppVersion {
			t.Errorf("state %s: version = %q, want %q", tc.state, body.Version, AppVersion)
		}
		if body.Uptime < 0 {
			t.Errorf("state %s: negative uptime %v", tc.state, body.Uptime)
		}
		if _, err := time.Parse(time.RFC3339, body.Time); err != nil {
			t.Errorf("state %s: time %q is not RFC3339: %v", tc.state, body.Time, err)
		}
		if body.Mode != "nas" {
			t.Errorf("state %s: mode = %q, want nas", tc.state, body.Mode)
		}
		if body.DataDir != os.Getenv("webscreen_datadir") {
			t.Errorf("state %s: data_dir = %q, want %q", tc.state, body.DataDir, os.Getenv("webscreen_datadir"))
		}
		// /healthz is public and must never leak device/PIN/session data.
		if body.Devices != nil || body.Sessions != nil || body.PIN != nil {
			t.Errorf("state %s: /healthz leaks sensitive fields: %s", tc.state, w.Body.String())
		}
	}
}

func TestHealthzPublicEvenWithPINEnabled(t *testing.T) {
	wm := thNewWM(t)
	router := thRouter(t, wm)
	wm.SetPIN("123456")
	wm.health.setState(StateRunning, "ready")

	w := thDo(t, router, http.MethodGet, "/healthz", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("/healthz with PIN enabled = %d, want 200 (operational probes are public)", w.Code)
	}
}

// ---------------------------------------------------------------------------
// /api/status
// ---------------------------------------------------------------------------

func TestStatusEndpointContract(t *testing.T) {
	wm := thNewWM(t)
	router := thRouter(t, wm)
	wm.host = "127.0.0.1"
	wm.port = "8079"

	wm.health.setState(StateRunning, "service started")
	wm.health.SetComponent(CompHTTP, CompOK, "listening", nil)
	wm.health.SetComponent(CompADB, CompOK, "", nil)
	wm.health.RecordError(CompVideo, "video stalled")
	wm.health.noteRecoveryAttempt()
	wm.health.noteRecoverySuccess()
	wm.extraWarnings = []string{"extra warning for test"}

	w := thDo(t, router, http.MethodGet, "/api/status", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("/api/status HTTP %d, want 200: %s", w.Code, w.Body.String())
	}
	obj := thDecodeMap(t, w)
	thRequireKeys(t, obj, "state", "state_since", "state_message", "version", "mode",
		"auth_enabled", "started_at", "now", "uptime_seconds", "host", "port",
		"devices", "sessions", "pipeline", "recovery", "components", "last_error", "warnings")

	var report StatusReport
	thDecodeInto(t, w, &report)
	if report.State != string(StateRunning) {
		t.Fatalf("state = %q, want RUNNING", report.State)
	}
	if report.StateMessage != "service started" {
		t.Fatalf("state_message = %q", report.StateMessage)
	}
	if report.Version != AppVersion {
		t.Fatalf("version = %q, want %q", report.Version, AppVersion)
	}
	if report.Mode != "nas" {
		t.Fatalf("mode = %q, want nas", report.Mode)
	}
	if report.AuthEnabled {
		t.Fatal("auth_enabled = true, want false (no PIN configured)")
	}
	if report.Host != "127.0.0.1" || report.Port != "8079" {
		t.Fatalf("host/port = %q/%q", report.Host, report.Port)
	}
	if report.UptimeSeconds < 0 {
		t.Fatalf("uptime_seconds = %v", report.UptimeSeconds)
	}
	if report.Sessions.MaxPerDevice != MAX_CLIENTS_PER_DEVICE {
		t.Fatalf("sessions.max_per_device = %d, want %d", report.Sessions.MaxPerDevice, MAX_CLIENTS_PER_DEVICE)
	}
	if report.Pipeline.VideoCodec == nil || report.Pipeline.AudioCodec == nil {
		t.Fatalf("pipeline codec maps must be objects, not null: %+v", report.Pipeline)
	}
	if len(report.Components) != 2 {
		t.Fatalf("components = %+v, want 2 entries", report.Components)
	}
	if report.Components[0].Name != CompADB {
		t.Fatalf("components must be sorted by name, got %+v", report.Components)
	}
	if report.LastError == nil || report.LastError.Component != CompVideo || report.LastError.Count != 1 {
		t.Fatalf("last_error = %+v", report.LastError)
	}
	if report.Recovery.Attempts != 1 || report.Recovery.Success != 1 {
		t.Fatalf("recovery = %+v, want attempts 1 success 1", report.Recovery)
	}
	if report.Recovery.LastAt.IsZero() {
		t.Fatal("recovery.last_at must be set")
	}
	var hasNoAuthWarning bool
	for _, warning := range report.Warnings {
		if strings.Contains(warning, "无认证") {
			hasNoAuthWarning = true
		}
	}
	if !hasNoAuthWarning {
		t.Fatalf("warnings = %v, want the no-auth risk warning", report.Warnings)
	}
	var hasExtra bool
	for _, warning := range report.Warnings {
		if warning == "extra warning for test" {
			hasExtra = true
		}
	}
	if !hasExtra {
		t.Fatalf("warnings = %v, want extra warning to be surfaced", report.Warnings)
	}

	// Enabling a PIN removes the no-auth warning and protects the endpoint.
	wm.SetPIN("123456")
	token, err := wm.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	authHeaders := map[string]string{"Authorization": "Bearer " + token}
	w = thDo(t, router, http.MethodGet, "/api/status", "", authHeaders)
	if w.Code != http.StatusOK {
		t.Fatalf("/api/status with token HTTP %d: %s", w.Code, w.Body.String())
	}
	report = StatusReport{}
	thDecodeInto(t, w, &report)
	if !report.AuthEnabled {
		t.Fatal("auth_enabled = false after setting a PIN")
	}
	for _, warning := range report.Warnings {
		if strings.Contains(warning, "无认证") {
			t.Fatalf("no-auth warning still present after enabling PIN: %v", report.Warnings)
		}
	}
}

func TestStatusPipelineSummary(t *testing.T) {
	wm := thNewWM(t)
	router := thRouter(t, wm)
	wm.health.setState(StateRunning, "ready")

	b := thInjectBroadcaster(t, wm, thDeviceID, 0)
	b.Agent = sagent.New(sagent.AgentConfig{DeviceType: "android", DeviceID: "R5CW7163HAM"}, nil, nil)

	w := thDo(t, router, http.MethodGet, "/api/status", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("/api/status HTTP %d: %s", w.Code, w.Body.String())
	}
	var report StatusReport
	thDecodeInto(t, w, &report)
	if report.Pipeline.Agents != 1 {
		t.Fatalf("pipeline.agents = %d, want 1", report.Pipeline.Agents)
	}
	if report.Pipeline.Alive != 0 {
		t.Fatalf("pipeline.alive = %d, want 0 (agent has no driver in this unit test)", report.Pipeline.Alive)
	}
	if report.Pipeline.Degraded != 1 {
		t.Fatalf("pipeline.degraded = %d, want 1 (dead pipeline)", report.Pipeline.Degraded)
	}
	if report.Sessions.Active != 1 || report.Sessions.Devices != 1 {
		t.Fatalf("sessions = %+v, want active 1 devices 1", report.Sessions)
	}
}

// ---------------------------------------------------------------------------
// /api/diagnostics
// ---------------------------------------------------------------------------

func TestDiagnosticsEndpointContract(t *testing.T) {
	wm := thNewWM(t)
	router := thRouter(t, wm)
	wm.health.setState(StateRunning, "ready")
	wm.health.SetComponent(CompHTTP, CompOK, "", nil)
	wm.health.RecordError(CompVideo, "video stalled")
	wm.health.Audit("127.0.0.1", "auth.login", "PIN accepted", true)

	b := thInjectBroadcaster(t, wm, thDeviceID, 3)
	b.Agent = sagent.New(sagent.AgentConfig{DeviceType: "android", DeviceID: "R5CW7163HAM"}, nil, nil)
	b.Subscribers[3].statsMu.Lock()
	b.Subscribers[3].clientStats = ClientStats{RTTMs: 12.5, FPS: 59.8, BitrateKbps: 4200}
	b.Subscribers[3].statsMu.Unlock()

	w := thDo(t, router, http.MethodGet, "/api/diagnostics", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("/api/diagnostics HTTP %d: %s", w.Code, w.Body.String())
	}
	obj := thDecodeMap(t, w)
	thRequireKeys(t, obj, "status", "build", "runtime", "config", "devices", "pipelines",
		"sessions", "errors", "transitions", "audit_log")

	var report DiagnosticsReport
	thDecodeInto(t, w, &report)
	if report.Status.State != string(StateRunning) {
		t.Fatalf("status.state = %q, want RUNNING", report.Status.State)
	}
	if report.Build.Version != AppVersion {
		t.Fatalf("build.version = %q, want %q", report.Build.Version, AppVersion)
	}
	if report.Build.Scrcpy == "" {
		t.Fatal("build.scrcpy_version is empty")
	}
	if report.Build.GoVersion != runtime.Version() {
		t.Fatalf("build.go_version = %q, want %q", report.Build.GoVersion, runtime.Version())
	}
	if report.Runtime.GoVersion != runtime.Version() {
		t.Fatalf("runtime.go_version = %q, want %q", report.Runtime.GoVersion, runtime.Version())
	}
	if report.Runtime.Goroutines <= 0 {
		t.Fatalf("runtime.goroutines = %d", report.Runtime.Goroutines)
	}
	if report.Config.Mode != "nas" {
		t.Fatalf("config.mode = %q, want nas", report.Config.Mode)
	}
	if report.Config.MaxClientsPerDev != MAX_CLIENTS_PER_DEVICE {
		t.Fatalf("config.max_clients_per_device = %d, want %d", report.Config.MaxClientsPerDev, MAX_CLIENTS_PER_DEVICE)
	}
	if report.Config.VideoStallThreshM != videoStallThreshold.Milliseconds() {
		t.Fatalf("config.video_stall_threshold_ms = %d, want %d", report.Config.VideoStallThreshM, videoStallThreshold.Milliseconds())
	}
	if report.Config.UDPPortRange != udpPortRangeString() {
		t.Fatalf("config.udp_port_range = %q, want %q", report.Config.UDPPortRange, udpPortRangeString())
	}
	if report.Config.DataDir != os.Getenv("webscreen_datadir") {
		t.Fatalf("config.data_dir = %q, want the temp data dir", report.Config.DataDir)
	}
	if len(report.Errors) != 1 || report.Errors[0].Component != CompVideo {
		t.Fatalf("errors = %+v, want the recorded video error", report.Errors)
	}
	if len(report.Transitions) == 0 {
		t.Fatal("transitions must record the STOPPED -> RUNNING change")
	}
	if len(report.Pipelines) != 1 {
		t.Fatalf("pipelines = %+v, want 1", report.Pipelines)
	}
	if report.Pipelines[0].DeviceIdentifier != thDeviceID {
		t.Fatalf("pipelines[0].device_identifier = %q, want %q", report.Pipelines[0].DeviceIdentifier, thDeviceID)
	}
	if report.Pipelines[0].Agent == nil {
		t.Fatal("pipelines[0].agent is nil")
	}
	if len(report.Sessions) != 1 {
		t.Fatalf("sessions = %+v, want 1", report.Sessions)
	}
	if report.Sessions[0].Client.RTTMs != 12.5 || report.Sessions[0].Client.FPS != 59.8 {
		t.Fatalf("sessions[0].client = %+v", report.Sessions[0].Client)
	}
	if len(report.AuditLog) != 1 || report.AuditLog[0].Action != "auth.login" || !report.AuditLog[0].Success {
		t.Fatalf("audit_log = %+v", report.AuditLog)
	}
}

// ---------------------------------------------------------------------------
// /api/session/stats + /api/session/keyframe
// ---------------------------------------------------------------------------

func TestSessionStatsEndpoint(t *testing.T) {
	wm := thNewWM(t)
	router := thRouter(t, wm)

	w := thDo(t, router, http.MethodPost, "/api/session/stats", "{not json", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid JSON: HTTP %d, want 400", w.Code)
	}
	w = thDo(t, router, http.MethodPost, "/api/session/stats", `{}`, nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing device_identifier: HTTP %d, want 400: %s", w.Code, w.Body.String())
	}
	w = thDo(t, router, http.MethodPost, "/api/session/stats",
		`{"device_identifier":"`+thDeviceID+`","receipt":0,"stats":{"rtt_ms":1}}`, nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown session: HTTP %d, want 404: %s", w.Code, w.Body.String())
	}
	var errBody struct {
		Error string `json:"error"`
	}
	thDecodeInto(t, w, &errBody)
	if errBody.Error != "session not found" {
		t.Fatalf("error = %q, want %q", errBody.Error, "session not found")
	}

	thInjectBroadcaster(t, wm, thDeviceID, 3)
	statsJSON := `{"device_identifier":"` + thDeviceID + `","receipt":3,"stats":{` +
		`"rtt_ms":12.5,"jitter_ms":1.2,"packet_loss_percent":0.5,"fps":59.8,` +
		`"bitrate_kbps":4200,"video_width":1080,"video_height":2640,` +
		`"frames_decoded":1000,"frames_dropped":2,"freeze_count":1,"audio_bitrate_kbps":96}}`
	w = thDo(t, router, http.MethodPost, "/api/session/stats", statsJSON, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("known session: HTTP %d, want 200: %s", w.Code, w.Body.String())
	}
	var okBody struct {
		OK bool `json:"ok"`
	}
	thDecodeInto(t, w, &okBody)
	if !okBody.OK {
		t.Fatalf("response = %s, want {\"ok\":true}", w.Body.String())
	}

	sessions := wm.WebRTCManager.SnapshotSessions()
	if len(sessions) != 1 {
		t.Fatalf("sessions = %+v, want 1", sessions)
	}
	got := sessions[0].Client
	if got.RTTMs != 12.5 || got.FPS != 59.8 || got.BitrateKbps != 4200 ||
		got.VideoWidth != 1080 || got.VideoHeight != 2640 || got.FramesDecoded != 1000 ||
		got.PacketLossPercent != 0.5 {
		t.Fatalf("merged client stats = %+v", got)
	}
	if got.UpdatedAt.IsZero() {
		t.Fatal("stats.updated_at must be stamped by the server")
	}

	// Receipt mismatch must not update another viewer's session.
	w = thDo(t, router, http.MethodPost, "/api/session/stats",
		`{"device_identifier":"`+thDeviceID+`","receipt":9,"stats":{"rtt_ms":1}}`, nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("wrong receipt: HTTP %d, want 404", w.Code)
	}

	// The diagnostics endpoint must expose the merged stats.
	w = thDo(t, router, http.MethodGet, "/api/diagnostics", "", nil)
	var report DiagnosticsReport
	thDecodeInto(t, w, &report)
	if len(report.Sessions) != 1 || report.Sessions[0].Client.RTTMs != 12.5 {
		t.Fatalf("diagnostics sessions = %+v", report.Sessions)
	}
}

func TestSessionKeyframeEndpoint(t *testing.T) {
	wm := thNewWM(t)
	router := thRouter(t, wm)

	w := thDo(t, router, http.MethodPost, "/api/session/keyframe", "{not json", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid JSON: HTTP %d, want 400", w.Code)
	}

	w = thDo(t, router, http.MethodPost, "/api/session/keyframe",
		`{"device_identifier":"unknown"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("unknown device: HTTP %d, want 200", w.Code)
	}
	var okBody struct {
		OK bool `json:"ok"`
	}
	thDecodeInto(t, w, &okBody)
	if okBody.OK {
		t.Fatal("keyframe request for an unknown device must return ok=false")
	}

	b := thInjectBroadcaster(t, wm, thDeviceID, 0)
	w = thDo(t, router, http.MethodPost, "/api/session/keyframe",
		`{"device_identifier":"`+thDeviceID+`"}`, nil)
	thDecodeInto(t, w, &okBody)
	if okBody.OK {
		t.Fatal("keyframe request without an agent must return ok=false")
	}

	b.Agent = sagent.New(sagent.AgentConfig{DeviceType: "android", DeviceID: "R5CW7163HAM"}, nil, nil)
	w = thDo(t, router, http.MethodPost, "/api/session/keyframe",
		`{"device_identifier":"`+thDeviceID+`"}`, nil)
	thDecodeInto(t, w, &okBody)
	if !okBody.OK {
		t.Fatalf("keyframe request with an agent must return ok=true: %s", w.Body.String())
	}
}

// ---------------------------------------------------------------------------
// authentication
// ---------------------------------------------------------------------------

func TestAuthMiddleware(t *testing.T) {
	wm := thNewWM(t)
	router := thRouter(t, wm)

	// No PIN configured: everything is reachable (explicit -no-auth mode).
	if w := thDo(t, router, http.MethodGet, "/api/status", "", nil); w.Code != http.StatusOK {
		t.Fatalf("no-auth /api/status = %d, want 200", w.Code)
	}

	wm.SetPIN("123456")

	// Enabling the PIN must protect the very next request (middleware checks
	// the live auth mode, not the value at startup).
	w := thDo(t, router, http.MethodGet, "/api/status", "", map[string]string{"Accept": "application/json"})
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated API request = %d, want 401: %s", w.Code, w.Body.String())
	}
	var errBody struct {
		Error string `json:"error"`
	}
	thDecodeInto(t, w, &errBody)
	if errBody.Error != "unauthorized" {
		t.Fatalf("401 body = %s, want {\"error\":\"unauthorized\"}", w.Body.String())
	}

	// Browser navigation is redirected to the unlock page instead of showing
	// a raw JSON error.
	w = thDo(t, router, http.MethodGet, "/console", "", map[string]string{"Accept": "text/html,application/xhtml+xml"})
	if w.Code != http.StatusFound {
		t.Fatalf("unauthenticated HTML navigation = %d, want 302", w.Code)
	}
	if loc := w.Header().Get("Location"); loc != "/unlock" {
		t.Fatalf("redirect Location = %q, want /unlock", loc)
	}
	if w := thDo(t, router, http.MethodGet, "/screen/R5CW7163HAM", "", map[string]string{"Accept": "text/html"}); w.Code != http.StatusFound {
		t.Fatalf("unauthenticated /screen/:id = %d, want 302", w.Code)
	}

	// Public endpoints stay public.
	if w := thDo(t, router, http.MethodGet, "/api/auth/info", "", nil); w.Code != http.StatusOK {
		t.Fatalf("/api/auth/info with PIN enabled = %d, want 200", w.Code)
	}
	wm.health.setState(StateRunning, "ready")
	if w := thDo(t, router, http.MethodGet, "/healthz", "", nil); w.Code != http.StatusOK {
		t.Fatalf("/healthz with PIN enabled = %d, want 200", w.Code)
	}

	// Wrong PIN.
	w = thDo(t, router, http.MethodPost, "/api/unlock", `{"pin":"000000"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("wrong PIN unlock HTTP %d, want 200", w.Code)
	}
	var unlockBody struct {
		Result    string `json:"result"`
		LeftTries int    `json:"leftTries"`
	}
	thDecodeInto(t, w, &unlockBody)
	if unlockBody.Result != "failed" || unlockBody.LeftTries != 4 {
		t.Fatalf("wrong PIN response = %+v, want failed/leftTries 4", unlockBody)
	}

	// Correct PIN returns a token and a session cookie.
	w = thDo(t, router, http.MethodPost, "/api/unlock", `{"pin":"123456"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("correct PIN unlock HTTP %d: %s", w.Code, w.Body.String())
	}
	var unlockOK struct {
		Result string `json:"result"`
		Token  string `json:"token"`
	}
	thDecodeInto(t, w, &unlockOK)
	if unlockOK.Result != "success" || unlockOK.Token == "" {
		t.Fatalf("correct PIN response = %+v", unlockOK)
	}
	var cookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == "auth_token" {
			cookie = c
		}
	}
	if cookie == nil || cookie.Value == "" {
		t.Fatalf("unlock did not set the auth_token cookie: %v", w.Result().Cookies())
	}
	cookieReq := thDo(t, router, http.MethodGet, "/api/status", "", map[string]string{
		"Cookie": cookie.Name + "=" + cookie.Value,
	})
	if cookieReq.Code != http.StatusOK {
		t.Fatalf("cookie-authenticated /api/status = %d, want 200", cookieReq.Code)
	}

	// Bearer token works too (CLI/scripts).
	w = thDo(t, router, http.MethodGet, "/api/status", "", map[string]string{
		"Authorization": "Bearer " + unlockOK.Token,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("bearer-authenticated /api/status = %d, want 200", w.Code)
	}

	// Garbage token is rejected.
	w = thDo(t, router, http.MethodGet, "/api/status", "", map[string]string{
		"Authorization": "Bearer not-a-token",
	})
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("garbage token = %d, want 401", w.Code)
	}
}

func TestUnlockWhenAuthDisabled(t *testing.T) {
	wm := thNewWM(t)
	router := thRouter(t, wm)

	w := thDo(t, router, http.MethodPost, "/api/unlock", `{"pin":"whatever"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("/api/unlock without PIN: HTTP %d, want 200", w.Code)
	}
	var body struct {
		Result string `json:"result"`
	}
	thDecodeInto(t, w, &body)
	if body.Result != "success" {
		t.Fatalf("result = %q, want success", body.Result)
	}
	// With authentication disabled the endpoint is a no-op success; it does
	// not even parse the body.
	if w := thDo(t, router, http.MethodPost, "/api/unlock", "{bad json", nil); w.Code != http.StatusOK {
		t.Fatalf("invalid unlock JSON without auth = %d, want 200", w.Code)
	}
}

func TestUnlockLockout(t *testing.T) {
	wm := thNewWM(t)
	router := thRouter(t, wm)
	wm.SetPIN("123456")

	const attacker = "198.51.100.7:4444"
	if w := thDoFrom(t, router, "198.51.100.8:1111", http.MethodPost, "/api/unlock", "{bad json", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid unlock JSON with auth enabled = %d, want 400", w.Code)
	}
	for i := 0; i < unlockMaxAttempts; i++ {
		w := thDoFrom(t, router, attacker, http.MethodPost, "/api/unlock", `{"pin":"999999"}`, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("attempt %d: HTTP %d, want 200", i+1, w.Code)
		}
		var body struct {
			Result    string `json:"result"`
			LeftTries int    `json:"leftTries"`
		}
		thDecodeInto(t, w, &body)
		if body.Result != "failed" {
			t.Fatalf("attempt %d: result = %q, want failed", i+1, body.Result)
		}
		if want := unlockMaxAttempts - (i + 1); body.LeftTries != want {
			t.Fatalf("attempt %d: leftTries = %d, want %d", i+1, body.LeftTries, want)
		}
	}

	// Locked out: even the correct PIN is refused and lockUntil is reported.
	w := thDoFrom(t, router, attacker, http.MethodPost, "/api/unlock", `{"pin":"123456"}`, nil)
	var locked struct {
		Result    string `json:"result"`
		LeftTries int    `json:"leftTries"`
		LockUntil string `json:"lockUntil"`
	}
	thDecodeInto(t, w, &locked)
	if locked.Result != "failed" || locked.LeftTries != 0 || locked.LockUntil == "" {
		t.Fatalf("locked response = %+v, want failed/leftTries 0/lockUntil", locked)
	}

	// The lockout is keyed by client IP: another address is unaffected.
	other := thDoFrom(t, router, "203.0.113.9:5555", http.MethodPost, "/api/unlock", `{"pin":"123456"}`, nil)
	var otherBody struct {
		Result string `json:"result"`
	}
	thDecodeInto(t, other, &otherBody)
	if otherBody.Result != "success" {
		t.Fatalf("correct PIN from another IP = %q, want success (lockout must be per-IP)", otherBody.Result)
	}
}

func TestSetPINEndpoint(t *testing.T) {
	wm := thNewWM(t)
	router := thRouter(t, wm)
	wm.SetPIN("123456")
	token, err := wm.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	auth := map[string]string{"Authorization": "Bearer " + token}

	// Requires authentication while a PIN is set.
	if w := thDo(t, router, http.MethodPost, "/api/auth/pin", `{"enabled":true,"pin":"654321"}`, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /api/auth/pin = %d, want 401", w.Code)
	}
	if w := thDo(t, router, http.MethodPost, "/api/auth/pin", "{bad", auth); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid body = %d, want 400", w.Code)
	}
	if w := thDo(t, router, http.MethodPost, "/api/auth/pin", `{"enabled":true,"pin":"12345"}`, auth); w.Code != http.StatusBadRequest {
		t.Fatalf("5-digit PIN = %d, want 400: %s", w.Code, w.Body.String())
	}
	if w := thDo(t, router, http.MethodPost, "/api/auth/pin", `{"enabled":true,"pin":"abcdef"}`, auth); w.Code != http.StatusBadRequest {
		t.Fatalf("non-digit PIN = %d, want 400", w.Code)
	}

	// Changing the PIN takes effect immediately and is persisted.
	w := thDo(t, router, http.MethodPost, "/api/auth/pin", `{"enabled":true,"pin":"654321"}`, auth)
	if w.Code != http.StatusOK {
		t.Fatalf("valid PIN change = %d: %s", w.Code, w.Body.String())
	}
	if !wm.pinMatches("654321") {
		t.Fatal("new PIN is not active")
	}
	persisted, err := os.ReadFile(PINFile())
	if err != nil || strings.TrimSpace(string(persisted)) != "654321" {
		t.Fatalf("PIN was not persisted: data=%q err=%v", string(persisted), err)
	}

	// Disabling authentication requires the explicit enabled:false and warns
	// the caller about the risk.
	w = thDo(t, router, http.MethodPost, "/api/auth/pin", `{"enabled":false}`, auth)
	if w.Code != http.StatusOK {
		t.Fatalf("disable auth = %d: %s", w.Code, w.Body.String())
	}
	var disabled struct {
		Result  string `json:"result"`
		Enabled bool   `json:"enabled"`
		Warning string `json:"warning"`
	}
	thDecodeInto(t, w, &disabled)
	if disabled.Result != "success" || disabled.Enabled || disabled.Warning == "" {
		t.Fatalf("disable response = %+v", disabled)
	}
	if wm.authEnabled() {
		t.Fatal("auth still enabled after enabled:false")
	}
	if _, err := os.Stat(PINFile()); !os.IsNotExist(err) {
		t.Fatalf("PIN file still exists after disabling auth: %v", err)
	}
	if w := thDo(t, router, http.MethodGet, "/api/status", "", nil); w.Code != http.StatusOK {
		t.Fatalf("/api/status after disabling auth = %d, want 200", w.Code)
	}
}

func TestAuthInfoAndLogout(t *testing.T) {
	wm := thNewWM(t)
	router := thRouter(t, wm)

	w := thDo(t, router, http.MethodGet, "/api/auth/info", "", nil)
	var info struct {
		Enabled bool   `json:"enabled"`
		Mode    string `json:"mode"`
	}
	thDecodeInto(t, w, &info)
	if info.Enabled || info.Mode != "none" {
		t.Fatalf("auth info = %+v, want disabled/none", info)
	}

	wm.SetPIN("123456")
	w = thDo(t, router, http.MethodGet, "/api/auth/info", "", nil)
	thDecodeInto(t, w, &info)
	if !info.Enabled || info.Mode != "pin" {
		t.Fatalf("auth info = %+v, want enabled/pin", info)
	}

	token, err := wm.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	w = thDo(t, router, http.MethodPost, "/api/auth/logout", "", map[string]string{
		"Authorization": "Bearer " + token,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("/api/auth/logout = %d, want 200", w.Code)
	}
	var found bool
	for _, c := range w.Result().Cookies() {
		if c.Name == "auth_token" {
			found = true
			if c.Value != "" || c.MaxAge > 0 {
				t.Fatalf("logout cookie = %+v, want an expired empty cookie", c)
			}
		}
	}
	if !found {
		t.Fatal("logout did not clear the auth_token cookie")
	}
}

// ---------------------------------------------------------------------------
// pure helpers / wire-format details
// ---------------------------------------------------------------------------

func TestAllowedOrigin(t *testing.T) {
	t.Setenv("webscreen_allow_any_origin", "")

	mk := func(host, origin string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "http://"+host+"/screen/ws", nil)
		req.Host = host
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		return req
	}

	if !allowedOrigin(mk("nas.local:8079", "")) {
		t.Error("non-browser client (no Origin) must be allowed")
	}
	if !allowedOrigin(mk("nas.local:8079", "http://nas.local:8079")) {
		t.Error("same-origin upgrade must be allowed")
	}
	if !allowedOrigin(mk("nas.local:8079", "HTTP://NAS.LOCAL:8079")) {
		t.Error("origin comparison must be case-insensitive")
	}
	if allowedOrigin(mk("nas.local:8079", "http://evil.example.com")) {
		t.Error("cross-origin upgrade must be rejected (WebSocket hijacking)")
	}

	t.Setenv("webscreen_allow_any_origin", "1")
	if !allowedOrigin(mk("nas.local:8079", "http://evil.example.com")) {
		t.Error("webscreen_allow_any_origin=1 must restore permissive behaviour")
	}
}

func TestTrustedProxiesParsing(t *testing.T) {
	t.Setenv("webscreen_trusted_proxies", "")
	if got := trustedProxies(); got != nil {
		t.Fatalf("trustedProxies() = %v, want nil (trust nobody by default)", got)
	}
	t.Setenv("webscreen_trusted_proxies", " 10.0.0.0/8 , 192.168.1.0/24 ,, ")
	got := trustedProxies()
	if len(got) != 2 || got[0] != "10.0.0.0/8" || got[1] != "192.168.1.0/24" {
		t.Fatalf("trustedProxies() = %v", got)
	}
}

func TestIsTruthy(t *testing.T) {
	for _, v := range []string{"1", "true", "TRUE", "yes", "on", " On "} {
		if !isTruthy(v) {
			t.Errorf("isTruthy(%q) = false, want true", v)
		}
	}
	for _, v := range []string{"", "0", "false", "no", "off", "random"} {
		if isTruthy(v) {
			t.Errorf("isTruthy(%q) = true, want false", v)
		}
	}
}

func TestContainsDeviceID(t *testing.T) {
	if !containsDeviceID("android_R5CW7163HAM_127.0.0.1_0", "R5CW7163HAM") {
		t.Error("identifier must match the embedded device id")
	}
	if containsDeviceID("", "R5CW7163HAM") || containsDeviceID("android_X_0", "") {
		t.Error("empty inputs must not match")
	}
}

func TestSDPOffersH265(t *testing.T) {
	if !sdpOffersH265("m=video 9 UDP/TLS/RTP/SAVPF 110\r\na=rtpmap:110 H265/90000\r\n") {
		t.Error("H265 in SDP not detected")
	}
	if !sdpOffersH265("a=rtpmap:110 HEVC/90000") {
		t.Error("HEVC in SDP not detected")
	}
	if sdpOffersH265("a=rtpmap:102 H264/90000") {
		t.Error("H264-only SDP must not be reported as offering H265")
	}
}

func TestAgentConfigKey(t *testing.T) {
	base := sagent.AgentConfig{
		DeviceType:   "android",
		DeviceID:     "SERIAL",
		DriverConfig: map[string]string{"video_codec": "h264", "max_size": "0"},
	}
	other := sagent.AgentConfig{
		DeviceType:   "android",
		DeviceID:     "SERIAL",
		DriverConfig: map[string]string{"max_size": "0", "video_codec": "h264"},
	}
	if agentConfigKey(base) != agentConfigKey(other) {
		t.Fatal("agentConfigKey must be independent of map iteration order")
	}

	// SDP is per-connection and must not force a pipeline rebuild.
	withSDP := base
	withSDP.SDP = "v=0\r\n"
	if agentConfigKey(base) != agentConfigKey(withSDP) {
		t.Fatal("agentConfigKey must ignore SDP")
	}

	changedCodec := base
	changedCodec.DriverConfig = map[string]string{"video_codec": "h265", "max_size": "0"}
	if agentConfigKey(base) == agentConfigKey(changedCodec) {
		t.Fatal("a codec change must change the config key (pipeline rebuild)")
	}

	changedSync := base
	changedSync.AVSync = true
	if agentConfigKey(base) == agentConfigKey(changedSync) {
		t.Fatal("an AVSync change must change the config key")
	}
}

func TestDeviceStreamState(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name        string
		agent       AgentStatsView
		subscribers int
		want        string
	}{
		{"dead agent", AgentStatsView{Alive: false}, 1, "DEAD"},
		{"idle without viewers", AgentStatsView{Alive: true}, 0, "OK"},
		{"fresh agent grace period", AgentStatsView{Alive: true, StartedAt: now, VideoFrames: 0}, 1, "OK"},
		{"stuck after grace period", AgentStatsView{Alive: true, StartedAt: now.Add(-2 * videoStallThreshold), VideoFrames: 0}, 1, "STALLED"},
		{"recent frames", AgentStatsView{Alive: true, StartedAt: now.Add(-time.Minute), VideoFrames: 10, VideoAgeMS: 100}, 1, "OK"},
		{"stale frames", AgentStatsView{Alive: true, StartedAt: now.Add(-time.Minute), VideoFrames: 10, VideoAgeMS: videoStallThreshold.Milliseconds() + 1}, 1, "STALLED"},
	}
	for _, tc := range cases {
		if got := deviceStreamState(tc.agent, tc.subscribers); got != tc.want {
			t.Errorf("%s: deviceStreamState = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestGetMimeTypeFromConfig(t *testing.T) {
	cases := []struct {
		codec string
		want  string
	}{
		{"h264", "video/H264"},
		{"h265", "video/H265"},
		{"av1", "video/AV1"},
		{"", "video/H264"},
		{"bogus", "video/H264"},
	}
	for _, tc := range cases {
		cfg := sagent.AgentConfig{DriverConfig: map[string]string{"video_codec": tc.codec}}
		video, audio := getMimeTypeFromConfig(cfg)
		if video != tc.want {
			t.Errorf("codec %q: video mime = %q, want %q", tc.codec, video, tc.want)
		}
		if audio != "audio/opus" {
			t.Errorf("codec %q: audio mime = %q, want audio/opus", tc.codec, audio)
		}
	}
}

func TestModeNameAndAuthMode(t *testing.T) {
	wm := thNewWM(t)
	if got := wm.modeName(); got != "nas" {
		t.Fatalf("modeName() = %q, want nas", got)
	}
	if got := wm.authMode(); got != "none" {
		t.Fatalf("authMode() = %q, want none", got)
	}
	wm.SetPIN("123456")
	if got := wm.authMode(); got != "pin" {
		t.Fatalf("authMode() = %q, want pin", got)
	}
	if !wm.pinMatches("123456") || wm.pinMatches("654321") {
		t.Fatal("pinMatches must compare exactly")
	}
}
