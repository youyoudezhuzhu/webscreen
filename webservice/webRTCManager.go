package webservice

import (
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	sagent "webscreen/streamAgent"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	pionSDP "github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

const (
	UDP_PORT_START = 51200
	UDP_PORT_END   = 51299
)

const (
	PAYLOAD_TYPE_AV1_PROFILE_MAIN_5_1            = 100 // 2560x1440 @ 60fps
	PAYLOAD_TYPE_H265_PROFILE_MAIN_TIER_MAIN_5_1 = 102 // 2560x1440 @ 60fps 40Mbps Max
	PAYLOAD_TYPE_H265_PROFILE_MAIN_TIER_MAIN_4_1 = 103 // 1920x1080 @ 60fps 20Mbps Max
	PAYLOAD_TYPE_H264_PROFILE_HIGH_5_1           = 104 // 2560x1440 @ 60fps
	PAYLOAD_TYPE_H264_PROFILE_HIGH_5_1_0C        = 105 // 2560x1440 @ 60fps for iphone safari
	PAYLOAD_TYPE_H264_PROFILE_BASELINE_3_1       = 106 // 720p @ 30fps
	PAYLOAD_TYPE_H264_PROFILE_BASELINE_3_1_0C    = 107 // 720p @ 30fps for iphone safari
)

const (
	MAX_CLIENTS_PER_DEVICE = 4
)

// Subscriber is one browser's WebRTC session on a device.
type Subscriber struct {
	PeerConnection       *webrtc.PeerConnection
	dataChannelUnordered *webrtc.DataChannel
	dataChannelOrdered   *webrtc.DataChannel
	// dataChannelReady     bool
	rtpSenderVideo *webrtc.RTPSender
	rtpSenderAudio *webrtc.RTPSender

	// Callback for incoming messages
	onMessageCallback func([]byte) error

	// Bookkeeping for the diagnostics page. The browser's own getStats()
	// numbers are pushed back over /api/session/stats and merged here, so the
	// operator can tell a network problem from a device/encoder problem.
	CreatedAt       time.Time
	connState       atomic.Value // string
	iceState        atomic.Value // string
	statsMu         sync.RWMutex
	clientStats     ClientStats
	closedOne       sync.Once
	keyframeRequest atomic.Uint64
}

// ClientStats is the subset of RTCPeerConnection.getStats() the browser
// reports back to the server.
type ClientStats struct {
	RTTMs             float64   `json:"rtt_ms"`
	JitterMs          float64   `json:"jitter_ms"`
	PacketLossPercent float64   `json:"packet_loss_percent"`
	FPS               float64   `json:"fps"`
	BitrateKbps       float64   `json:"bitrate_kbps"`
	VideoWidth        int       `json:"video_width"`
	VideoHeight       int       `json:"video_height"`
	FramesDecoded     uint64    `json:"frames_decoded"`
	FramesDropped     uint64    `json:"frames_dropped"`
	FreezeCount       uint64    `json:"freeze_count"`
	AudioBitrateKbps  float64   `json:"audio_bitrate_kbps"`
	UpdatedAt         time.Time `json:"updated_at"`
}

type DeviceBroadcaster struct {
	PayloadType    uint8
	VideoTrack     *webrtc.TrackLocalStaticRTP
	AudioTrack     *webrtc.TrackLocalStaticRTP
	Agent          *sagent.Agent
	AgentConfigKey string
	// CodecKey holds the MIME types the cached tracks were created for. The
	// tracks carry their codec, so they must be recreated when the codec
	// changes instead of being reused for an incompatible session.
	CodecKey    string
	Subscribers map[uint32]*Subscriber
	Lock        sync.RWMutex

	// CreateMu serialises agent creation/rebuild for this device without
	// holding the manager-wide lock (building a scrcpy session takes seconds
	// and must not block every other device).
	CreateMu sync.Mutex
	// Last known agent configuration and negotiated codec, kept so a broken
	// pipeline can be rebuilt without a browser round-trip.
	AgentConfigValue sagent.AgentConfig
	LastCodecParams  webrtc.RTPCodecParameters
	HasCodecParams   bool
	DeviceID         string
	DeviceType       string

	// RebuildCount counts automatic pipeline recoveries (shown in diagnostics).
	RebuildCount      int
	LastRebuildAt     time.Time
	LastRebuildReason string

	// Control is the ownership state of this device (single controller /
	// read-only / handover). Guarded by Lock.
	Control ControlState
}

// agentConfigKey builds a comparable key of everything that shapes the driver,
// so that a changed setting rebuilds the pipeline (SDP is per connection and
// therefore ignored).
func agentConfigKey(config sagent.AgentConfig) string {
	keys := make([]string, 0, len(config.DriverConfig))
	for k := range config.DriverConfig {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	sb.WriteString(config.DeviceType)
	sb.WriteString("|")
	sb.WriteString(config.DeviceID)
	sb.WriteString("|")
	for _, k := range keys {
		sb.WriteString(k)
		sb.WriteString("=")
		sb.WriteString(config.DriverConfig[k])
		sb.WriteString(";")
	}
	sb.WriteString(fmt.Sprintf("|av=%v|ts=%v", config.AVSync, config.UseLocalTimestamp))
	return sb.String()
}

type WebRTCManager struct {
	sync.RWMutex
	broadcasters map[string]*DeviceBroadcaster // deviceIdentifier -> Broadcaster

	currentReceiptNumber map[string]uint32

	// agentInit is shared with the WebSocket manager so both transports cannot
	// boot a scrcpy server for the same device at the same time.
	agentInit *agentInitLocks
}

func NewWebRTCManager() *WebRTCManager {
	wm := &WebRTCManager{
		broadcasters:         make(map[string]*DeviceBroadcaster),
		currentReceiptNumber: make(map[string]uint32),
		agentInit:            newAgentInitLocks(),
	}
	// go func() {
	// 	for {
	// 		time.Sleep(30 * time.Second)
	// 		wm.RLock()
	// 		// log.Printf("WebRTCManager status: %d broadcasters\n", len(wm.broadcasters))
	// 		for deviceID, broadcaster := range wm.broadcasters {
	// 			broadcaster.Lock.RLock()
	// 			log.Printf("Device %s has %d subscribers\n", deviceID, len(broadcaster.Subscribers))
	// 			for receiptNo, sub := range broadcaster.Subscribers {
	// 				log.Printf("Device %s, ReceiptNo %d, Subscriber state: %s\n", deviceID, receiptNo, sub.PeerConnection.ConnectionState())
	// 			}
	// 			broadcaster.Lock.RUnlock()
	// 		}
	// 		wm.RUnlock()
	// 	}
	// }()
	return wm
}

func (manager *WebRTCManager) NewSubscriber(deviceIdentifier string, clientSDP string, AgentConfig sagent.AgentConfig) (string, uint32, error) {
	offer := webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  clientSDP,
	}
	// log.Println("Handling SDP Offer", sdp)
	videoMimeType, audioMimeType := getMimeTypeFromConfig(AgentConfig)
	// Create MediaEngine
	mimeTypes := []string{videoMimeType, audioMimeType}
	m := createMediaEngine(mimeTypes)
	if err := m.RegisterHeaderExtension(
		webrtc.RTPHeaderExtensionCapability{URI: pionSDP.TransportCCURI},
		webrtc.RTPCodecTypeVideo,
	); err != nil {
		log.Printf("RegisterHeaderExtension failed: %v", err)
		return "", 0, err
	}
	// if err := m.RegisterHeaderExtension(
	// 	webrtc.RTPHeaderExtensionCapability{URI: "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay"},
	// 	webrtc.RTPCodecTypeVideo,
	// ); err != nil {
	// 	panic(err)
	// }
	i := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(m, i); err != nil {
		log.Printf("RegisterDefaultInterceptors failed: %v", err)
		return "", 0, err
	}
	settingEngine := webrtc.SettingEngine{}
	err := settingEngine.SetEphemeralUDPPortRange(UDP_PORT_START, UDP_PORT_END)
	if err != nil {
		return "", 0, err
	}
	api := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(i), webrtc.WithSettingEngine(settingEngine))
	// Configure ICE servers (STUN) for NAT traversal
	config := webrtc.Configuration{
		ICEServers: []webrtc.ICEServer{
			{URLs: []string{"stun:stun.l.google.com:19302"}},
		},
	}
	// Create PeerConnection
	peerConnection, err := api.NewPeerConnection(config)
	if err != nil {
		log.Println("Create PeerConnection failed:", err)
		return "", 0, err
	}
	// Every early return below must release the PeerConnection: a failed
	// negotiation (unsupported codec, bad SDP) used to leak a UDP port pair and
	// its goroutines for the lifetime of the process.
	negotiated := false
	defer func() {
		if !negotiated {
			_ = peerConnection.Close()
		}
	}()

	// 1. Get or Create Broadcaster (and its tracks)
	//
	// The cached tracks carry the codec they were created for, so a codec change
	// (e.g. H.264 -> H.265) has to recreate them: reusing an H.265 track in an
	// H.264 session makes AddTrack/SetLocalDescription fail with "codec is not
	// supported by remote", and the stream then stays broken until the server is
	// restarted.
	codecKey := videoMimeType + "+" + audioMimeType
	manager.Lock()
	broadcaster, exists := manager.broadcasters[deviceIdentifier]
	if exists && broadcaster.CodecKey != codecKey {
		log.Printf("[webrtc] codec changed for %s: %s -> %s, recreating tracks",
			deviceIdentifier, broadcaster.CodecKey, codecKey)
		exists = false
	}
	if !exists {
		videoTrack, audioTrack := createAVTrack(videoMimeType, audioMimeType, AgentConfig.AVSync)
		if videoTrack == nil && audioTrack == nil {
			manager.Unlock()
			log.Printf("Failed to create both video and audio tracks")
			return "", 0, fmt.Errorf("failed to create media tracks")
		}

		if broadcaster == nil {
			broadcaster = &DeviceBroadcaster{
				Subscribers: make(map[uint32]*Subscriber),
				DeviceID:    AgentConfig.DeviceID,
				DeviceType:  AgentConfig.DeviceType,
			}
			manager.broadcasters[deviceIdentifier] = broadcaster
		}
		broadcaster.DeviceID = AgentConfig.DeviceID
		broadcaster.DeviceType = AgentConfig.DeviceType
		broadcaster.VideoTrack = videoTrack
		broadcaster.AudioTrack = audioTrack
		broadcaster.CodecKey = codecKey
	}
	manager.Unlock()

	// 2. Add SHARED tracks to PeerConnection
	// AddTrack(nil) panics inside Pion; a partial track-creation failure must be
	// a clean error instead of a process-wide crash.
	if broadcaster.VideoTrack == nil || broadcaster.AudioTrack == nil {
		return "", 0, fmt.Errorf("media tracks are not available")
	}
	rtpSenderVideo, err := peerConnection.AddTrack(broadcaster.VideoTrack)
	if err != nil {
		log.Printf("Failed to add video track: %v", err)
		return "", 0, err
	}
	rtpSenderAudio, err := peerConnection.AddTrack(broadcaster.AudioTrack)
	if err != nil {
		log.Printf("Failed to add audio track: %v", err)
		return "", 0, err
	}

	// Set Remote Description (Offer from browser)
	if err := peerConnection.SetRemoteDescription(offer); err != nil {
		log.Println("set Remote Description failed:", err)
		return "", 0, err
	}

	// Create Answer
	answer, err := peerConnection.CreateAnswer(nil)
	if err != nil {
		log.Println("Create Answer failed:", err)
		return "", 0, err
	}

	// 设置 Local Description 并等待 ICE 收集完成
	gatherComplete := webrtc.GatheringCompletePromise(peerConnection)

	if err := peerConnection.SetLocalDescription(answer); err != nil {
		log.Println("Set Local Description failed:", err)
		return "", 0, err
	}

	// 阻塞等待 ICE 收集完成 (通常几百毫秒)
	<-gatherComplete
	finalSDP := peerConnection.LocalDescription().SDP

	manager.Lock()
	broadcaster.Lock.Lock()
	// Enforce the per-device viewer cap explicitly. The old modulo counter
	// silently overwrote subscriber N-4, so with 5 browsers two of them were
	// sharing (and killing) the same session.
	if len(broadcaster.Subscribers) >= MAX_CLIENTS_PER_DEVICE {
		broadcaster.Lock.Unlock()
		manager.Unlock()
		log.Printf("Refusing subscriber for device %s: already %d concurrent viewers", deviceIdentifier, MAX_CLIENTS_PER_DEVICE)
		return "", 0, fmt.Errorf("too many concurrent viewers for this device (max %d)", MAX_CLIENTS_PER_DEVICE)
	}
	receiptNo := manager.currentReceiptNumber[deviceIdentifier]
	for broadcaster.Subscribers[receiptNo] != nil {
		receiptNo++
	}
	manager.currentReceiptNumber[deviceIdentifier] = receiptNo + 1
	sub := &Subscriber{
		PeerConnection: peerConnection,
		rtpSenderVideo: rtpSenderVideo,
		rtpSenderAudio: rtpSenderAudio,
		CreatedAt:      time.Now(),
	}
	sub.connState.Store(webrtc.PeerConnectionStateNew.String())
	sub.iceState.Store(webrtc.ICEConnectionStateNew.String())
	broadcaster.Subscribers[receiptNo] = sub
	broadcaster.Lock.Unlock()
	manager.Unlock()

	sub.setDataChannel()

	negotiated = true
	return finalSDP, receiptNo, nil
}

