package webservice

import (
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

type UnlockAttemptRecord struct {
	Attempts  int
	IsLocked  bool
	LockUntil time.Time
}

const (
	unlockMaxAttempts = 5
	unlockLockPeriod  = 10 * time.Minute
	// unlockRecordTTL bounds the failed-attempt map so a stream of unique
	// source addresses cannot grow it without limit (it used to be an
	// unsynchronised map that was never cleaned up).
	unlockRecordTTL = 30 * time.Minute
	maxUnlockSeen   = 4096
)

// User need to enter correct PIN to unlock the web access
func (wm *WebMaster) handleUnlock(c *gin.Context) {
	// With authentication disabled this endpoint is a no-op: it deliberately
	// does not parse the body, so clients built for the authenticated flow do
	// not start failing when the operator turns the PIN off.
	if !wm.authEnabled() {
		c.JSON(http.StatusOK, gin.H{"result": "success", "message": "authentication is disabled"})
		return
	}

	var req struct {
		PIN string `json:"pin"`
	}
	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"result": "error", "message": "Invalid request"})
		return
	}

	sIP := c.ClientIP()
	now := time.Now()

	wm.unlockMu.Lock()
	record, ok := wm.UnlockAttemptRecords[sIP]
	if ok && record.IsLocked && now.After(record.LockUntil) {
		// Lockout expired.
		record = UnlockAttemptRecord{}
		ok = false
	}
	if ok && record.IsLocked {
		wm.unlockMu.Unlock()
		c.JSON(200, gin.H{
			"result":    "failed",
			"message":   "Too many attempts, please try again later",
			"leftTries": 0,
			"lockUntil": record.LockUntil,
		})
		return
	}
	wm.unlockMu.Unlock()

	if !wm.pinMatches(req.PIN) {
		wm.unlockMu.Lock()
		record.Attempts++
		record.IsLocked = record.Attempts >= unlockMaxAttempts
		if record.IsLocked {
			record.LockUntil = now.Add(unlockLockPeriod)
		}
		wm.UnlockAttemptRecords[sIP] = record
		wm.pruneUnlockRecordsLocked(now)
		wm.unlockMu.Unlock()

		left := unlockMaxAttempts - record.Attempts
		if left < 0 {
			left = 0
		}
		wm.health.Audit(sIP, "auth.login", "incorrect PIN", false)
		c.JSON(200, gin.H{"result": "failed", "message": "Incorrect PIN", "leftTries": left})
		return
	}

	token, err := wm.GenerateToken()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Token Generation Failed"})
		return
	}
	c.SetSameSite(http.SameSiteLaxMode)
	// Scope the cookie to the deployment base so it does not leak into the
	// rest of the fnOS web UI when served through the unified gateway.
	c.SetCookie("auth_token", token, 3600*2, wm.baseFor(c), "", false, true)
	wm.unlockMu.Lock()
	delete(wm.UnlockAttemptRecords, sIP)
	wm.unlockMu.Unlock()
	wm.health.Audit(sIP, "auth.login", "PIN accepted", true)
	c.JSON(200, gin.H{"result": "success", "message": "Unlocked", "token": token})
}

// pruneUnlockRecordsLocked drops expired lockout records. Caller holds unlockMu.
func (wm *WebMaster) pruneUnlockRecordsLocked(now time.Time) {
	// Fast path: nothing to do until the map grows beyond a normal number of
	// clients that mistyped a PIN.
	if len(wm.UnlockAttemptRecords) <= maxUnlockSeen {
		return
	}
	for ip, rec := range wm.UnlockAttemptRecords {
		expired := !rec.IsLocked && now.Sub(rec.LockUntil) > unlockRecordTTL
		if rec.IsLocked && now.After(rec.LockUntil.Add(unlockRecordTTL)) {
			expired = true
		}
		if expired {
			delete(wm.UnlockAttemptRecords, ip)
		}
	}
}

// handleLogout clears the session cookie.
func (wm *WebMaster) handleLogout(c *gin.Context) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie("auth_token", "", -1, wm.baseFor(c), "", false, true)
	c.JSON(http.StatusOK, gin.H{"result": "success"})
}

// handleSetPIN enables, changes or disables PIN authentication at runtime and
// persists the choice so it survives a restart.
func (wm *WebMaster) handleSetPIN(c *gin.Context) {
	var req struct {
		Enabled bool   `json:"enabled"`
		PIN     string `json:"pin"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}

	if req.Enabled {
		if !isSixDigits(req.PIN) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "PIN must be exactly 6 digits"})
			return
		}
		if err := SavePIN(req.PIN); err != nil {
			log.Printf("[auth] cannot persist PIN: %v", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "cannot persist PIN: " + err.Error()})
			return
		}
		wm.SetPIN(req.PIN)
		wm.health.Audit(c.ClientIP(), "auth.pin", "PIN set", true)
		c.JSON(http.StatusOK, gin.H{"result": "success", "enabled": true})
		return
	}

	// Disabling authentication is a deliberate, risky action: the caller must
	// say so explicitly with enabled=false (the UI shows a confirmation).
	if err := SavePIN(""); err != nil {
		log.Printf("[auth] cannot clear PIN file: %v", err)
	}
	wm.SetPIN("")
	log.Printf("[auth] authentication disabled via API by %s", c.ClientIP())
	wm.health.Audit(c.ClientIP(), "auth.pin", "authentication disabled", true)
	c.JSON(http.StatusOK, gin.H{
		"result":  "success",
		"enabled": false,
		"warning": "无认证模式已开启：局域网内任何人都可以控制设备，请仅在可信网络中使用。",
	})
}
