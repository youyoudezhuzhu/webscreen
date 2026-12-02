package webservice

import (
	"fmt"
	"log"
	"time"

	sagent "webscreen/streamAgent"
)

// videoStallThreshold is how long a device may produce no video frame while
// somebody is actually watching before it is reported as STALLED and the
// supervisor tries to recover it.
const videoStallThreshold = 6 * time.Second

// DeviceStreamSnapshot is the diagnostic view of one device's media pipeline.
type DeviceStreamSnapshot struct {
	DeviceIdentifier  string          `json:"device_identifier"`
	DeviceID          string          `json:"device_id"`
	DeviceType        string          `json:"device_type"`
	Subscribers       int             `json:"subscribers"`
	CodecKey          string          `json:"codec_key"`
	RebuildCount      int             `json:"rebuild_count"`
	LastRebuildAt     time.Time       `json:"last_rebuild_at,omitempty"`
	LastRebuildReason string          `json:"last_rebuild_reason,omitempty"`
	Agent             *AgentStatsView `json:"agent,omitempty"`
	State             string          `json:"state"` // IDLE | OK | STALLED | DEAD
}

// AgentStatsView mirrors streamAgent.AgentStats without importing the package
// types into the JSON contract (keeps the wire format stable).
type AgentStatsView struct {
	Alive            bool      `json:"alive"`
	StartedAt        time.Time `json:"started_at"`
	VideoFrames      uint64    `json:"video_frames"`
	VideoBytes       uint64    `json:"video_bytes"`
	LastVideoFrameAt time.Time `json:"last_video_frame_at,omitempty"`
	VideoAgeMS       int64     `json:"video_age_ms"`
	FirstFrameMS     int64     `json:"first_frame_ms"`
	AudioFrames      uint64    `json:"audio_frames"`
	LastAudioFrameAt time.Time `json:"last_audio_frame_at,omitempty"`
	AudioAgeMS       int64     `json:"audio_age_ms"`
	ControlEvents    uint64    `json:"control_events"`
	IDRRequests      uint64    `json:"idr_requests"`
	WriteErrors      uint64    `json:"write_errors"`
	LastError        string    `json:"last_error,omitempty"`
	VideoCodec       string    `json:"video_codec,omitempty"`
	AudioCodec       string    `json:"audio_codec,omitempty"`
}

// SessionSnapshot is the diagnostic view of one browser session.
type SessionSnapshot struct {
	DeviceIdentifier string      `json:"device_identifier"`
	DeviceID         string      `json:"device_id"`
	Receipt          uint32      `json:"receipt"`
	CreatedAt        time.Time   `json:"created_at"`
	AgeMS            int64       `json:"age_ms"`
	ConnectionState  string      `json:"connection_state"`
	ICEState         string      `json:"ice_state"`
	Client           ClientStats `json:"client"`
}

func (sub *Subscriber) connectionState() string {
	if v, ok := sub.connState.Load().(string); ok {
		return v
	}
	return ""
}

func (sub *Subscriber) iceConnectionState() string {
	if v, ok := sub.iceState.Load().(string); ok {
		return v
	}
	return ""
}

