package webservice

import "sync"

// agentInitLocks serialises scrcpy agent creation per device across the two
// transports (WebRTC and WebSocket media).
//
// They used to start independent scrcpy servers. When a browser fell back from
// WebRTC to WebSocket while the WebRTC attempt was still inside the slow
// scrcpy startup (adb push + server boot can take tens of seconds), both
// transports booted a server for the same device at the same time. The two
// reverse tunnels interfered with each other, producing "Connection refused"
// and accept timeouts until both sessions failed.
//
// Entries live for the process lifetime: the number of devices is bounded and
// a mutex per device is negligible.
type agentInitLocks struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func newAgentInitLocks() *agentInitLocks {
	return &agentInitLocks{locks: make(map[string]*sync.Mutex)}
}

// lock blocks until this device's agent slot is free and returns the matching
// unlock function.
func (l *agentInitLocks) lock(deviceIdentifier string) func() {
	l.mu.Lock()
	m := l.locks[deviceIdentifier]
	if m == nil {
		m = &sync.Mutex{}
		l.locks[deviceIdentifier] = m
	}
	l.mu.Unlock()

	m.Lock()
	return m.Unlock
}

// run executes fn while holding the device's agent slot. Agent teardown uses it
// too: stopping a scrcpy server removes reverse tunnels with adb, and that
// cleanup must finish before the other transport boots its replacement.
func (l *agentInitLocks) run(deviceIdentifier string, fn func()) {
	unlock := l.lock(deviceIdentifier)
	defer unlock()
	fn()
}
