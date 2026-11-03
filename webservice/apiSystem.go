package webservice

import (
	"net/http"
	"os"
	"runtime/debug"
	"time"

	"github.com/gin-gonic/gin"

	"webscreen/utils"
	"webscreen/webservice/android"
)

// DeviceSummary is the device counters block of /api/status.
type DeviceSummary struct {
	Total     int `json:"total"`
	Online    int `json:"online"`
	Streaming int `json:"streaming"`
	USB       int `json:"usb"`
	WiFi      int `json:"wifi"`
	Local     int `json:"local"`
}

// SessionSummary is the viewer counters block of /api/status.
type SessionSummary struct {
	Active       int `json:"active"`
	Devices      int `json:"devices"`
	MaxPerDevice int `json:"max_per_device"`
}

// PipelineSummary is the scrcpy/encoder block of /api/status.
type PipelineSummary struct {
	Agents     int            `json:"agents"`
	Alive      int            `json:"alive"`
	Degraded   int            `json:"degraded"`
	VideoCodec map[string]int `json:"video_codec"`
	AudioCodec map[string]int `json:"audio_codec"`
}

// RecoverySummary reports how often the supervisor had to intervene.
type RecoverySummary struct {
	Attempts uint64    `json:"attempts"`
	Success  uint64    `json:"success"`
	LastAt   time.Time `json:"last_at,omitempty"`
}

// StatusReport is the contract for GET /api/status. The UI renders exactly
// this: it must never infer service state from a PID.
type StatusReport struct {
	State         string          `json:"state"`
	StateSince    time.Time       `json:"state_since"`
	StateMessage  string          `json:"state_message,omitempty"`
	Version       string          `json:"version"`
	Mode          string          `json:"mode"` // nas | local-root
	AuthEnabled   bool            `json:"auth_enabled"`
	StartedAt     time.Time       `json:"started_at"`
	Now           time.Time       `json:"now"`
	UptimeSeconds float64         `json:"uptime_seconds"`
	Host          string          `json:"host"`
	Port          string          `json:"port"`
	Devices       DeviceSummary   `json:"devices"`
	Sessions      SessionSummary  `json:"sessions"`
	Pipeline      PipelineSummary `json:"pipeline"`
	Recovery      RecoverySummary `json:"recovery"`
	Components    []ComponentView `json:"components"`
	LastError     *HealthError    `json:"last_error,omitempty"`
	Warnings      []string        `json:"warnings,omitempty"`
}

// BuildInfo is the build block of /api/diagnostics.
type BuildInfo struct {
	Version   string `json:"version"`
	GoVersion string `json:"go_version"`
	Platform  string `json:"platform"`
	Commit    string `json:"commit,omitempty"`
	BuildTime string `json:"build_time,omitempty"`
	Scrcpy    string `json:"scrcpy_version"`
}

// ConfigView is the redacted configuration block of /api/diagnostics. Secrets
// (PIN, JWT key) are never included.
type ConfigView struct {
	Mode              string   `json:"mode"`
	Host              string   `json:"host"`
	Port              string   `json:"port"`
	DataDir           string   `json:"data_dir"`
	Home              string   `json:"home"`
	HideLocalDesktop  bool     `json:"hide_local_desktop"`
	UDPPortRange      string   `json:"udp_port_range"`
	StunServers       []string `json:"stun_servers"`
	MaxClientsPerDev  int      `json:"max_clients_per_device"`
	VideoStallThreshM int64    `json:"video_stall_threshold_ms"`
}

// DeviceDiagnostic merges the ADB registry entry with its pipeline state.
type DeviceDiagnostic struct {
	Serial      string                `json:"serial"`
	Name        string                `json:"name"`
	AutoName    string                `json:"auto_name,omitempty"`
	Status      string                `json:"status"`
	RawState    string                `json:"raw_state,omitempty"`
	Transport   string                `json:"transport,omitempty"`
	Address     string                `json:"address,omitempty"`
	WiFiAddr    string                `json:"wifi_addr,omitempty"`
	Streaming   bool                  `json:"streaming"`
	LastSeen    string                `json:"last_seen,omitempty"`
	Pipeline    *DeviceStreamSnapshot `json:"pipeline,omitempty"`
	CaptureMode *CaptureModeInfo      `json:"capture_mode,omitempty"`
}

// DiagnosticsReport is the contract for GET /api/diagnostics: everything an
// operator needs to tell a network problem from a device, encoder or control
// channel problem.
type DiagnosticsReport struct {
	Status      StatusReport           `json:"status"`
	Build       BuildInfo              `json:"build"`
	Runtime     runtimeStats           `json:"runtime"`
	Config      ConfigView             `json:"config"`
	Devices     []DeviceDiagnostic     `json:"devices"`
	Pipelines   []DeviceStreamSnapshot `json:"pipelines"`
	Sessions    []SessionSnapshot      `json:"sessions"`
	Errors      []HealthError          `json:"errors"`
	Transitions []StateTransition      `json:"transitions"`
	ADBEvents   []android.Event        `json:"adb_events,omitempty"`
	AuditLog    []AuditEntry           `json:"audit_log,omitempty"`
}