// SnapshotDevices returns a copy of every device pipeline for diagnostics.
func (manager *WebRTCManager) SnapshotDevices() []DeviceStreamSnapshot {
	manager.RLock()
	broadcasters := make([]*DeviceBroadcaster, 0, len(manager.broadcasters))
	for _, b := range manager.broadcasters {
		broadcasters = append(broadcasters, b)
	}
	manager.RUnlock()

	out := make([]DeviceStreamSnapshot, 0, len(broadcasters))
	for _, b := range broadcasters {
		b.Lock.RLock()
		snap := DeviceStreamSnapshot{
			DeviceID:          b.DeviceID,
			DeviceType:        b.DeviceType,
			Subscribers:       len(b.Subscribers),
			CodecKey:          b.CodecKey,
			RebuildCount:      b.RebuildCount,
			LastRebuildAt:     b.LastRebuildAt,
			LastRebuildReason: b.LastRebuildReason,
		}
		agent := b.Agent
		b.Lock.RUnlock()

		// DeviceIdentifier is only known by the manager map key; recover it by
		// matching the pointer (cheap: a handful of devices).
		manager.RLock()
		for id, candidate := range manager.broadcasters {
			if candidate == b {
				snap.DeviceIdentifier = id
				break
			}
		}
		manager.RUnlock()

		if agent == nil {
			snap.State = "IDLE"
		} else {
			st := agent.Stats()
			view := AgentStatsView{
				Alive:            st.Alive,
				StartedAt:        st.StartedAt,
				VideoFrames:      st.VideoFrames,
				VideoBytes:       st.VideoBytes,
				LastVideoFrameAt: st.LastVideoFrameAt,
				VideoAgeMS:       st.VideoAgeMS,
				FirstFrameMS:     st.FirstFrameMS,
				AudioFrames:      st.AudioFrames,
				LastAudioFrameAt: st.LastAudioFrameAt,
				AudioAgeMS:       st.AudioAgeMS,
				ControlEvents:    st.ControlEvents,
				IDRRequests:      st.IDRRequests,
				WriteErrors:      st.WriteErrors,
				LastError:        st.LastError,
				VideoCodec:       st.VideoCodec,
				AudioCodec:       st.AudioCodec,
			}
			snap.Agent = &view
			snap.State = deviceStreamState(view, snap.Subscribers)
		}
		out = append(out, snap)
	}
	return out
}

func deviceStreamState(agent AgentStatsView, subscribers int) string {
	if !agent.Alive {
		return "DEAD"
	}
	// No viewer: frames may legitimately pause (scrcpy still encodes, but treat
	// it as OK so an idle dashboard does not show false alarms).
	if subscribers == 0 {
		return "OK"
	}
	if agent.VideoFrames == 0 {
		// Give a freshly started session a grace period before calling it stuck.
		if time.Since(agent.StartedAt) > videoStallThreshold {
			return "STALLED"
		}
		return "OK"
	}
	if agent.VideoAgeMS > videoStallThreshold.Milliseconds() {
		return "STALLED"
	}
	return "OK"
}

// SnapshotSessions returns a copy of every browser session.
func (manager *WebRTCManager) SnapshotSessions() []SessionSnapshot {
	type entry struct {
		deviceID  string
		receipt   uint32
		sub       *Subscriber
		deviceDID string
	}
	manager.RLock()
	entries := make([]entry, 0, 8)
	for deviceIdentifier, b := range manager.broadcasters {
		b.Lock.RLock()
		for receipt, sub := range b.Subscribers {
			entries = append(entries, entry{deviceID: deviceIdentifier, receipt: receipt, sub: sub, deviceDID: b.DeviceID})
		}
		b.Lock.RUnlock()
	}
	manager.RUnlock()

	now := time.Now()
	out := make([]SessionSnapshot, 0, len(entries))
	for _, e := range entries {
		e.sub.statsMu.RLock()
		stats := e.sub.clientStats
		e.sub.statsMu.RUnlock()
		out = append(out, SessionSnapshot{
			DeviceIdentifier: e.deviceID,
			DeviceID:         e.deviceDID,
			Receipt:          e.receipt,
			CreatedAt:        e.sub.CreatedAt,
			AgeMS:            now.Sub(e.sub.CreatedAt).Milliseconds(),
			ConnectionState:  e.sub.connectionState(),
			ICEState:         e.sub.iceConnectionState(),
			Client:           stats,
		})
	}
	return out
}

// SetClientStats merges the browser's own getStats() report into a session.
func (manager *WebRTCManager) SetClientStats(deviceIdentifier string, receiptNo uint32, stats ClientStats) bool {
	b := manager.broadcasterFor(deviceIdentifier)
	if b == nil {
		return false
	}
	b.Lock.RLock()
	sub := b.Subscribers[receiptNo]
	b.Lock.RUnlock()
	if sub == nil {
		return false
	}
	stats.UpdatedAt = time.Now()
	sub.statsMu.Lock()
	sub.clientStats = stats
	sub.statsMu.Unlock()
	return true
}