func (manager *WebRTCManager) Start(deviceIdentifier string, receiptNo uint32, agentConfig sagent.AgentConfig) error {
	err := manager.ensureAgent(deviceIdentifier, receiptNo, agentConfig)
	if err != nil {
		log.Printf("Failed to ensure agent for device %s: %v", deviceIdentifier, err)
		return fmt.Errorf("failed to ensure agent: %v", err)
	}
	broadcaster := manager.broadcasterFor(deviceIdentifier)
	if broadcaster == nil {
		return fmt.Errorf("broadcaster not found")
	}

	broadcaster.Lock.RLock()
	sub := broadcaster.Subscribers[receiptNo]
	agent := broadcaster.Agent
	broadcaster.Lock.RUnlock()

	if sub == nil {
		return fmt.Errorf("subscriber not found")
	}
	if agent == nil {
		return fmt.Errorf("agent not available")
	}

	// PLI handling. The listener resolves the *current* agent on every request
	// so a rebuilt pipeline still receives key-frame requests.
	go ListenRTPVideo(sub.rtpSenderVideo, broadcaster)
	go ListenRTPAudio(sub.rtpSenderAudio)

	manager.setCleanup(sub, deviceIdentifier, receiptNo)

	// Data Channel.
	// Bind to the broadcaster rather than to this agent instance: after a
	// pipeline rebuild the old agent is closed, and a callback captured on it
	// would silently drop every touch/key event for the rest of the session.
	sub.setDataChannelCallback(func(raw []byte) error {
		// Ownership is enforced here, on the server: hiding buttons in the UI
		// is not a security boundary.
		if allowed, reason := manager.AllowControl(deviceIdentifier, receiptNo); !allowed {
			return fmt.Errorf("input rejected: %s", reason)
		}
		current := broadcaster.currentAgent()
		if current == nil {
			return fmt.Errorf("no active agent for device %s", deviceIdentifier)
		}
		return current.HandleEvent(raw)
	})

	// No need to startPushAVSample / startPushEvent loops anymore
	// The tracks are shared and filled by the Agent loop started in ensureAgent

	return nil
}

