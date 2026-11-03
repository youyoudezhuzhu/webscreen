package webservice

import (
	"fmt"
	"log"
	"sync"
	sagent "webscreen/streamAgent"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"
)

type WSSubscriber struct {
	Conn *websocket.Conn
}

type WSDeviceBroadcaster struct {
	Agent          *sagent.Agent
	AgentConfigKey string
	Subscribers    map[uint32]*WSSubscriber
	Lock           sync.RWMutex
}

type WebSocketManager struct {
	sync.RWMutex
	broadcasters         map[string]*WSDeviceBroadcaster
	currentReceiptNumber map[string]uint32
}

func NewWebSocketManager() *WebSocketManager {
	return &WebSocketManager{
		broadcasters:         make(map[string]*WSDeviceBroadcaster),
		currentReceiptNumber: make(map[string]uint32),
	}
}

func (manager *WebSocketManager) NewSubscriber(deviceIdentifier string, conn *websocket.Conn, agentConfig sagent.AgentConfig) (uint32, error) {
	manager.Lock()
	broadcaster, exists := manager.broadcasters[deviceIdentifier]
	if !exists {
		broadcaster = &WSDeviceBroadcaster{
			Subscribers: make(map[uint32]*WSSubscriber),
		}
		manager.broadcasters[deviceIdentifier] = broadcaster
	}

	receiptNo := manager.currentReceiptNumber[deviceIdentifier]
	broadcaster.Lock.Lock()
	if broadcaster.Subscribers[receiptNo] != nil {
		log.Printf("Warning: Overwriting existing subscriber for device %s, receiptNo %d", deviceIdentifier, receiptNo)
		broadcaster.Subscribers[receiptNo].Conn.Close()
	}
	sub := &WSSubscriber{
		Conn: conn,
	}
	broadcaster.Subscribers[receiptNo] = sub
	broadcaster.Lock.Unlock()

	manager.currentReceiptNumber[deviceIdentifier] = (manager.currentReceiptNumber[deviceIdentifier] + 1) % MAX_CLIENTS_PER_DEVICE
	manager.Unlock()

	manager.setCleanup(conn, deviceIdentifier, receiptNo)

	return receiptNo, nil
}

func (manager *WebSocketManager) Start(deviceIdentifier string, receiptNo uint32, agentConfig sagent.AgentConfig) error {
	err := manager.ensureAgent(deviceIdentifier, receiptNo, agentConfig)
	if err != nil {
		return fmt.Errorf("failed to ensure agent: %v", err)
	}
	return nil
}

func (manager *WebSocketManager) ensureAgent(deviceIdentifier string, receiptNo uint32, agentConfig sagent.AgentConfig) error {
	manager.Lock()
	broadcaster, exists := manager.broadcasters[deviceIdentifier]
	if !exists {
		manager.Unlock()
		return fmt.Errorf("broadcaster should exist at this point")
	}

	configKey := agentConfigKey(agentConfig)
	if broadcaster.Agent != nil && (!broadcaster.Agent.Alive() || broadcaster.AgentConfigKey != configKey) {
		log.Printf("[websocket] rebuilding agent for device %s (alive=%v configChanged=%v)",
			deviceIdentifier, broadcaster.Agent.Alive(), broadcaster.AgentConfigKey != configKey)
		broadcaster.Agent.Close()
		broadcaster.Agent = nil
	}

	if broadcaster.Agent == nil {
		// Pass nil to videoTrack and audioTrack as they are not used for pure websocket streaming.
		// Note: ensure streamAgent does not crash if these are nil, or handles it appropriately.
		agent := sagent.New(agentConfig, nil, nil)

		// InitDriver requires a dummy codec mapping since we are not gathering ICE candidates
		dummyCodec := webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType: webrtc.MimeTypeH264,
			},
			PayloadType: PAYLOAD_TYPE_H264_PROFILE_HIGH_5_1,
		}

		err := agent.InitDriver(dummyCodec)
		if err != nil {
			manager.Unlock()
			return fmt.Errorf("failed to init driver: %v", err)
		}

		// Double check concurrency
		if broadcaster.Agent != nil {
			manager.Unlock()
			return nil
		}

		agent.OnVideoFrame = func(data []byte) {
			manager.BroadcastVideo(deviceIdentifier, data)
		}
		// Audio rides the same WebSocket: the browser decodes Opus with
		// WebCodecs and plays it with a small buffer (video stays low latency).
		agent.OnAudioFrame = func(data []byte) {
			manager.BroadcastAudio(deviceIdentifier, data)
		}

		broadcaster.Agent = agent
		broadcaster.AgentConfigKey = configKey
		go agent.Start()

		go func() {
			for event := range agent.FeedbackEvents() {
				// Binary feedback frame: 0x01 + payload (clipboard / text message).
				// A text message would corrupt binary payloads (invalid UTF-8).
				frame := make([]byte, 1+len(event))
				frame[0] = wsFrameFeedback
				copy(frame[1:], event)
				broadcaster.Lock.RLock()
				for _, sub := range broadcaster.Subscribers {
					if sub.Conn != nil {
						_ = sub.Conn.WriteMessage(websocket.BinaryMessage, frame)
					}
				}
				broadcaster.Lock.RUnlock()
			}
		}()
	}
	manager.Unlock()

	return nil
}

