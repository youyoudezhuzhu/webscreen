package webservice

import (
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
)

// Control ownership ("谁可以操作这台设备") is enforced on the server, never only
// in the UI: the browser is not a trust boundary. This mirrors the ownership
// model of DeviceFarmer/stf (owner + reservation + explicit release) in a much
// smaller form: one lease per device + an explicit release/heartbeat.

// ControlMode is the ownership policy of a device session.
type ControlMode string

const (
	// ControlModeMulti is the historical behaviour: every viewer may operate
	// the device. It stays the default so existing deployments do not change
	// behaviour silently.
	ControlModeMulti ControlMode = "multi"
	// ControlModeSingle allows exactly one operator; others are read-only.
	ControlModeSingle ControlMode = "single"
	// ControlModeReadOnly allows nobody to operate the device.
	ControlModeReadOnly ControlMode = "readonly"
)

const (
	// controlLeaseTTL bounds a control lease; the owner must renew it.
	controlLeaseTTL = 45 * time.Second
	// controlLeaseRenew is the recommended heartbeat interval.
	controlLeaseRenew = 15 * time.Second
)

// ControlState is the ownership state of one device.
type ControlState struct {
	Mode              ControlMode `json:"mode"`
	HasController     bool        `json:"has_controller"`
	ControllerReceipt uint32      `json:"controller_receipt"`
	Since             time.Time   `json:"since,omitempty"`
	ExpiresAt         time.Time   `json:"expires_at,omitempty"`
	LeaseTTLSeconds   int         `json:"lease_ttl_seconds"`
}

// ControlView is the API representation returned to a specific subscriber.
type ControlView struct {
	ControlState

	// YourReceipt is the receipt of the requesting session (0 when unknown).
	YourReceipt uint32 `json:"your_receipt"`
	// IsController reports whether the requesting session owns control.
	IsController bool `json:"is_controller"`
	// CanControl reports whether input from the requesting session is accepted.
	CanControl bool `json:"can_control"`
	// Reason explains why control is denied.
	Reason string `json:"reason,omitempty"`
	// RenewSeconds is how often the owner should renew the lease.
	RenewSeconds int `json:"renew_seconds"`
}

// controlStateLocked returns the current ownership state. Caller holds b.Lock.
func (b *DeviceBroadcaster) controlStateLocked() ControlState {
	st := b.Control
	if st.Mode == "" {
		st.Mode = ControlModeMulti
	}
	// An expired lease is no lease: the previous owner stopped renewing
	// (closed tab, crashed browser), so anyone may take over.
	if st.HasController && !st.ExpiresAt.IsZero() && time.Now().After(st.ExpiresAt) {
		st.HasController = false
		st.ControllerReceipt = 0
	}
	st.LeaseTTLSeconds = int(controlLeaseTTL.Seconds())
	return st
}

// AllowControl decides whether input from a session may be applied.
//
// In single mode the first session that sends input automatically acquires the
// lease, so the user does not have to press "take control" before the first
// touch; afterwards only the owner is accepted.
func (manager *WebRTCManager) AllowControl(deviceIdentifier string, receipt uint32) (bool, string) {
	b := manager.broadcasterFor(deviceIdentifier)
	if b == nil {
		return false, "no active session"
	}

	b.Lock.Lock()
	defer b.Lock.Unlock()

	st := b.controlStateLocked()
	switch st.Mode {
	case ControlModeReadOnly:
		return false, "read-only mode: input is disabled for this device"
	case ControlModeSingle:
		if st.HasController {
			if st.ControllerReceipt != receipt {
				return false, "another client is controlling this device"
			}
			b.Control.ExpiresAt = time.Now().Add(controlLeaseTTL)
			return true, ""
		}
		// Auto-acquire on first input.
		b.Control.Mode = ControlModeSingle
		b.Control.HasController = true
		b.Control.ControllerReceipt = receipt
		b.Control.Since = time.Now()
		b.Control.ExpiresAt = time.Now().Add(controlLeaseTTL)
		log.Printf("[control] receipt %d acquired control of %s (single mode)", receipt, deviceIdentifier)
		return true, ""
	default:
		return true, ""
	}
}

// ControlState returns the ownership state of a device.
func (manager *WebRTCManager) ControlState(deviceIdentifier string, receipt uint32) (ControlView, bool) {
	b := manager.broadcasterFor(deviceIdentifier)
	if b == nil {
		return ControlView{}, false
	}
	b.Lock.RLock()
	defer b.Lock.RUnlock()
	st := b.controlStateLocked()
	view := ControlView{
		ControlState: st,
		YourReceipt:  receipt,
		RenewSeconds: int(controlLeaseRenew.Seconds()),
	}
	switch st.Mode {
	case ControlModeReadOnly:
		view.CanControl = false
		view.Reason = "read-only mode: input is disabled for this device"
	case ControlModeSingle:
		view.IsController = st.HasController && st.ControllerReceipt == receipt
		view.CanControl = view.IsController
		if !view.CanControl {
			if st.HasController {
				view.Reason = "another client is controlling this device"
			} else {
				view.Reason = "no controller yet; first input takes control"
			}
		}
	default:
		view.CanControl = true
	}
	return view, true
}