// broadcasterFor returns the broadcaster of a device, or nil.
func (manager *WebRTCManager) broadcasterFor(deviceIdentifier string) *DeviceBroadcaster {
	manager.RLock()
	defer manager.RUnlock()
	return manager.broadcasters[deviceIdentifier]
}

// currentAgent returns the agent of a broadcaster (may be nil).
func (b *DeviceBroadcaster) currentAgent() *sagent.Agent {
	b.Lock.RLock()
	defer b.Lock.RUnlock()
	return b.Agent
}

// startAgentPipeline launches the media goroutines for an agent and forwards
// its feedback events (clipboard, toasts) to every subscriber.
func (manager *WebRTCManager) startAgentPipeline(b *DeviceBroadcaster, agent *sagent.Agent) {
	go agent.Start()
	go func() {
		for event := range agent.FeedbackEvents() {
			b.Lock.RLock()
			for _, sub := range b.Subscribers {
				if dc := sub.dataChannelUnordered; dc != nil {
					// A failed send means this browser went away; the
					// connection-state callback cleans the subscriber up.
					_ = dc.Send(event)
				}
			}
			b.Lock.RUnlock()
		}
	}()
}

// ensureAgent makes sure a live pipeline exists for the device.
//
// Agent creation is serialised per device with CreateMu instead of the
// manager-wide lock: a scrcpy session takes seconds to build and used to block
// every other device for that time.
func (manager *WebRTCManager) ensureAgent(deviceIdentifier string, receiptNo uint32, agentConfig sagent.AgentConfig) error {
	b := manager.broadcasterFor(deviceIdentifier)
	if b == nil {
		return fmt.Errorf("broadcaster should exist at this point")
	}
	configKey := agentConfigKey(agentConfig)

	// The WebSocket fallback shares this lock: a browser switching transport is
	// not allowed to boot a second scrcpy server while this attempt is still
	// starting one.
	unlockInit := manager.agentInit.lock(deviceIdentifier)
	defer unlockInit()

	b.CreateMu.Lock()
	defer b.CreateMu.Unlock()

	if existing := b.currentAgent(); existing != nil {
		b.Lock.RLock()
		oldKey := b.AgentConfigKey
		b.Lock.RUnlock()
		if existing.Alive() && oldKey == configKey {
			return nil
		}
		// The previous scrcpy session is gone (or the settings changed): throw
		// it away. Without this, every new session keeps talking to a dead
		// pipeline (broken pipe) and nothing streams again until restart.
		log.Printf("[webrtc] dropping old agent for device %s (alive=%v configChanged=%v)",
			deviceIdentifier, existing.Alive(), oldKey != configKey)
		b.Lock.Lock()
		if b.Agent == existing {
			b.Agent = nil
		}
		b.Lock.Unlock()
		existing.Close()
	}

	b.Lock.RLock()
	sub := b.Subscribers[receiptNo]
	b.Lock.RUnlock()
	if sub == nil {
		return fmt.Errorf("subscriber disconnected before agent init")
	}

	finalCodec, err := WaitAndGetFinalCodecParams(sub.PeerConnection)
	if err != nil {
		log.Printf("Failed to get final codec parameters for device %s: %v", deviceIdentifier, err)
		return err
	}

	agent := sagent.New(agentConfig, b.VideoTrack, b.AudioTrack)
	if err := agent.InitDriver(finalCodec); err != nil {
		log.Printf("Failed to initialize agent for device %s: %v", deviceIdentifier, err)
		// Nothing was started, but Close() releases the driver if one was
		// created before the failure, and is idempotent.
		agent.Close()
		return err
	}

	// The browser may have abandoned WebRTC (closed the signalling socket or
	// switched to the WebSocket transport) while scrcpy was booting. In that
	// case RemoveSubscriber has already forgotten this broadcaster; installing
	// the freshly created agent would leak a scrcpy server that nobody can see
	// or stop, and it would compete with the fallback session.
	manager.RLock()
	stillCurrent := manager.broadcasters[deviceIdentifier] == b
	manager.RUnlock()
	if !stillCurrent {
		log.Printf("[webrtc] dropping agent for device %s: session closed during startup", deviceIdentifier)
		agent.Close()
		return fmt.Errorf("session closed during agent init")
	}

	b.Lock.Lock()
	if _, subscribed := b.Subscribers[receiptNo]; !subscribed {
		b.Lock.Unlock()
		log.Printf("[webrtc] dropping agent for device %s: subscriber left during startup", deviceIdentifier)
		agent.Close()
		return fmt.Errorf("subscriber disconnected during agent init")
	}
	if b.Agent != nil {
		// Another request created one while we were negotiating.
		b.Lock.Unlock()
		agent.Close()
		return nil
	}
	b.Agent = agent
	b.AgentConfigKey = configKey
	b.AgentConfigValue = agentConfig
	b.LastCodecParams = finalCodec
	b.HasCodecParams = true
	b.Lock.Unlock()

	manager.startAgentPipeline(b, agent)
	return nil
}