// RequestKeyFrame asks the current agent of a device to emit a key frame.
func (manager *WebRTCManager) RequestKeyFrame(deviceIdentifier string) bool {
	b := manager.broadcasterFor(deviceIdentifier)
	if b == nil {
		return false
	}
	agent := b.currentAgent()
	if agent == nil {
		return false
	}
	agent.PLIRequest()
	return true
}

// HasAgent reports whether a device currently has a pipeline.
func (manager *WebRTCManager) HasAgent(deviceIdentifier string) bool {
	return manager.broadcasterFor(deviceIdentifier) != nil
}

// RebuildAgent tears down a broken pipeline and starts a new one with the last
// known configuration and negotiated codec. It is the "rebuild scrcpy Agent"
// recovery step from the requirement; it deliberately does NOT touch the
// browser sessions, so a refreshed browser keeps its negotiated tracks.
func (manager *WebRTCManager) RebuildAgent(deviceIdentifier, reason string) error {
	b := manager.broadcasterFor(deviceIdentifier)
	if b == nil {
		return fmt.Errorf("no broadcaster for device %s", deviceIdentifier)
	}

	// A rebuild boots a scrcpy server, so it must respect the same per-device
	// slot as first-time startup and the WebSocket fallback.
	unlockInit := manager.agentInit.lock(deviceIdentifier)
	defer unlockInit()

	b.CreateMu.Lock()
	defer b.CreateMu.Unlock()

	b.Lock.RLock()
	cfg := b.AgentConfigValue
	codec := b.LastCodecParams
	hasCodec := b.HasCodecParams
	cfgKey := b.AgentConfigKey
	old := b.Agent
	b.Lock.RUnlock()

	if !hasCodec {
		return fmt.Errorf("device %s has no negotiated codec yet", deviceIdentifier)
	}

	b.Lock.Lock()
	if b.Agent == old {
		b.Agent = nil
	}
	b.RebuildCount++
	b.LastRebuildAt = time.Now()
	b.LastRebuildReason = reason
	b.Lock.Unlock()

	if old != nil {
		old.Close()
	}

	agent := sagent.New(cfg, b.VideoTrack, b.AudioTrack)
	if err := agent.InitDriver(codec); err != nil {
		agent.Close()
		return fmt.Errorf("rebuild agent for %s: %w", deviceIdentifier, err)
	}

	// Install only if the session still exists: the last viewer may have left
	// while scrcpy was booting, and RemoveSubscriber would already have looked
	// at (and missed) this agent.
	manager.RLock()
	if manager.broadcasters[deviceIdentifier] != b {
		manager.RUnlock()
		agent.Close()
		return fmt.Errorf("session closed during agent rebuild")
	}
	b.Lock.Lock()
	if b.Agent != nil {
		// Somebody else rebuilt it while we were working.
		b.Lock.Unlock()
		manager.RUnlock()
		agent.Close()
		return nil
	}
	b.Agent = agent
	b.AgentConfigKey = cfgKey
	b.Lock.Unlock()
	manager.RUnlock()

	manager.startAgentPipeline(b, agent)
	log.Printf("[webrtc] rebuilt agent for device %s (%s)", deviceIdentifier, reason)
	return nil
}

// CloseAll stops every agent and peer connection. It is used on graceful
// shutdown so the fnOS "status" check and the next start find a clean state.
func (manager *WebRTCManager) CloseAll() {
	manager.Lock()
	broadcasters := manager.broadcasters
	manager.broadcasters = make(map[string]*DeviceBroadcaster)
	manager.currentReceiptNumber = make(map[string]uint32)
	manager.Unlock()

	for deviceIdentifier, b := range broadcasters {
		b.Lock.Lock()
		agent := b.Agent
		b.Agent = nil
		subs := make([]*Subscriber, 0, len(b.Subscribers))
		for _, sub := range b.Subscribers {
			subs = append(subs, sub)
		}
		b.Subscribers = make(map[uint32]*Subscriber)
		b.Lock.Unlock()

		if agent != nil {
			agent.Close()
		}
		for _, sub := range subs {
			if sub.PeerConnection != nil {
				_ = sub.PeerConnection.Close()
			}
		}
		log.Printf("[webrtc] closed session for device %s", deviceIdentifier)
	}
}
