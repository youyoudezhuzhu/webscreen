package webservice

import (
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"
	sagent "webscreen/streamAgent"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"
)

// wsSendQueue is the per-subscriber outbound buffer. Video/audio/feedback all
// enqueue here; exactly one goroutine writes to the socket, because
// gorilla/websocket panics ("concurrent write to websocket connection") if two
// goroutines write the same connection - which crashed the whole server once a
// second subscriber and the audio stream were active at the same time.
const wsSendQueue = 512

// wsOutbound is one queued WebSocket message. Binary frames carry 0x00/0x01/0x02
// tagged media/feedback payloads; text frames are JSON control replies from the
// HTTP handler. Both go through the same writer goroutine.
type wsOutbound struct {
	typ  int
	data []byte
}

type WSSubscriber struct {
	Conn *websocket.Conn

	send    chan wsOutbound
	done    chan struct{}
	closeOK sync.Once
	dropped atomic.Uint64
}

func newWSSubscriber(conn *websocket.Conn) *WSSubscriber {
	sub := &WSSubscriber{
		Conn: conn,
		send: make(chan wsOutbound, wsSendQueue),
		done: make(chan struct{}),
	}
	go sub.writeLoop()
	return sub
}

// enqueue copies nothing: callers pass an already-owned frame. It never blocks,
// so a slow browser can never stall capture. When the queue is full the oldest
// frame is dropped (keeping the freshest video/audio).
func (sub *WSSubscriber) enqueue(frame []byte) bool {
	return sub.enqueueMessage(wsOutbound{typ: websocket.BinaryMessage, data: frame})
}

func (sub *WSSubscriber) enqueueMessage(msg wsOutbound) bool {
	select {
	case sub.send <- msg:
		return true
	default:
		sub.dropped.Add(1)
		select {
		case <-sub.send:
		default:
		}
		select {
		case sub.send <- msg:
		default:
			// Text control replies must not be silently lost; retry without
			// dropping when the queue is momentarily full.
			if msg.typ == websocket.TextMessage {
				select {
				case sub.send <- msg:
				case <-time.After(2 * time.Second):
				}
			}
		}
		return false
	}
}

// SendJSON queues a JSON text message so control replies cannot race with the
// media writer (gorilla panics on concurrent writes to one connection).
func (sub *WSSubscriber) SendJSON(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	sub.enqueueMessage(wsOutbound{typ: websocket.TextMessage, data: data})
	return nil
}

func (sub *WSSubscriber) writeLoop() {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[ws] writer panic recovered: %v", r)
			sub.Close()
		}
	}()
	for {
		select {
		case <-sub.done:
			return
		case msg := <-sub.send:
			_ = sub.Conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
			if err := sub.Conn.WriteMessage(msg.typ, msg.data); err != nil {
				log.Printf("[ws] write failed, dropping subscriber: %v", err)
				sub.Close()
				return
			}
		}
	}
}

func (sub *WSSubscriber) Close() {
	sub.closeOK.Do(func() {
		close(sub.done)
		if sub.Conn != nil {
			_ = sub.Conn.Close()
		}
	})
}

type WSDeviceBroadcaster struct {
	Agent          *sagent.Agent
	AgentConfigKey string
	// AgentSince is when the current agent was created. Alive() is false while
	// the scrcpy server is still starting up (~2s), so a second browser joining
	// in that window must not tear the agent down and rebuild it (that spawned
	// duplicate scrcpy servers and a permanent "Video capture reset" loop).
	AgentSince  time.Time
	Subscribers map[uint32]*WSSubscriber
	Lock        sync.RWMutex
}

// agentStartGrace covers driver startup (adb push + scrcpy server boot).
const agentStartGrace = 12 * time.Second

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
	if old := broadcaster.Subscribers[receiptNo]; old != nil {
		log.Printf("Warning: Overwriting existing subscriber for device %s, receiptNo %d", deviceIdentifier, receiptNo)
		old.Close()
	}
	sub := newWSSubscriber(conn)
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
	if broadcaster.Agent != nil {
		configChanged := broadcaster.AgentConfigKey != configKey
		starting := time.Since(broadcaster.AgentSince) < agentStartGrace
		dead := !broadcaster.Agent.Alive() && !starting
		if configChanged || dead {
			log.Printf("[websocket] rebuilding agent for device %s (alive=%v configChanged=%v starting=%v)",
				deviceIdentifier, broadcaster.Agent.Alive(), configChanged, starting)
			broadcaster.Agent.Close()
			broadcaster.Agent = nil
		}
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
		broadcaster.AgentSince = time.Now()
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
					sub.enqueue(frame)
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
	for _, sub := range broadcaster.Subscribers {
		frame := make([]byte, 1+len(data))
		frame[0] = wsFrameAudio
		copy(frame[1:], data)
		sub.enqueue(frame)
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
	dropped := false
	for _, sub := range broadcaster.Subscribers {
		frame := make([]byte, 1+len(data))
		frame[0] = wsFrameVideo
		copy(frame[1:], data)
		if !sub.enqueue(frame) {
			dropped = true
		}
	}
	broadcaster.Lock.RUnlock()

	// A dropped frame breaks the H.264 chain until the next keyframe: ask for a
	// fresh IDR so a briefly slow client recovers instead of showing artifacts.
	if dropped {
		if agent := broadcaster.Agent; agent != nil {
			agent.PLIRequest()
		}
	}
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
		sub.Close()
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