// CloseIdleAgent stops the WebRTC pipeline of a device when no WebRTC viewer
// remains. The WebSocket media transport calls it before booting its own agent,
// so an abandoned WebRTC attempt that finished booting late cannot leave a
// second scrcpy server competing with the fallback session.
//
// It is called with the shared agent-init lock held and therefore must not
// acquire it again; the caller's lock already keeps a new scrcpy startup out
// until this teardown is complete.
//
// A device that still has WebRTC subscribers is left alone: those viewers must
// keep their pipeline.
func (manager *WebRTCManager) CloseIdleAgent(deviceIdentifier string) {
	manager.Lock()
	b, exists := manager.broadcasters[deviceIdentifier]
	if !exists {
		manager.Unlock()
		return
	}
	b.Lock.Lock()
	if len(b.Subscribers) > 0 {
		b.Lock.Unlock()
		manager.Unlock()
		return
	}
	agent := b.Agent
	b.Agent = nil
	b.AgentConfigKey = ""
	b.Lock.Unlock()
	manager.Unlock()

	if agent != nil {
		log.Printf("[webrtc] closing idle agent for device %s before WebSocket takeover", deviceIdentifier)
		agent.Close()
	}
}

// GetAgent returns the live agent of a device, if any.
func (manager *WebRTCManager) GetAgent(deviceIdentifier string) (*sagent.Agent, bool) {
	b := manager.broadcasterFor(deviceIdentifier)
	if b == nil {
		return nil, false
	}
	agent := b.currentAgent()
	if agent == nil {
		return nil, false
	}
	return agent, true
}