// SetControlMode changes the ownership policy of a device.
func (manager *WebRTCManager) SetControlMode(deviceIdentifier string, mode ControlMode) (ControlView, error) {
	switch mode {
	case ControlModeMulti, ControlModeSingle, ControlModeReadOnly:
	default:
		return ControlView{}, fmt.Errorf("invalid control mode %q (expected multi|single|readonly)", mode)
	}
	b := manager.broadcasterFor(deviceIdentifier)
	if b == nil {
		return ControlView{}, fmt.Errorf("no active session for device")
	}
	b.Lock.Lock()
	b.Control.Mode = mode
	if mode != ControlModeSingle {
		// Leaving single mode releases the lease.
		b.Control.HasController = false
		b.Control.ControllerReceipt = 0
		b.Control.ExpiresAt = time.Time{}
	}
	st := b.controlStateLocked()
	b.Lock.Unlock()
	log.Printf("[control] device %s ownership mode set to %s", deviceIdentifier, mode)
	return ControlView{ControlState: st, CanControl: mode == ControlModeMulti, RenewSeconds: int(controlLeaseRenew.Seconds())}, nil
}

// TakeControl acquires (or, with force, steals) the control lease.
func (manager *WebRTCManager) TakeControl(deviceIdentifier string, receipt uint32, force bool) (ControlView, error) {
	b := manager.broadcasterFor(deviceIdentifier)
	if b == nil {
		return ControlView{}, fmt.Errorf("no active session for device")
	}
	b.Lock.Lock()
	defer b.Lock.Unlock()

	// A session must exist: taking control on behalf of an unknown receipt
	// would hand the device to nobody.
	if _, ok := b.Subscribers[receipt]; !ok {
		return ControlView{}, fmt.Errorf("session not found")
	}
	st := b.controlStateLocked()
	if st.Mode == ControlModeReadOnly {
		return ControlView{}, fmt.Errorf("device is in read-only mode")
	}
	if st.Mode == ControlModeMulti {
		// Everything is already allowed; switch to single so "take control"
		// actually means something.
		b.Control.Mode = ControlModeSingle
	}
	if st.HasController && st.ControllerReceipt != receipt && !force {
		return ControlView{}, fmt.Errorf("another client is controlling this device")
	}
	b.Control.HasController = true
	b.Control.ControllerReceipt = receipt
	b.Control.Since = time.Now()
	b.Control.ExpiresAt = time.Now().Add(controlLeaseTTL)
	st = b.controlStateLocked()
	log.Printf("[control] receipt %d took control of %s (force=%v)", receipt, deviceIdentifier, force)
	return ControlView{ControlState: st, YourReceipt: receipt, IsController: true, CanControl: true, RenewSeconds: int(controlLeaseRenew.Seconds())}, nil
}

// ReleaseControl gives up the control lease.
func (manager *WebRTCManager) ReleaseControl(deviceIdentifier string, receipt uint32) (ControlView, error) {
	b := manager.broadcasterFor(deviceIdentifier)
	if b == nil {
		return ControlView{}, fmt.Errorf("no active session for device")
	}
	b.Lock.Lock()
	defer b.Lock.Unlock()
	if b.Control.HasController && b.Control.ControllerReceipt != receipt {
		return ControlView{}, fmt.Errorf("session does not own control")
	}
	b.Control.HasController = false
	b.Control.ControllerReceipt = 0
	b.Control.ExpiresAt = time.Time{}
	st := b.controlStateLocked()
	return ControlView{ControlState: st, YourReceipt: receipt, CanControl: st.Mode == ControlModeMulti, RenewSeconds: int(controlLeaseRenew.Seconds())}, nil
}

// RenewControl extends the lease; an expired lease is re-acquired by its owner.
func (manager *WebRTCManager) RenewControl(deviceIdentifier string, receipt uint32) (ControlView, error) {
	b := manager.broadcasterFor(deviceIdentifier)
	if b == nil {
		return ControlView{}, fmt.Errorf("no active session for device")
	}
	b.Lock.Lock()
	defer b.Lock.Unlock()
	st := b.controlStateLocked()
	if st.Mode != ControlModeSingle {
		return ControlView{ControlState: st, YourReceipt: receipt, CanControl: st.Mode == ControlModeMulti, RenewSeconds: int(controlLeaseRenew.Seconds())}, nil
	}
	if st.HasController && st.ControllerReceipt != receipt {
		return ControlView{}, fmt.Errorf("session does not own control")
	}
	b.Control.Mode = ControlModeSingle
	b.Control.HasController = true
	b.Control.ControllerReceipt = receipt
	if b.Control.Since.IsZero() {
		b.Control.Since = time.Now()
	}
	b.Control.ExpiresAt = time.Now().Add(controlLeaseTTL)
	st = b.controlStateLocked()
	return ControlView{ControlState: st, YourReceipt: receipt, IsController: true, CanControl: true, RenewSeconds: int(controlLeaseRenew.Seconds())}, nil
}

