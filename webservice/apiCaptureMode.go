package webservice

// Device capability detection for the experimental "root secure capture" mode.
//
// The decisive requirement (verified against AOSP DisplayManagerService) is that
// the scrcpy server can be launched as AID_SYSTEM (uid 1000): only SYSTEM_UID
// may create a SECURE mirror virtual display, which is what makes FLAG_SECURE
// windows visible. Root uid 0 is NOT enough (it lacks the signature permission
// CAPTURE_SECURE_VIDEO_OUTPUT). See doc/root-capture-feasibility.md.

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"webscreen/sdriver/scrcpy"
	"webscreen/utils"
)

// CaptureModeInfo is the capability report returned to the UI.
type CaptureModeInfo struct {
	DeviceID        string    `json:"device_id"`
	RootAvailable   bool      `json:"root_available"`
	SystemUID       bool      `json:"system_uid_available"`
	SecureSupported bool      `json:"secure_capture_supported"`
	Reason          string    `json:"reason,omitempty"`
	SuDetail        string    `json:"su_detail,omitempty"`
	AndroidSDK      int       `json:"android_sdk,omitempty"`
	SELinux         string    `json:"selinux,omitempty"`
	CheckedAt       time.Time `json:"checked_at"`
	Cached          bool      `json:"cached"`
}

const captureProbeTTL = 5 * time.Minute

type captureProbeEntry struct {
	info CaptureModeInfo
	at   time.Time
}

var captureProbeCache = struct {
	mu sync.Mutex
	m  map[string]captureProbeEntry
}{m: make(map[string]captureProbeEntry)}

func toCaptureModeInfo(deviceID string, p scrcpy.CaptureProbe) CaptureModeInfo {
	return CaptureModeInfo{
		DeviceID:        deviceID,
		RootAvailable:   p.RootAvailable,
		SystemUID:       p.SystemUIDAvailable,
		SecureSupported: p.SystemUIDAvailable,
		Reason:          p.SecureCaptureReason,
		SuDetail:        p.SuDetail,
		AndroidSDK:      p.AndroidSDK,
		SELinux:         p.SELinux,
		CheckedAt:       time.Now(),
	}
}

// ProbeCaptureMode runs (or returns a cached) capability probe for a device.
func (wm *WebMaster) ProbeCaptureMode(deviceID string, force bool) CaptureModeInfo {
	key := deviceID
	if utils.IsLocalRootMode() {
		key = "local"
	}
	if !force {
		captureProbeCache.mu.Lock()
		if e, ok := captureProbeCache.m[key]; ok && time.Since(e.at) < captureProbeTTL {
			info := e.info
			info.Cached = true
			captureProbeCache.mu.Unlock()
			return info
		}
		captureProbeCache.mu.Unlock()
	}

	var probe scrcpy.CaptureProbe
	if utils.IsLocalRootMode() {
		probe = scrcpy.ProbeSecureCaptureLocal()
	} else if deviceID != "" {
		client := scrcpy.NewADBClient(deviceID, "", context.Background())
		probe = client.ProbeSecureCapture(10 * time.Second)
		client.Stop()
	} else {
		return CaptureModeInfo{DeviceID: deviceID, Reason: "device_id is required", CheckedAt: time.Now()}
	}

	info := toCaptureModeInfo(deviceID, probe)
	if !info.SecureSupported && info.Reason == "" {
		info.Reason = "cannot run the capture server as system uid 1000"
	}
	captureProbeCache.mu.Lock()
	captureProbeCache.m[key] = captureProbeEntry{info: info, at: time.Now()}
	captureProbeCache.mu.Unlock()
	return info
}

// GET  /api/device/capture-mode?device_id=...     (cached, 5 min)
// POST /api/device/capture-mode {"device_id":"..."} (force re-probe)
func (wm *WebMaster) handleCaptureMode(c *gin.Context) {
	deviceID := c.Query("device_id")
	force := false
	if c.Request.Method == http.MethodPost {
		var body struct {
			DeviceID string `json:"device_id"`
		}
		_ = c.ShouldBindJSON(&body)
		if body.DeviceID != "" {
			deviceID = body.DeviceID
		}
		force = true
	}
	info := wm.ProbeCaptureMode(deviceID, force)
	if info.Reason == "device_id is required" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "device_id is required"})
		return
	}
	c.JSON(http.StatusOK, info)
}