func (manager *WebRTCManager) GetSubscriber(deviceIdentifier string, receiptNo uint32) (*Subscriber, bool) {
	manager.RLock()
	defer manager.RUnlock()
	b, exists := manager.broadcasters[deviceIdentifier]
	if !exists {
		return nil, false
	}
	b.Lock.RLock()
	defer b.Lock.RUnlock()
	sub, exists := b.Subscribers[receiptNo]
	return sub, exists
}

func createMediaEngine(mimeTypes []string) *webrtc.MediaEngine {
	m := &webrtc.MediaEngine{}
	for _, mime := range mimeTypes {
		switch mime {
		case webrtc.MimeTypeAV1:
			err := m.RegisterCodec(webrtc.RTPCodecParameters{
				RTPCodecCapability: webrtc.RTPCodecCapability{
					MimeType:  webrtc.MimeTypeAV1,
					ClockRate: 90000,
					Channels:  0,
					// profile=0 (Main Profile), level-idx=13 (Level 5.1), tier=0 (Main Tier)
					SDPFmtpLine: "profile=0;level-idx=13;tier=0",
					RTCPFeedback: []webrtc.RTCPFeedback{
						{Type: "transport-cc", Parameter: ""},
						{Type: "ccm", Parameter: "fir"},
						{Type: "nack", Parameter: ""},
						{Type: "nack", Parameter: "pli"},
					},
				},
				PayloadType: PAYLOAD_TYPE_AV1_PROFILE_MAIN_5_1,
			}, webrtc.RTPCodecTypeVideo)
			if err != nil {
				log.Println("RegisterCodec AV1 failed:", err)
			}
			log.Println("Registered AV1 codec")
		case webrtc.MimeTypeH265:
			batchRegisterCodecH265(m)
		case webrtc.MimeTypeH264:
			batchRegisterCodecH264(m)
		case webrtc.MimeTypeOpus:
			// Register Opus (Audio)
			err := m.RegisterCodec(webrtc.RTPCodecParameters{
				RTPCodecCapability: webrtc.RTPCodecCapability{
					MimeType:  webrtc.MimeTypeOpus,
					ClockRate: 48000,
					Channels:  2,
					// force 10ms low latency, but not working well, so disable it
					// force stereo (spatial audio)
					// enable FEC (forward error correction)
					// disable DTX (discontinuous transmission) (usedtx=0)
					SDPFmtpLine: "minptime=10;maxptime=20;useinbandfec=1;stereo=1;sprop-stereo=1",
				},
				PayloadType: 111,
			}, webrtc.RTPCodecTypeAudio)
			if err != nil {
				log.Println("RegisterCodec Opus failed:", err)
			}
		default:
			log.Printf("Unsupported MIME type: %s", mime)
		}

	}
	return m
}