func (wm *WebMaster) isLocalRoot() bool { return utils.IsLocalRootMode() }

func (wm *WebMaster) modeName() string {
	if wm.isLocalRoot() {
		return "local-root"
	}
	return "nas"
}

func (wm *WebMaster) authEnabled() bool {
	wm.authMu.RLock()
	defer wm.authMu.RUnlock()
	return wm.pin != ""
}

// deviceSummary aggregates the device registry.
func (wm *WebMaster) deviceSummary(pipelines []DeviceStreamSnapshot) DeviceSummary {
	var s DeviceSummary
	if wm.isLocalRoot() {
		// On-device mode always has exactly the local device available.
		s.Total = 1
		s.Local = 1
		s.Online = 1
		if len(pipelines) > 0 {
			s.Streaming = len(pipelines)
		}
		return s
	}
	for _, d := range android.GetManager().Snapshot() {
		s.Total++
		if d.Status == android.StatusOnline {
			s.Online++
		}
		if d.Streaming {
			s.Streaming++
		}
		if d.Transport == android.TransportUSB {
			s.USB++
		} else if d.Transport == android.TransportWiFi {
			s.WiFi++
		}
	}
	return s
}

func (wm *WebMaster) buildStatus() StatusReport {
	now := time.Now()
	pipelines := wm.WebRTCManager.SnapshotDevices()
	sessions := wm.WebRTCManager.SnapshotSessions()

	report := StatusReport{
		State:         string(wm.health.State()),
		StateSince:    wm.health.StateSince(),
		Version:       AppVersion,
		Mode:          wm.modeName(),
		AuthEnabled:   wm.authEnabled(),
		StartedAt:     wm.health.StartedAt(),
		Now:           now,
		UptimeSeconds: now.Sub(wm.health.StartedAt()).Seconds(),
		Host:          wm.host,
		Port:          wm.port,
		Devices:       wm.deviceSummary(pipelines),
		Sessions: SessionSummary{
			Active:       len(sessions),
			Devices:      len(pipelines),
			MaxPerDevice: MAX_CLIENTS_PER_DEVICE,
		},
		Components: wm.health.components(),
		LastError:  wm.health.LastError(),
	}
	wm.health.mu.RLock()
	report.StateMessage = wm.health.stateMsg
	report.Recovery = RecoverySummary{
		Attempts: wm.health.recoveryAttempts,
		Success:  wm.health.recoverySuccess,
		LastAt:   wm.health.lastRecoveryAt,
	}
	wm.health.mu.RUnlock()

	// Pipeline counters.
	pipe := PipelineSummary{
		VideoCodec: map[string]int{},
		AudioCodec: map[string]int{},
	}
	for _, p := range pipelines {
		if p.Agent == nil {
			continue
		}
		pipe.Agents++
		if p.Agent.Alive {
			pipe.Alive++
		}
		if p.State == "STALLED" || p.State == "DEAD" {
			pipe.Degraded++
		}
		if p.Agent.VideoCodec != "" {
			pipe.VideoCodec[p.Agent.VideoCodec]++
		}
		if p.Agent.AudioCodec != "" {
			pipe.AudioCodec[p.Agent.AudioCodec]++
		}
	}
	report.Pipeline = pipe

	// Actionable warnings for the operator / UI banner.
	if !wm.authEnabled() {
		report.Warnings = append(report.Warnings,
			"当前为无认证模式：局域网内任何能访问此端口的人都可以查看并控制设备。请在「设置 → 安全」中启用 PIN。")
	}
	if !wm.isLocalRoot() && wm.health.ComponentStateOf(CompADB) == CompFailed {
		report.Warnings = append(report.Warnings, "adb 不可用：无法通过 USB / Wi-Fi 发现设备。")
	}
	for _, w := range wm.extraWarnings {
		report.Warnings = append(report.Warnings, w)
	}
	return report
}

