package webservice

// WebSocket media transport ("remote compatibility mode").
//
// The normal transport is WebRTC: the browser opens a signalling socket, then
// receives RTP media directly from the NAS. That requires the browser to reach
// the NAS over UDP/host candidates, which is impossible when the NAS is behind
// the fnOS FN Connect relay (only HTTP/HTTPS/WSS are tunneled): the UI loads,
// the signalling socket connects, but ICE never completes and no picture ever
// arrives.
//
// For those environments the same session can be served over the signaling
// WebSocket itself: the agent writes raw Annex-B H.264 frames, the browser
// decodes them with WebCodecs (secure context). Audio is not carried in this
// mode, so the advertised capabilities disable it while keeping every other
// control feature (touch/key/keyframe/UHID over the same socket).

import (
	"log"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"

	sagent "webscreen/streamAgent"
	"webscreen/webservice/android"
)

// wsMediaRequested reports whether this connection asked for the WebSocket
// media transport, either through the URL (?transport=ws) or the legacy
// websocket_instead_of_webrtc driver config flag.
func wsMediaRequested(config sagent.AgentConfig, c *gin.Context) bool {
	if c.Query("transport") == "ws" {
		return true
	}
	if config.DriverConfig != nil && config.DriverConfig["websocket_instead_of_webrtc"] == "true" {
		return true
	}
	return false
}

// handleScreenWSMedia serves one browser session over the WebSocket transport.
func (wm *WebMaster) handleScreenWSMedia(c *gin.Context, conn *websocket.Conn, config sagent.AgentConfig, deviceIdentifier string) {
	defer conn.Close()

	receiptNo, err := wm.WSManager.NewSubscriber(deviceIdentifier, conn, config)
	if err != nil {
		log.Printf("[ws-media] subscribe failed for device %s: %v", deviceIdentifier, err)
		_ = conn.WriteJSON(map[string]any{"status": "error", "message": err.Error(), "stage": "ws_init"})
		return
	}
	// Last subscriber leaving must release the agent (and the scrcpy process).
	defer wm.WSManager.RemoveSubscriber(deviceIdentifier, receiptNo)

	// Replies are queued through the subscriber's single writer: once the agent
	// starts, media frames are written from another goroutine and a direct
	// conn.WriteJSON here would panic ("concurrent write to websocket
	// connection").
	sub, _ := wm.WSManager.GetSubscriber(deviceIdentifier, receiptNo)

	if err := wm.WSManager.Start(deviceIdentifier, receiptNo, config); err != nil {
		log.Printf("[ws-media] start failed for device %s: %v", deviceIdentifier, err)
		wm.health.RecordError(CompWebRTC, "ws media start: "+err.Error())
		if sub != nil {
			_ = sub.SendJSON(map[string]any{"status": "error", "message": err.Error(), "stage": "ws_start"})
		}
		return
	}

	agent, exists := wm.WSManager.GetAgent(deviceIdentifier)
	if !exists {
		if sub != nil {
			_ = sub.SendJSON(map[string]any{"status": "error", "message": "Failed to get agent", "stage": "ws_start"})
		}
		return
	}

	android.GetManager().MarkStreaming(config.DeviceID, true)
	defer android.GetManager().MarkStreaming(config.DeviceID, false)

	capabilities := agent.Capabilities()
	// Audio is carried as Opus frames on the same WebSocket (0x02 frames);
	// the browser buffers it ~250ms while video stays as low as possible.
	if config.DriverConfig != nil && config.DriverConfig["audio"] == "false" {
		capabilities.CanAudio = false
	}
	log.Printf("[ws-media] serving device %s over WebSocket, capabilities: %+v", deviceIdentifier, capabilities)

	if sub == nil {
		return
	}
	if err := sub.SendJSON(map[string]any{
		"status":            "ok",
		"transport":         "websocket",
		"capabilities":      capabilities,
		"media_meta":        agent.GetMediaMeta(),
		"stage":             "webrtc_metainfo",
		"device_identifier": deviceIdentifier,
		"receipt":           receiptNo,
	}); err != nil {
		return
	}

	const (
		requestKeyFrameType = byte(0x63)
		pongWait            = 50 * time.Second
		pingPeriod          = 20 * time.Second
	)
	conn.SetReadLimit(64 * 1024)
	_ = conn.SetReadDeadline(time.Now().Add(pongWait))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(pongWait))
	})

	pingDone := make(chan struct{})
	defer close(pingDone)
	go func() {
		ticker := time.NewTicker(pingPeriod)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
					return
				}
			case <-pingDone:
				return
			}
		}
	}()

	for {
		messageType, payload, err := conn.ReadMessage()
		if err != nil {
			log.Printf("[ws-media] socket closed for device %s: %v", deviceIdentifier, err)
			return
		}
		if messageType != websocket.BinaryMessage || len(payload) == 0 {
			continue
		}
		if payload[0] == requestKeyFrameType {
			agent.PLIRequest()
			continue
		}
		if err := agent.HandleEvent(payload); err != nil {
			log.Printf("[ws-media] handle event failed: %v", err)
		}
	}
}