func batchRegisterCodecH264(m *webrtc.MediaEngine) {
	// profile-level-id :
	// High Profile (0x64) 4d: Main Profile (0x4d) 42: Baseline Profile (0x42)
	// Constraint Set (00) Constrained Baseline (e0)
	// Level 5.1 (5.1 * 10 = 51 = 0x33) Level 4.2 (4.2 * 10 = 42 = 0x2a) Level 3.1 (3.1 * 10 = 31 = 0x1f)
	// packetization-mode=1: 支持非交错模式
	// high profile
	err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   90000,
			Channels:    0,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=640033",
			RTCPFeedback: []webrtc.RTCPFeedback{
				{Type: "transport-cc", Parameter: ""},
				{Type: "ccm", Parameter: "fir"},
				{Type: "nack", Parameter: ""},
				{Type: "nack", Parameter: "pli"},
			},
		},
		PayloadType: PAYLOAD_TYPE_H264_PROFILE_HIGH_5_1,
	}, webrtc.RTPCodecTypeVideo)
	// high profile for iphone safari
	err = m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   90000,
			Channels:    0,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=640c33",
			RTCPFeedback: []webrtc.RTCPFeedback{
				{Type: "transport-cc", Parameter: ""},
				{Type: "ccm", Parameter: "fir"},
				{Type: "nack", Parameter: ""},
				{Type: "nack", Parameter: "pli"},
			},
		},
		PayloadType: PAYLOAD_TYPE_H264_PROFILE_HIGH_5_1_0C,
	}, webrtc.RTPCodecTypeVideo)
	if err != nil {
		log.Println("RegisterCodec H264 failed:", err)
	}
	// Baseline Profile
	err = m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   90000,
			Channels:    0,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42001f",
			RTCPFeedback: []webrtc.RTCPFeedback{
				{Type: "transport-cc", Parameter: ""},
				{Type: "ccm", Parameter: "fir"},
				{Type: "nack", Parameter: ""},
				{Type: "nack", Parameter: "pli"},
			},
		},
		PayloadType: PAYLOAD_TYPE_H264_PROFILE_BASELINE_3_1,
	}, webrtc.RTPCodecTypeVideo)
	if err != nil {
		log.Println("RegisterCodec H264 failed:", err)
	}
	// baseline profile for iphone safari
	err = m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   90000,
			Channels:    0,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=420c1f",
			RTCPFeedback: []webrtc.RTCPFeedback{
				{Type: "transport-cc", Parameter: ""},
				{Type: "ccm", Parameter: "fir"},
				{Type: "nack", Parameter: ""},
				{Type: "nack", Parameter: "pli"},
			},
		},
		PayloadType: PAYLOAD_TYPE_H264_PROFILE_BASELINE_3_1_0C,
	}, webrtc.RTPCodecTypeVideo)
	if err != nil {
		log.Println("RegisterCodec H264 failed:", err)
	}
	log.Println("Registered H264 codec")
}

func batchRegisterCodecH265(m *webrtc.MediaEngine) {
	// Register H.265 (video)
	err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH265,
			ClockRate:   90000,
			Channels:    0,
			SDPFmtpLine: "profile-id=1;tier-flag=0;level-id=153",
			RTCPFeedback: []webrtc.RTCPFeedback{
				{Type: "transport-cc", Parameter: ""},
				{Type: "ccm", Parameter: "fir"},
				{Type: "nack", Parameter: ""},
				{Type: "nack", Parameter: "pli"},
			},
		},
		PayloadType: PAYLOAD_TYPE_H265_PROFILE_MAIN_TIER_MAIN_5_1,
	}, webrtc.RTPCodecTypeVideo)
	if err != nil {
		log.Println("RegisterCodec H265 failed:", err)
	}
	err = m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH265,
			ClockRate:   90000,
			Channels:    0,
			SDPFmtpLine: "profile-id=1;tier-flag=0;level-id=123",
			RTCPFeedback: []webrtc.RTCPFeedback{
				{Type: "transport-cc", Parameter: ""},
				{Type: "ccm", Parameter: "fir"},
				{Type: "nack", Parameter: ""},
				{Type: "nack", Parameter: "pli"},
			},
		},
		PayloadType: PAYLOAD_TYPE_H265_PROFILE_MAIN_TIER_MAIN_4_1,
	}, webrtc.RTPCodecTypeVideo)
	if err != nil {
		log.Println("RegisterCodec H265 failed:", err)
	}
	log.Println("Registered H265 codec")
}

