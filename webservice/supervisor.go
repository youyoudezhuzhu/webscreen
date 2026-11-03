package webservice

import (
	"fmt"
	"log"
	"sync"
	"time"
)

// Recovery policy. The requirement is explicit: recovery must be graduated,
// must have timeouts/retries/backoff, and must never retry forever (that is
// how a broken device turns into 100% CPU and a log flood).
const (
	supervisorInterval   = 2 * time.Second
	recoverMaxAttempts   = 5               // consecutive rebuild attempts per device
	recoverBackoffStart  = 2 * time.Second // first retry delay
	recoverBackoffMax    = 60 * time.Second
	recoverCooldownAfter = 2 * time.Minute // give up for this long after max attempts
	stallTicksBeforePush = 2               // key-frame nudges before rebuilding
)

// deviceRecovery tracks the recovery state of one device.
type deviceRecovery struct {
	attempts    int
	stallTicks  int
	nextAttempt time.Time
	lastAttempt time.Time
	lastReason  string
	cooldownTil time.Time
}

// agentSupervisor watches every device pipeline and applies graduated
// recovery:
//
//  1. no frames but agent alive  -> request a key frame (cheap)
//  2. still no frames            -> rebuild the scrcpy agent
//  3. rebuild keeps failing      -> back off exponentially, then cool down
//
// The browser sessions are never torn down by the supervisor: a browser
// refresh keeps its negotiated tracks and just gets frames again.
type agentSupervisor struct {
	manager *WebRTCManager
	health  *healthRegistry

	stopCh   chan struct{}
	stopOnce sync.Once

	mu      sync.Mutex
	devices map[string]*deviceRecovery
}

func newAgentSupervisor(manager *WebRTCManager, health *healthRegistry) *agentSupervisor {
	return &agentSupervisor{
		manager: manager,
		health:  health,
		stopCh:  make(chan struct{}),
		devices: make(map[string]*deviceRecovery),
	}
}

func (s *agentSupervisor) start() {
	go s.loop()
}

func (s *agentSupervisor) stop() {
	s.stopOnce.Do(func() { close(s.stopCh) })
}

func (s *agentSupervisor) loop() {
	ticker := time.NewTicker(supervisorInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.tick()
		}
	}
}

func (s *agentSupervisor) tick() {
	devices := s.manager.SnapshotDevices()
	now := time.Now()

	videoFailing := false
	anyAgent := false
	anySubscriber := false
	audioFailing := false

	s.mu.Lock()
	seen := make(map[string]struct{}, len(devices))
	for _, d := range devices {
		seen[d.DeviceIdentifier] = struct{}{}
		rec := s.devices[d.DeviceIdentifier]
		if rec == nil {
			rec = &deviceRecovery{}
			s.devices[d.DeviceIdentifier] = rec
		}
		if d.Agent != nil {
			anyAgent = true
		}
		if d.Subscribers > 0 {
			anySubscriber = true
		}

		switch d.State {
		case "OK", "IDLE":
			// Healthy: forget previous failures so a later incident gets a
			// full retry budget.
			rec.attempts = 0
			rec.stallTicks = 0
			rec.cooldownTil = time.Time{}
		case "DEAD":
			if d.Subscribers == 0 {
				// Nobody watching; the session will be recreated on demand.
				break
			}
			videoFailing = true
			s.recoverLocked(d, rec, now, "agent died")
		case "STALLED":
			if d.Subscribers == 0 {
				break
			}
			videoFailing = true
			rec.stallTicks++
			if rec.stallTicks < stallTicksBeforePush {
				// Step 1: a key-frame request is cheap and often enough.
				if agent := s.manager.broadcasterFor(d.DeviceIdentifier); agent != nil {
					if a := agent.currentAgent(); a != nil {
						a.PLIRequest()
						s.health.RecordError(CompVideo, fmt.Sprintf("device %s: no video frame for %dms, requested key frame", d.DeviceID, d.Agent.VideoAgeMS))
					}
				}
			} else {
				// Step 2: rebuild the pipeline.
				s.recoverLocked(d, rec, now, "video stalled")
			}
		}

		// Audio is an independent channel: a silent device is not a failure,
		// but an agent that died mid-stream is worth reporting.
		if d.Agent != nil && d.Agent.AudioFrames == 0 && d.Subscribers > 0 &&
			time.Since(d.Agent.StartedAt) > 15*time.Second {
			audioFailing = true
		}
	}
	// Forget devices that no longer exist.
	for id := range s.devices {
		if _, ok := seen[id]; !ok {
			delete(s.devices, id)
		}
	}
	s.mu.Unlock()

	// Publish aggregate health.
	switch {
	case !anyAgent:
		s.health.SetComponent(CompScrcpy, CompDisabled, "no active pipeline", nil)
	case videoFailing:
		s.health.SetComponent(CompScrcpy, CompDegraded, "one or more pipelines need recovery", nil)
	default:
		s.health.SetComponent(CompScrcpy, CompOK, "", nil)
	}
	switch {
	case !anySubscriber:
		s.health.SetComponent(CompWebRTC, CompDisabled, "no viewers connected", nil)
		s.health.SetComponent(CompVideo, CompDisabled, "no viewers connected", nil)
	case videoFailing:
		s.health.SetComponent(CompWebRTC, CompDegraded, "video stalled on a watched device", nil)
		s.health.SetComponent(CompVideo, CompDegraded, "no recent video frames", nil)
	default:
		s.health.SetComponent(CompWebRTC, CompOK, "", nil)
		s.health.SetComponent(CompVideo, CompOK, "", nil)
	}
	if audioFailing {
		s.health.SetComponent(CompAudio, CompDegraded, "no audio frames received", nil)
	} else if anyAgent {
		s.health.SetComponent(CompAudio, CompOK, "", nil)
	} else {
		s.health.SetComponent(CompAudio, CompDisabled, "no active pipeline", nil)
	}

	s.health.refreshServerState()
}