func (wm *WebMaster) buildDiagnostics() DiagnosticsReport {
	status := wm.buildStatus()

	build := BuildInfo{
		Version:   AppVersion,
		GoVersion: runtimeVersion(),
		Platform:  platformString(),
		Scrcpy:    wm.scrcpyVersion(),
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				build.Commit = s.Value
			case "vcs.time":
				build.BuildTime = s.Value
			}
		}
	}

	cfg := ConfigView{
		Mode:              wm.modeName(),
		Host:              wm.host,
		Port:              wm.port,
		DataDir:           os.Getenv("webscreen_datadir"),
		Home:              os.Getenv("HOME"),
		HideLocalDesktop:  utils.HideLocalDesktop(),
		UDPPortRange:      udpPortRangeString(),
		StunServers:       wm.iceServers(),
		MaxClientsPerDev:  MAX_CLIENTS_PER_DEVICE,
		VideoStallThreshM: videoStallThreshold.Milliseconds(),
	}

	pipelines := wm.WebRTCManager.SnapshotDevices()
	pipeByDevice := make(map[string]*DeviceStreamSnapshot, len(pipelines))
	for i := range pipelines {
		pipeByDevice[pipelines[i].DeviceIdentifier] = &pipelines[i]
	}

	var devices []DeviceDiagnostic
	if wm.isLocalRoot() {
		d := DeviceDiagnostic{
			Serial:    "local",
			Name:      "本机 (Root)",
			Status:    android.StatusOnline,
			Transport: "LOCAL",
			Address:   "127.0.0.1",
		}
		for i := range pipelines {
			if pipelines[i].DeviceType == "android" {
				d.Streaming = true
				d.Pipeline = &pipelines[i]
				break
			}
		}
		devices = append(devices, d)
	} else {
		for _, md := range android.GetManager().Snapshot() {
			d := DeviceDiagnostic{
				Serial:    md.Serial,
				Name:      md.DisplayName(),
				AutoName:  md.AutoName,
				Status:    md.Status,
				RawState:  md.RawState,
				Transport: md.Transport,
				Address:   md.Address,
				WiFiAddr:  md.WiFiAddr,
				Streaming: md.Streaming,
				LastSeen:  md.LastSeen,
			}
			// Match by device id: the pipeline identifier contains the device
			// id as its second field, so a prefix/suffix match is stable.
			for id, p := range pipeByDevice {
				if p.DeviceID == md.Serial || containsDeviceID(id, md.Serial) {
					d.Pipeline = p
					d.Streaming = true
					break
				}
			}
			devices = append(devices, d)
		}
	}
	// Attach the (cached) root/secure-capture capability so the diagnostics page
	// can explain why the privileged mode is or is not available.
	for i := range devices {
		info := wm.ProbeCaptureMode(devices[i].Serial, false)
		devices[i].CaptureMode = &info
	}

	rep := DiagnosticsReport{
		Status:    status,
		Build:     build,
		Runtime:   collectRuntimeStats(),
		Config:    cfg,
		Devices:   devices,
		Pipelines: pipelines,
		Sessions:  wm.WebRTCManager.SnapshotSessions(),
		Errors:    wm.health.RecentErrors(50),
		ADBEvents: wm.adbEvents(50),
		AuditLog:  wm.health.RecentAudit(80),
	}
	wm.health.mu.RLock()
	rep.Transitions = append(rep.Transitions, wm.health.transitions...)
	wm.health.mu.RUnlock()
	return rep
}

func (wm *WebMaster) adbEvents(limit int) []android.Event {
	if wm.isLocalRoot() {
		return nil
	}
	return android.GetManager().Events(limit)
}

// ------------------------------------------------------------------ handlers

// GET /healthz — public, minimal, safe to expose on the LAN.
//
// 200 when the process is able to serve, 503 when it is starting up, stopped or
// in a hard error. The fnOS start script and the Android app poll this instead
// of checking a PID.
func (wm *WebMaster) handleHealthz(c *gin.Context) {
	view := wm.health.healthView(os.Getenv("HOME"), os.Getenv("webscreen_datadir"), wm.modeName())
	code := http.StatusOK
	if !wm.health.healthy() {
		code = http.StatusServiceUnavailable
	}
	c.JSON(code, gin.H{
		"status":         view.Status,
		"state":          view.State,
		"version":        view.Version,
		"uptime_seconds": view.UptimeSeconds,
		"time":           view.Time,
		"mode":           view.Mode,
		"home":           view.Home,
		"data_dir":       view.DataDir,
	})
}

// GET /api/status
func (wm *WebMaster) handleStatus(c *gin.Context) {
	c.JSON(http.StatusOK, wm.buildStatus())
}

// GET /api/diagnostics
func (wm *WebMaster) handleDiagnostics(c *gin.Context) {
	c.JSON(http.StatusOK, wm.buildDiagnostics())
}

// POST /api/session/stats — the browser reports its RTCPeerConnection.getStats()
// summary so the diagnostics page can show RTT/loss/fps/bitrate.
func (wm *WebMaster) handleSessionStats(c *gin.Context) {
	var req struct {
		DeviceIdentifier string      `json:"device_identifier"`
		Receipt          uint32      `json:"receipt"`
		Stats            ClientStats `json:"stats"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	if req.DeviceIdentifier == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "device_identifier is required"})
		return
	}
	if !wm.WebRTCManager.SetClientStats(req.DeviceIdentifier, req.Receipt, req.Stats) {
		c.JSON(http.StatusNotFound, gin.H{"error": "session not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// POST /api/session/keyframe — force a key frame (used by the UI "重新加载画面").
func (wm *WebMaster) handleRequestKeyFrame(c *gin.Context) {
	var req struct {
		DeviceIdentifier string `json:"device_identifier"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	ok := wm.WebRTCManager.RequestKeyFrame(req.DeviceIdentifier)
	c.JSON(http.StatusOK, gin.H{"ok": ok})
}

// GET /api/auth/info — lets the UI know whether a PIN is configured.
func (wm *WebMaster) handleAuthInfo(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"enabled": wm.authEnabled(),
		"mode":    wm.authMode(),
	})
}

// runtimeVersion / platformString are tiny wrappers so apiSystem.go does not
// need to import runtime in several places.
func runtimeVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.GoVersion != "" {
		return bi.GoVersion
	}
	return "unknown"
}