func WaitAndGetFinalCodecParams(pc *webrtc.PeerConnection) (webrtc.RTPCodecParameters, error) {
	startTime := time.Now()
	for {
		if pc.ConnectionState() == webrtc.PeerConnectionStateFailed {
			return webrtc.RTPCodecParameters{}, fmt.Errorf("peer connection failed")
		}
		if pc.ConnectionState() == webrtc.PeerConnectionStateClosed {
			return webrtc.RTPCodecParameters{}, fmt.Errorf("peer connection closed")
		}
		if pc.ConnectionState() == webrtc.PeerConnectionStateConnected {
			for _, sender := range pc.GetSenders() {
				if sender.Track() == nil {
					continue
				}
				if sender.Track().Kind() != webrtc.RTPCodecTypeVideo {
					continue
				}
				params := sender.GetParameters()
				selectedCodec := params.Codecs[0] // 通常只有一个活跃的 codec
				// log.Printf("Negotiation result: %v", selectedCodec)
				// 根据 PayloadType 决定 scrcpy 参数
				return selectedCodec, nil
			}
		}
		if time.Since(startTime) > 10*time.Second {
			return webrtc.RTPCodecParameters{}, fmt.Errorf("timeout waiting for final codec parameters")
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func getMimeTypeFromConfig(config sagent.AgentConfig) (string, string) {
	var videoMimeType, audioMimeType string
	switch config.DriverConfig["video_codec"] {
	case "h264":
		videoMimeType = webrtc.MimeTypeH264
	case "h265":
		videoMimeType = webrtc.MimeTypeH265
	case "av1":
		videoMimeType = webrtc.MimeTypeAV1
	default:
		videoMimeType = webrtc.MimeTypeH264 // 默认使用 H.264
		log.Printf("Unsupported or missing video codec in config, defaulting to H.264")
	}
	audioMimeType = webrtc.MimeTypeOpus // 强制使用 Opus 音频编码，确保兼容性
	log.Printf("Creating tracks with MIME types - Video: %s, Audio: %s", videoMimeType, audioMimeType)
	return videoMimeType, audioMimeType
}

func createAVTrack(videoMimeType, audioMimeType string, AVSync bool) (*webrtc.TrackLocalStaticRTP, *webrtc.TrackLocalStaticRTP) {
	mark := fmt.Sprintf("%d", time.Now().UnixNano())
	trackID := fmt.Sprintf("%s-%s", "webscreen-track", randomString(8))
	trackIDVideo := trackID + "-" + mark + "-video"
	trackIDAudio := trackID + "-" + mark + "-audio"
	streamID := fmt.Sprintf("%s-%s", "webscreen-stream", randomString(8))
	streamIDVideo := streamID + "-" + mark + "-video"
	streamIDAudio := streamID + "-" + mark + "-audio"
	if AVSync {
		streamIDVideo = streamID + "-" + mark
		streamIDAudio = streamID + "-" + mark
	}

	trackVideo, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: videoMimeType}, trackIDVideo, streamIDVideo)
	if err != nil {
		log.Printf("Failed to create track for MIME type %s: %v", videoMimeType, err)
	}
	trackAudio, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: audioMimeType}, trackIDAudio, streamIDAudio)
	if err != nil {
		log.Printf("Failed to create audio track for MIME type %s: %v", audioMimeType, err)
	}
	return trackVideo, trackAudio
}

func (sub *Subscriber) setDataChannel() {
	sub.PeerConnection.OnDataChannel(func(d *webrtc.DataChannel) {
		log.Printf("Have DataChannel: Label '%s', ID: %d\n", d.Label(), d.ID())
		switch d.Label() {
		case "control-ordered":
			sub.dataChannelOrdered = d
			d.OnMessage(func(msg webrtc.DataChannelMessage) {
				if sub.onMessageCallback != nil {
					if err := sub.onMessageCallback(msg.Data); err != nil {
						log.Printf("Error handling ordered data channel message: %v", err)
					}
				}
			})
		case "control-unordered":
			sub.dataChannelUnordered = d
			d.OnMessage(func(msg webrtc.DataChannelMessage) {
				if sub.onMessageCallback != nil {
					if err := sub.onMessageCallback(msg.Data); err != nil {
						log.Printf("Error handling unordered data channel message: %v", err)
					}
				}
			})
		default:
			log.Printf("Unknown DataChannel label: %s\n", d.Label())
			d.OnMessage(func(msg webrtc.DataChannelMessage) {
				log.Printf("DataChannel '%s'-'%d' message: %s\n", d.Label(), d.ID(), string(msg.Data))
			})
		}
	})
}

func (sub *Subscriber) setDataChannelCallback(callback func([]byte) error) {
	sub.onMessageCallback = callback

	// If channels are already open, attach handlers now?
	// Since we set OnMessage in setDataChannel (which sets up the OnDataChannel handler),
	// we just need to update the callback reference, which is what we did above.
	// However, if the channel was ALREADY opened (before setDataChannel ran?? unlikely),
	// or if we want to ensure any buffered logic...

	// Actually, the closure in setDataChannel captures `sub`.
	// So `sub.onMessageCallback` will be read dynamically.
	// No further action needed here unless we want to support changing callbacks on existing open channels that somehow missed the initial setup (which shouldn't happen).
}

func (manager *WebRTCManager) setCleanup(target *Subscriber, deviceIdentifier string, receiptNo uint32) {
	pc := target.PeerConnection

	// Seed the current state: the callbacks below are registered only after ICE
	// has already connected, so without this the diagnostics page reported
	// "new" for a perfectly working session.
	target.connState.Store(pc.ConnectionState().String())
	target.iceState.Store(pc.ICEConnectionState().String())

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		log.Printf("PeerConnection state changed: %s\n", state.String())
		if b := manager.broadcasterFor(deviceIdentifier); b != nil {
			b.Lock.RLock()
			if sub := b.Subscribers[receiptNo]; sub != nil {
				sub.connState.Store(state.String())
			}
			b.Lock.RUnlock()
		}
		switch state {
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			log.Printf("PeerConnection is in state %s, cleaning up resources\n", state.String())
			_ = pc.Close()
			manager.RemoveSubscriber(deviceIdentifier, receiptNo, target, "peer connection "+state.String())
		}
	})
	pc.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
		if b := manager.broadcasterFor(deviceIdentifier); b != nil {
			b.Lock.RLock()
			if sub := b.Subscribers[receiptNo]; sub != nil {
				sub.iceState.Store(state.String())
			}
			b.Lock.RUnlock()
		}
	})
}