// recoverLocked applies backoff + circuit breaking around an agent rebuild.
// Caller holds s.mu.
func (s *agentSupervisor) recoverLocked(d DeviceStreamSnapshot, rec *deviceRecovery, now time.Time, reason string) {
	if now.Before(rec.cooldownTil) {
		return
	}
	if now.Before(rec.nextAttempt) {
		return
	}
	if rec.attempts >= recoverMaxAttempts {
		// Circuit breaker: stop hammering a device that will not recover.
		rec.cooldownTil = now.Add(recoverCooldownAfter)
		rec.attempts = 0
		msg := fmt.Sprintf("device %s: giving up recovery for %s after %d attempts", d.DeviceID, recoverCooldownAfter, recoverMaxAttempts)
		log.Printf("[supervisor] %s", msg)
		s.health.RecordError(CompRecovery, msg)
		s.health.SetComponent(CompScrcpy, CompFailed, "recovery paused (cooldown)", map[string]any{
			"device": d.DeviceID,
			"reason": reason,
		})
		return
	}

	rec.attempts++
	rec.lastAttempt = now
	rec.lastReason = reason
	delay := recoverBackoffStart << (rec.attempts - 1)
	if delay > recoverBackoffMax {
		delay = recoverBackoffMax
	}
	rec.nextAttempt = now.Add(delay)

	log.Printf("[supervisor] recovering device %s (%s), attempt %d/%d, next retry in %s",
		d.DeviceID, reason, rec.attempts, recoverMaxAttempts, delay)
	s.health.noteRecoveryAttempt()
	s.health.SetComponent(CompRecovery, CompDegraded,
		fmt.Sprintf("recovering %s: %s", d.DeviceID, reason),
		map[string]any{"device": d.DeviceID, "attempt": rec.attempts, "reason": reason})

	// Run the rebuild outside the lock: it takes seconds.
	go func(deviceIdentifier, deviceID, reason string) {
		err := s.manager.RebuildAgent(deviceIdentifier, reason)
		if err != nil {
			msg := fmt.Sprintf("device %s: rebuild failed: %v", deviceID, err)
			log.Printf("[supervisor] %s", msg)
			s.health.RecordError(CompRecovery, msg)
			s.health.SetComponent(CompRecovery, CompFailed, msg, map[string]any{"device": deviceID})
			return
		}
		s.health.noteRecoverySuccess()
		s.health.SetComponent(CompRecovery, CompOK, "recovered "+deviceID, nil)
	}(d.DeviceIdentifier, d.DeviceID, reason)
}