// releaseControlOfSubscriber drops the lease when its owner disconnects, so the
// next viewer can take over immediately instead of waiting for the TTL.
func (manager *WebRTCManager) releaseControlOfSubscriber(b *DeviceBroadcaster, receipt uint32) {
	b.Lock.Lock()
	defer b.Lock.Unlock()
	if b.Control.HasController && b.Control.ControllerReceipt == receipt {
		b.Control.HasController = false
		b.Control.ControllerReceipt = 0
		b.Control.ExpiresAt = time.Time{}
	}
}

// ---------------------------------------------------------------- HTTP layer

func (wm *WebMaster) deviceIdentifierFromRequest(c *gin.Context) (string, uint32) {
	id := c.Query("device_identifier")
	if id == "" {
		var body struct {
			DeviceIdentifier string `json:"device_identifier"`
			Receipt          uint32 `json:"receipt"`
		}
		if err := c.ShouldBindJSON(&body); err == nil {
			return body.DeviceIdentifier, body.Receipt
		}
		return "", 0
	}
	// The receipt identifies which viewer is asking; without it "is this me the
	// controller?" can never be true.
	receipt := uint32(0)
	if raw := c.Query("receipt"); raw != "" {
		if v, err := strconv.ParseUint(raw, 10, 32); err == nil {
			receipt = uint32(v)
		}
	}
	return id, receipt
}

// GET /api/control/state?device_identifier=...&receipt=N
func (wm *WebMaster) handleControlState(c *gin.Context) {
	id, receipt := wm.deviceIdentifierFromRequest(c)
	if id == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "device_identifier is required"})
		return
	}
	view, ok := wm.WebRTCManager.ControlState(id, receipt)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "no active session for device"})
		return
	}
	c.JSON(http.StatusOK, view)
}

func (wm *WebMaster) bindControlBody(c *gin.Context) (deviceIdentifier string, receipt uint32, mode ControlMode, force bool, ok bool) {
	var body struct {
		DeviceIdentifier string      `json:"device_identifier"`
		Receipt          uint32      `json:"receipt"`
		Mode             ControlMode `json:"mode"`
		Force            bool        `json:"force"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return "", 0, "", false, false
	}
	if body.DeviceIdentifier == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "device_identifier is required"})
		return "", 0, "", false, false
	}
	return body.DeviceIdentifier, body.Receipt, body.Mode, body.Force, true
}

// POST /api/control/mode {"device_identifier":"...","mode":"multi|single|readonly"}
func (wm *WebMaster) handleSetControlMode(c *gin.Context) {
	id, _, mode, _, ok := wm.bindControlBody(c)
	if !ok {
		return
	}
	view, err := wm.WebRTCManager.SetControlMode(id, mode)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	wm.health.Audit(c.ClientIP(), "control.mode", fmt.Sprintf("%s -> %s", id, mode), true)
	c.JSON(http.StatusOK, view)
}

// POST /api/control/take {"device_identifier":"...","receipt":N,"force":false}
func (wm *WebMaster) handleTakeControl(c *gin.Context) {
	id, receipt, _, force, ok := wm.bindControlBody(c)
	if !ok {
		return
	}
	view, err := wm.WebRTCManager.TakeControl(id, receipt, force)
	if err != nil {
		wm.health.Audit(c.ClientIP(), "control.take", fmt.Sprintf("%s: %s", id, err), false)
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}
	wm.health.Audit(c.ClientIP(), "control.take", id, true)
	c.JSON(http.StatusOK, view)
}

// POST /api/control/release {"device_identifier":"...","receipt":N}
func (wm *WebMaster) handleReleaseControl(c *gin.Context) {
	id, receipt, _, _, ok := wm.bindControlBody(c)
	if !ok {
		return
	}
	view, err := wm.WebRTCManager.ReleaseControl(id, receipt)
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}
	wm.health.Audit(c.ClientIP(), "control.release", id, true)
	c.JSON(http.StatusOK, view)
}

// POST /api/control/heartbeat {"device_identifier":"...","receipt":N}
func (wm *WebMaster) handleControlHeartbeat(c *gin.Context) {
	id, receipt, _, _, ok := wm.bindControlBody(c)
	if !ok {
		return
	}
	view, err := wm.WebRTCManager.RenewControl(id, receipt)
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, view)
}