// RemoveSubscriber tears down one browser session. It is idempotent and is
// called both by the connection-state callback and by the signalling handler
// (a browser refresh closes the WebSocket long before ICE notices).
//
// expected identifies the exact Subscriber that is going away. It matters: a
// broadcaster can be deleted and recreated (receipt numbers restart at 0), and
// Pion runs connection-state callbacks asynchronously, so an old session's
// "closed" callback must not delete the new session that reused its receipt.
// Pass nil to remove whatever currently occupies the receipt.
//
// When the last subscriber of a device is gone the agent is stopped as well:
// keeping scrcpy running with nobody watching burned CPU and kept the device's
// encoder busy after every "refresh and walk away".
func (manager *WebRTCManager) RemoveSubscriber(deviceIdentifier string, receiptNo uint32, expected *Subscriber, reason string) {
	manager.Lock()
	b, exists := manager.broadcasters[deviceIdentifier]
	if !exists {
		manager.Unlock()
		return
	}
	b.Lock.Lock()
	sub, ok := b.Subscribers[receiptNo]
	if !ok {
		b.Lock.Unlock()
		manager.Unlock()
		return
	}
	if expected != nil && sub != expected {
		// A newer session took this receipt; leave it alone.
		b.Lock.Unlock()
		manager.Unlock()
		return
	}
	delete(b.Subscribers, receiptNo)
	remaining := len(b.Subscribers)
	b.Lock.Unlock()
	manager.releaseControlOfSubscriber(b, receiptNo)

	if remaining > 0 {
		manager.Unlock()
		// The peer connection belongs to this subscriber alone: close it even
		// when other viewers remain, otherwise a browser refresh leaked a
		// peer connection (and its UDP ports) until ICE eventually failed.
		if sub != nil && sub.PeerConnection != nil {
			_ = sub.PeerConnection.Close()
		}
		log.Printf("[webrtc] removed subscriber %d of device %s (%s), %d remaining", receiptNo, deviceIdentifier, reason, remaining)
		return
	}

	// Last viewer went away: stop the pipeline and forget the broadcaster so a
	// later connection starts from a clean state (no stale track, no dead
	// agent, no leaked receipt counter).
	b.Lock.Lock()
	agent := b.Agent
	b.Agent = nil
	b.Lock.Unlock()
	delete(manager.broadcasters, deviceIdentifier)
	delete(manager.currentReceiptNumber, deviceIdentifier)
	manager.Unlock()

	log.Printf("[webrtc] last subscriber of device %s left (%s), closing agent", deviceIdentifier, reason)
	if sub != nil && sub.PeerConnection != nil {
		_ = sub.PeerConnection.Close()
	}
	if agent != nil {
		// Serialise teardown with the fallback transport's startup: removing
		// this pipeline's reverse tunnel while the other transport is booting
		// made its scrcpy server miss the accept deadline.
		manager.agentInit.run(deviceIdentifier, agent.Close)
	}
}

// CountSubscribers returns the number of live browser sessions for a device.
func (manager *WebRTCManager) CountSubscribers(deviceIdentifier string) int {
	b := manager.broadcasterFor(deviceIdentifier)
	if b == nil {
		return 0
	}
	b.Lock.RLock()
	defer b.Lock.RUnlock()
	return len(b.Subscribers)
}

// ListenRTPVideo forwards picture-loss indications (key-frame requests) to the
// device's current agent. Resolving the agent on every packet means a rebuilt
// pipeline still gets its key frames.
func ListenRTPVideo(rtpSender *webrtc.RTPSender, broadcaster *DeviceBroadcaster) {
	rtcpBuf := make([]byte, 1500)
	for {
		n, _, err := rtpSender.Read(rtcpBuf)
		if err != nil {
			// The sender is closed when the peer connection goes away; this is
			// the normal end of the loop, not an error.
			log.Printf("Error reading RTCP: %v", err)
			return
		}
		packets, err := rtcp.Unmarshal(rtcpBuf[:n])
		if err != nil {
			continue
		}
		for _, p := range packets {
			switch p.(type) {
			case *rtcp.PictureLossIndication:
				if agent := broadcaster.currentAgent(); agent != nil {
					agent.PLIRequest()
				}
			}
		}
	}
}

func ListenRTPAudio(rtpSender *webrtc.RTPSender) {
	rtcpBuf := make([]byte, 1500)
	for {
		if _, _, err := rtpSender.Read(rtcpBuf); err != nil {
			return
		}
	}
}

const (
	// Default STUN server
	STUN_SERVER = "stun:stun.l.google.com:19302"
)