func (manager *WebSocketManager) GetAgent(deviceIdentifier string) (*sagent.Agent, bool) {
	manager.RLock()
	defer manager.RUnlock()
	b, exists := manager.broadcasters[deviceIdentifier]
	if !exists || b.Agent == nil {
		return nil, false
	}
	return b.Agent, true
}

func (manager *WebSocketManager) GetSubscriber(deviceIdentifier string, receiptNo uint32) (*WSSubscriber, bool) {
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

func (manager *WebSocketManager) setCleanup(conn *websocket.Conn, deviceIdentifier string, receiptNo uint32) {
	// Usually the reading loop will detect close and clean up.
	// WSSubscriber cleanup can be invoked here or manually externally.
}

// WebSocket media framing: the browser must tell video frames (raw Annex-B
// H.264) from control feedback events on the same binary channel.
const (
	wsFrameVideo    = 0x00
	wsFrameFeedback = 0x01
	wsFrameAudio    = 0x02
)

// BroadcastAudio writes raw Opus frames to all WS subscribers.
// Frame layout: [0x02][Opus packet] (the first packet may be the OpusHead
// configuration packet, which the browser uses as codec description).
func (manager *WebSocketManager) BroadcastAudio(deviceIdentifier string, data []byte) {
	manager.RLock()
	broadcaster, exists := manager.broadcasters[deviceIdentifier]
	manager.RUnlock()
	if !exists {
		return
	}
	broadcaster.Lock.RLock()
	for receiptNo, sub := range broadcaster.Subscribers {
		if sub.Conn == nil {
			continue
		}
		frame := make([]byte, 1+len(data))
		frame[0] = wsFrameAudio
		copy(frame[1:], data)
		if err := sub.Conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
			log.Printf("Failed to write audio to subscriber %d: %v", receiptNo, err)
		}
	}
	broadcaster.Lock.RUnlock()
}

// BroadcastVideo writes raw video frames to all WS subscribers.
// Frame layout: [0x00][Annex-B H.264 payload]
func (manager *WebSocketManager) BroadcastVideo(deviceIdentifier string, data []byte) {
	manager.RLock()
	broadcaster, exists := manager.broadcasters[deviceIdentifier]
	manager.RUnlock()

	if !exists {
		return
	}

	broadcaster.Lock.RLock()
	for receiptNo, sub := range broadcaster.Subscribers {
		if sub.Conn != nil {
			frame := make([]byte, 1+len(data))
			frame[0] = wsFrameVideo
			copy(frame[1:], data)
			err := sub.Conn.WriteMessage(websocket.BinaryMessage, frame)
			if err != nil {
				log.Printf("Failed to write video to subscriber %d: %v", receiptNo, err)
			}
		}
	}
	broadcaster.Lock.RUnlock()
}

// RemoveSubscriber drops one subscriber and tears the shared agent down once the
// last browser is gone (remote/WebSocket transport keeps no WebRTC peer that
// would otherwise own the lifetime of the agent).
func (manager *WebSocketManager) RemoveSubscriber(deviceIdentifier string, receiptNo uint32) {
	manager.Lock()
	broadcaster, exists := manager.broadcasters[deviceIdentifier]
	if !exists {
		manager.Unlock()
		return
	}
	var agent *sagent.Agent
	broadcaster.Lock.Lock()
	if sub, ok := broadcaster.Subscribers[receiptNo]; ok {
		if sub.Conn != nil {
			_ = sub.Conn.Close()
		}
		delete(broadcaster.Subscribers, receiptNo)
	}
	if len(broadcaster.Subscribers) == 0 {
		agent = broadcaster.Agent
		broadcaster.Agent = nil
		delete(manager.broadcasters, deviceIdentifier)
	}
	broadcaster.Lock.Unlock()
	manager.Unlock()
	if agent != nil {
		log.Printf("[websocket] closing agent for device %s (no subscribers left)", deviceIdentifier)
		agent.Close()
	}
}
