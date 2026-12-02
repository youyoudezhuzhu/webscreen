package webservice

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sagent "webscreen/streamAgent"
)

// Two browsers on the same device (or one browser falling back between
// transports) must never be inside scrcpy startup at the same time.
func TestAgentInitLocksSerialiseSameDevice(t *testing.T) {
	locks := newAgentInitLocks()
	var active, peak atomic.Int32
	var wg sync.WaitGroup

	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock := locks.lock("device-a")
			defer unlock()

			n := active.Add(1)
			for {
				observed := peak.Load()
				if n <= observed || peak.CompareAndSwap(observed, n) {
					break
				}
			}
			time.Sleep(2 * time.Millisecond)
			active.Add(-1)
		}()
	}
	wg.Wait()

	if got := peak.Load(); got != 1 {
		t.Fatalf("same-device init overlapped: peak concurrency = %d, want 1", got)
	}
}

// Teardown removes adb reverse tunnels, so it must not run while the other
// transport is inside scrcpy startup for the same device.
func TestAgentInitLocksSerialiseTeardownWithInit(t *testing.T) {
	locks := newAgentInitLocks()
	unlock := locks.lock("device-a")

	teardownDone := make(chan struct{})
	go func() {
		locks.run("device-a", func() { close(teardownDone) })
	}()

	select {
	case <-teardownDone:
		t.Fatal("teardown ran while startup still held the device slot")
	case <-time.After(50 * time.Millisecond):
	}

	unlock()
	select {
	case <-teardownDone:
	case <-time.After(time.Second):
		t.Fatal("teardown did not run after the startup slot was released")
	}
}

func TestAgentInitLocksDoNotBlockOtherDevices(t *testing.T) {
	locks := newAgentInitLocks()
	unlockA := locks.lock("device-a")
	defer unlockA()

	done := make(chan struct{})
	go func() {
		unlockB := locks.lock("device-b")
		unlockB()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("a different device was blocked by device-a's init lock")
	}
}

// The WebSocket fallback may only stop a WebRTC pipeline nobody is watching.
func TestCloseIdleAgentKeepsLiveWebRTCViewers(t *testing.T) {
	manager := NewWebRTCManager()
	device := "android_test_0_0"
	agent := sagent.New(sagent.AgentConfig{DeviceID: "test"}, nil, nil)
	b := &DeviceBroadcaster{
		Subscribers: map[uint32]*Subscriber{1: {}},
		Agent:       agent,
	}
	manager.broadcasters[device] = b

	manager.CloseIdleAgent(device)
	if b.Agent != agent {
		t.Fatal("CloseIdleAgent stopped an agent that still has a WebRTC viewer")
	}

	delete(b.Subscribers, 1)
	manager.CloseIdleAgent(device)
	if b.Agent != nil {
		t.Fatal("CloseIdleAgent did not release the idle WebRTC agent")
	}
}
