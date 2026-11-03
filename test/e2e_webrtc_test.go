// Package e2e contains the browser-less end-to-end test: it drives a real
// running WebScreen server over its public HTTP + WebSocket surface, negotiates
// a real WebRTC session with a real device (adb serial from
// WEBScreen_E2E_DEVICE), counts the RTP packets that actually arrive and
// cross-checks them against /api/status and /api/diagnostics.
//
// It is skipped unless WEBScreen_E2E_DEVICE is set: CI has no device and a test
// that cannot run must never pretend it passed ("绝不能伪造通过").
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"
)

const (
	// EnvE2EDevice names the adb serial of the device the media path is tested
	// against. Note the exact casing: WEBScreen (capital S).
	EnvE2EDevice = "WEBScreen_E2E_DEVICE"

	// e2eConfigJSON is the AgentConfig wire format from doc/api.md §6.
	// device_port MUST be a string: the server's ReadJSON fails on a number,
	// which was the root cause of "Wi-Fi devices never stream".
	e2eVideoCodec = "h264"
)

// ---------------------------------------------------------------------------
// protocol structs
// ---------------------------------------------------------------------------

type wsMessage struct {
	Status           string         `json:"status"`
	Message          string         `json:"message,omitempty"`
	Stage            string         `json:"stage,omitempty"`
	SDP              string         `json:"sdp,omitempty"`
	DeviceIdentifier string         `json:"device_identifier,omitempty"`
	Receipt          uint32         `json:"receipt"`
	Capabilities     map[string]any `json:"capabilities,omitempty"`
	MediaMeta        map[string]any `json:"media_meta,omitempty"`
}

type statusResponse struct {
	State       string `json:"state"`
	AuthEnabled bool   `json:"auth_enabled"`
	Pipeline    struct {
		Agents     int            `json:"agents"`
		Alive      int            `json:"alive"`
		Degraded   int            `json:"degraded"`
		VideoCodec map[string]int `json:"video_codec"`
		AudioCodec map[string]int `json:"audio_codec"`
	} `json:"pipeline"`
	Sessions struct {
		Active   int `json:"active"`
		Devices  int `json:"devices"`
		MaxPerDev int `json:"max_per_device"`
	} `json:"sessions"`
}

type agentView struct {
	Alive       bool   `json:"alive"`
	VideoFrames uint64 `json:"video_frames"`
	VideoBytes  uint64 `json:"video_bytes"`
	VideoCodec  string `json:"video_codec"`
	AudioCodec  string `json:"audio_codec"`
}

type pipelineView struct {
	DeviceIdentifier string     `json:"device_identifier"`
	DeviceID         string     `json:"device_id"`
	State            string     `json:"state"`
	Agent            *agentView `json:"agent"`
}

type sessionView struct {
	DeviceIdentifier string `json:"device_identifier"`
	Receipt          uint32 `json:"receipt"`
	ConnectionState  string `json:"connection_state"`
	ICEState         string `json:"ice_state"`
	Client           struct {
		RTTMs    float64 `json:"rtt_ms"`
		FPS      float64 `json:"fps"`
		VideoWidth  int `json:"video_width"`
		VideoHeight int `json:"video_height"`
	} `json:"client"`
}

type diagnosticsResponse struct {
	Status    statusResponse  `json:"status"`
	Pipelines []pipelineView  `json:"pipelines"`
	Sessions  []sessionView   `json:"sessions"`
}

// ---------------------------------------------------------------------------
// test
// ---------------------------------------------------------------------------

func TestWebRTCE2E(t *testing.T) {
	device := strings.TrimSpace(os.Getenv(EnvE2EDevice))
	if device == "" {
		t.Skipf("skipping real-device E2E: %s is not set (set it to an adb serial, e.g. %s=R5CW7163HAM); refusing to fake a pass", EnvE2EDevice, EnvE2EDevice)
	}

	repoRoot := repoRoot(t)
	adbPath := findADB(t)
	run(t, 30*time.Second, "adb", adbPath, "-s", device, "wait-for-device")
	state := strings.TrimSpace(run(t, 15*time.Second, "adb get-state", adbPath, "-s", device, "get-state"))
	if state != "device" {
		t.Fatalf("adb device %s state = %q, want device", device, state)
	}
	t.Logf("E2E device: %s (%s)", device, strings.TrimSpace(run(t, 15*time.Second, "adb model", adbPath, "-s", device, "shell", "getprop", "ro.product.model")))

	tmp := t.TempDir()
	// The server runs with an isolated HOME (so it never touches the real
	// deployment state), but the dir must exist: the adb client it spawns
	// creates $HOME/.android and fails (FATAL) if the parent is missing.
	dataDir := filepath.Join(tmp, "data")
	homeDir := filepath.Join(tmp, "home")
	for _, dir := range []string{dataDir, homeDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("create isolated dir %s: %v", dir, err)
		}
	}
	binPath := filepath.Join(tmp, "webscreen")
	buildCtx, cancelBuild := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancelBuild()
	build := exec.CommandContext(buildCtx, goBin(t), "build", "-o", binPath, ".")
	build.Dir = repoRoot
	build.Env = os.Environ()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building webscreen binary failed: %v\n%s", err, out)
	}

	port := freePort(t)
	addr := "127.0.0.1:" + strconv.Itoa(port)
	baseURL := "http://" + addr
	serverLog := filepath.Join(tmp, "server.log")
	serverOut, err := os.Create(serverLog)
	if err != nil {
		t.Fatalf("create server log: %v", err)
	}
	defer serverOut.Close()

	server := exec.Command(binPath,
		"-host", "127.0.0.1",
		"-port", strconv.Itoa(port),
		"-no-auth",
		"-logfile", filepath.Join(tmp, "app.log"),
	)
	server.Env = append(os.Environ(),
		"webscreen_datadir="+dataDir,
		"HOME="+homeDir,
		"PATH="+filepath.Dir(adbPath)+string(os.PathListSeparator)+os.Getenv("PATH"),
	)
	server.Stdout = serverOut
	server.Stderr = serverOut
	if err := server.Start(); err != nil {
		t.Fatalf("starting webscreen server: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- server.Wait() }()
	t.Cleanup(func() {
		_ = server.Process.Kill()
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
		}
		if t.Failed() {
			t.Logf("---- webscreen server output (tail) ----\n%s", tailFile(serverLog, 120))
		}
	})

	if err := waitHealthy(baseURL, exited, 45*time.Second); err != nil {
		t.Fatalf("server did not become healthy: %v\n---- server log ----\n%s", err, tailFile(serverLog, 120))
	}

	// --- WebRTC client -----------------------------------------------------
	pc := newClientPeerConnection(t)
	t.Cleanup(func() { _ = pc.Close() })

	var (
		videoPackets atomic.Uint64
		videoBytes   atomic.Uint64
		videoFrames  atomic.Uint64
		audioPackets atomic.Uint64
		videoCodec   atomic.Value // string
		audioCodec   atomic.Value // string
	)
	videoCodec.Store("")
	audioCodec.Store("")

	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if track.Kind() == webrtc.RTPCodecTypeAudio {
			audioCodec.Store(track.Codec().MimeType)
			go func() {
				for {
					if _, _, err := track.ReadRTP(); err != nil {
						return
					}
					audioPackets.Add(1)
				}
			}()
			return
		}
		videoCodec.Store(track.Codec().MimeType)
		go func() {
			for {
				pkt, _, err := track.ReadRTP()
				if err != nil {
					return
				}
				videoPackets.Add(1)
				videoBytes.Add(uint64(len(pkt.Payload)))
				if pkt.Marker {
					// The RTP marker bit is set on the last packet of an
					// access unit, so counting markers counts complete frames.
					videoFrames.Add(1)
				}
			}
		}()
	})

	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		t.Fatalf("add video transceiver: %v", err)
	}
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		t.Fatalf("add audio transceiver: %v", err)
	}

	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	gatherComplete := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatalf("SetLocalDescription: %v", err)
	}
	select {
	case <-gatherComplete:
	case <-time.After(20 * time.Second):
		t.Fatal("ICE gathering did not complete")
	}
	offerSDP := pc.LocalDescription().SDP

	wsURL := "ws://" + addr + "/screen/ws"
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	ws, resp, err := dialer.Dial(wsURL, nil)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("dial %s: %v (http %d)", wsURL, err, status)
	}
	t.Cleanup(func() { _ = ws.Close() })

	agentConfig := map[string]any{
		"device_type":         "android",
		"device_id":           device,
		"device_ip":           "127.0.0.1",
		"device_port":         "0", // MUST stay a string (doc/api.md §6)
		"sdp":                 offerSDP,
		"av_sync":             false,
		"use_local_timestamp": false,
		"driver_config": map[string]string{
			"video_codec":    e2eVideoCodec,
			"audio":          "true",
			"control":        "true",
			"max_size":       "0",
			"video_bit_rate": "8000000",
		},
	}
	_ = ws.SetWriteDeadline(time.Now().Add(15 * time.Second))
	if err := ws.WriteJSON(agentConfig); err != nil {
		t.Fatalf("send AgentConfig: %v", err)
	}

	_ = ws.SetReadDeadline(time.Now().Add(120 * time.Second))
	var initMsg wsMessage
	if err := ws.ReadJSON(&initMsg); err != nil {
		t.Fatalf("read webrtc_init response: %v\n---- server log ----\n%s", err, tailFile(serverLog, 120))
	}
	if initMsg.Status != "ok" {
		t.Fatalf("webrtc_init failed: status=%q stage=%q message=%q\n---- server log ----\n%s",
			initMsg.Status, initMsg.Stage, initMsg.Message, tailFile(serverLog, 120))
	}
	if initMsg.Stage != "webrtc_init" || initMsg.SDP == "" || initMsg.DeviceIdentifier == "" {
		t.Fatalf("bad webrtc_init response: stage=%q sdp_len=%d device_identifier=%q",
			initMsg.Stage, len(initMsg.SDP), initMsg.DeviceIdentifier)
	}
	t.Logf("webrtc_init: device_identifier=%s receipt=%d answer_sdp=%d bytes",
		initMsg.DeviceIdentifier, initMsg.Receipt, len(initMsg.SDP))

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: initMsg.SDP}); err != nil {
		t.Fatalf("SetRemoteDescription(answer): %v", err)
	}

	// Wait for ICE to connect, then for the server to send the metainfo that
	// only follows a successful scrcpy Agent startup.
	waitState(t, pc, webrtc.PeerConnectionStateConnected, 45*time.Second, serverLog)

	_ = ws.SetReadDeadline(time.Now().Add(180 * time.Second))
	var metaMsg wsMessage
	if err := ws.ReadJSON(&metaMsg); err != nil {
		t.Fatalf("read webrtc_metainfo response: %v\n---- server log ----\n%s", err, tailFile(serverLog, 160))
	}
	if metaMsg.Status != "ok" || metaMsg.Stage != "webrtc_metainfo" {
		t.Fatalf("webrtc_metainfo failed: status=%q stage=%q message=%q\n---- server log ----\n%s",
			metaMsg.Status, metaMsg.Stage, metaMsg.Message, tailFile(serverLog, 160))
	}
	t.Logf("webrtc_metainfo: capabilities=%v media_meta=%v", metaMsg.Capabilities, metaMsg.MediaMeta)
	if got, _ := metaMsg.MediaMeta["video_codec"].(string); got != e2eVideoCodec {
		t.Fatalf("media_meta.video_codec = %q, want %q", got, e2eVideoCodec)
	}
	// width/height are filled from the H.264 SPS of the first key frame and
	// may legitimately still be 0 in the metainfo message (it is sent as soon
	// as the agent starts). They are logged, not asserted.
	if w, _ := metaMsg.MediaMeta["width"].(float64); w == 0 {
		t.Logf("media_meta.width is still 0 in webrtc_metainfo (SPS not parsed yet); driver video_codec=%v", metaMsg.MediaMeta["video_codec"])
	}

	// --- RTP really flows --------------------------------------------------
	if !waitUntil(25*time.Second, 100*time.Millisecond, func() bool { return videoPackets.Load() >= 10 }) {
		t.Fatalf("no video RTP packets after 25s (packets=%d bytes=%d frames=%d)\n---- server log ----\n%s",
			videoPackets.Load(), videoBytes.Load(), videoFrames.Load(), tailFile(serverLog, 160))
	}
	if videoBytes.Load() == 0 || videoFrames.Load() == 0 {
		t.Fatalf("video RTP arrived but is empty: packets=%d bytes=%d frames=%d",
			videoPackets.Load(), videoBytes.Load(), videoFrames.Load())
	}
	if got := videoCodec.Load().(string); got != webrtc.MimeTypeH264 {
		t.Fatalf("negotiated video codec = %q, want %q", got, webrtc.MimeTypeH264)
	}
	t.Logf("RTP video: packets=%d bytes=%d frames=%d codec=%v audio_packets=%d audio_codec=%v",
		videoPackets.Load(), videoBytes.Load(), videoFrames.Load(), videoCodec.Load(),
		audioPackets.Load(), audioCodec.Load())

	// A binary 0x63 key-frame request over the signalling socket must keep the
	// session alive (PLI path from doc/api.md §6).
	beforePLI := videoPackets.Load()
	_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := ws.WriteMessage(websocket.BinaryMessage, []byte{0x63}); err != nil {
		t.Fatalf("send keyframe request: %v", err)
	}
	if !waitUntil(10*time.Second, 100*time.Millisecond, func() bool { return videoPackets.Load() > beforePLI }) {
		t.Fatalf("no RTP after keyframe request (before=%d now=%d)", beforePLI, videoPackets.Load())
	}

	// --- HTTP contract cross-check ----------------------------------------
	var status statusResponse
	getJSON(t, baseURL+"/api/status", &status)
	if status.State != "RUNNING" && status.State != "DEGRADED" {
		t.Fatalf("/api/status state = %q, want RUNNING/DEGRADED", status.State)
	}
	if status.AuthEnabled {
		t.Fatal("-no-auth server reports auth_enabled=true")
	}
	if status.Pipeline.Agents < 1 {
		t.Fatalf("pipeline.agents = %d, want >= 1 after a live session", status.Pipeline.Agents)
	}
	if len(status.Pipeline.VideoCodec) == 0 {
		t.Fatalf("pipeline.video_codec is empty: %+v", status.Pipeline)
	}
	if status.Sessions.Active < 1 {
		t.Fatalf("sessions.active = %d, want >= 1", status.Sessions.Active)
	}
	t.Logf("/api/status: state=%s pipeline=%+v sessions=%+v", status.State, status.Pipeline, status.Sessions)

	var diag diagnosticsResponse
	getJSON(t, baseURL+"/api/diagnostics", &diag)
	pipeline := findPipeline(diag.Pipelines, initMsg.DeviceIdentifier)
	if pipeline == nil || pipeline.Agent == nil {
		t.Fatalf("no pipeline/agent for %q in /api/diagnostics: %+v", initMsg.DeviceIdentifier, diag.Pipelines)
	}
	if pipeline.Agent.VideoFrames == 0 {
		t.Fatalf("agent.video_frames = 0 on the server side while RTP flowed to the client")
	}
	if pipeline.Agent.VideoCodec == "" {
		t.Logf("WARNING: diagnostics agent.video_codec is empty (driver media meta not exposed yet)")
	}
	firstFrames := pipeline.Agent.VideoFrames
	firstBytes := pipeline.Agent.VideoBytes

	// The server-side frame counter must keep growing while we are watching.
	if !waitUntil(15*time.Second, 500*time.Millisecond, func() bool {
		var d diagnosticsResponse
		if err := httpGetJSON(baseURL+"/api/diagnostics", &d); err != nil {
			return false
		}
		p := findPipeline(d.Pipelines, initMsg.DeviceIdentifier)
		return p != nil && p.Agent != nil && p.Agent.VideoFrames > firstFrames
	}) {
		t.Fatalf("agent.video_frames did not grow: first=%d\n---- server log ----\n%s", firstFrames, tailFile(serverLog, 160))
	}
	getJSON(t, baseURL+"/api/diagnostics", &diag)
	pipeline = findPipeline(diag.Pipelines, initMsg.DeviceIdentifier)
	t.Logf("/api/diagnostics: agent.video_frames=%d (first=%d) agent.video_bytes=%d (first=%d)",
		pipeline.Agent.VideoFrames, firstFrames, pipeline.Agent.VideoBytes, firstBytes)

	// --- POST /api/session/stats round-trip --------------------------------
	statsBody := map[string]any{
		"device_identifier": initMsg.DeviceIdentifier,
		"receipt":           initMsg.Receipt,
		"stats": map[string]any{
			"rtt_ms": 12.5, "jitter_ms": 1.2, "packet_loss_percent": 0.0,
			"fps": 59.8, "bitrate_kbps": 4200, "video_width": 1080, "video_height": 2640,
			"frames_decoded": 1000, "frames_dropped": 0, "freeze_count": 0,
			"audio_bitrate_kbps": 96,
		},
	}
	var statsReply struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	postJSON(t, baseURL+"/api/session/stats", statsBody, &statsReply)
	if !statsReply.OK {
		t.Fatalf("/api/session/stats = %+v, want ok=true", statsReply)
	}
	getJSON(t, baseURL+"/api/diagnostics", &diag)
	session := findSession(diag.Sessions, initMsg.DeviceIdentifier, initMsg.Receipt)
	if session == nil {
		t.Fatalf("session %s/%d not present in diagnostics", initMsg.DeviceIdentifier, initMsg.Receipt)
	}
	if session.Client.RTTMs != 12.5 {
		t.Fatalf("merged client rtt = %v, want 12.5", session.Client.RTTMs)
	}
	// The session snapshot must reflect the real connection state, not the
	// state at subscriber registration time (it used to stay "new" forever
	// because the callbacks were installed after ICE had already connected).
	if session.ConnectionState != "connected" {
		t.Fatalf("diagnostics session.connection_state = %q, want connected", session.ConnectionState)
	}
	switch session.ICEState {
	case "connected", "completed":
	default:
		t.Fatalf("diagnostics session.ice_state = %q, want connected/completed", session.ICEState)
	}
	t.Logf("/api/session/stats merged into diagnostics: rtt=%v connection=%q ice=%q",
		session.Client.RTTMs, session.ConnectionState, session.ICEState)

	// --- keyframe HTTP API -------------------------------------------------
	var keyframeReply struct {
		OK bool `json:"ok"`
	}
	postJSON(t, baseURL+"/api/session/keyframe", map[string]any{"device_identifier": initMsg.DeviceIdentifier}, &keyframeReply)
	if !keyframeReply.OK {
		t.Fatalf("/api/session/keyframe = %+v, want ok=true", keyframeReply)
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the repository root")
	}
	root := filepath.Dir(filepath.Dir(file))
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("repository root %q does not contain go.mod: %v", root, err)
	}
	return root
}

func goBin(t *testing.T) string {
	t.Helper()
	if p, err := exec.LookPath("go"); err == nil {
		return p
	}
	for _, candidate := range []string{"/usr/local/go/bin/go", "/usr/lib/go/bin/go"} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	t.Fatal("go toolchain not found in PATH; cannot build the server for the E2E test")
	return ""
}

func findADB(t *testing.T) string {
	t.Helper()
	if p, err := exec.LookPath("adb"); err == nil {
		return p
	}
	for _, candidate := range []string{
		"/opt/android-sdk/platform-tools/adb",
		filepath.Join(os.Getenv("HOME"), "Android", "Sdk", "platform-tools", "adb"),
	} {
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate
		}
	}
	t.Fatalf("adb not found; add Android platform-tools to PATH to run the real-device E2E test")
	return ""
}

func run(t *testing.T, timeout time.Duration, what string, name string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s failed: %v\n%s", what, err, out)
	}
	return string(out)
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve a free TCP port: %v", err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func waitHealthy(baseURL string, exited chan error, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 3 * time.Second}
	var lastErr error
	for time.Now().Before(deadline) {
		select {
		case err := <-exited:
			return fmt.Errorf("server exited before becoming healthy: %v", err)
		default:
		}
		resp, err := client.Get(baseURL + "/healthz")
		if err != nil {
			lastErr = err
			time.Sleep(200 * time.Millisecond)
			continue
		}
		var body struct {
			Status string `json:"status"`
			State  string `json:"state"`
		}
		err = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if err == nil && resp.StatusCode == http.StatusOK && (body.State == "RUNNING" || body.State == "DEGRADED") {
			return nil
		}
		if err != nil {
			lastErr = err
		} else {
			lastErr = fmt.Errorf("/healthz returned %d state=%q", resp.StatusCode, body.State)
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("timeout after %s: %v", timeout, lastErr)
}

func newClientPeerConnection(t *testing.T) *webrtc.PeerConnection {
	t.Helper()
	m := &webrtc.MediaEngine{}
	register := func(codec webrtc.RTPCodecParameters, kind webrtc.RTPCodecType) {
		if err := m.RegisterCodec(codec, kind); err != nil {
			t.Fatalf("register codec %s: %v", codec.MimeType, err)
		}
	}
	// Must match the server's baseline H.264 variant (profile-level-id=42001f)
	// and its Opus parameters, otherwise the answer cannot be applied.
	register(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   90000,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42001f",
			RTCPFeedback: []webrtc.RTCPFeedback{
				{Type: "nack", Parameter: ""},
				{Type: "nack", Parameter: "pli"},
				{Type: "ccm", Parameter: "fir"},
			},
		},
		PayloadType: 102,
	}, webrtc.RTPCodecTypeVideo)
	register(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeOpus,
			ClockRate:   48000,
			Channels:    2,
			SDPFmtpLine: "minptime=10;maxptime=20;useinbandfec=1;stereo=1;sprop-stereo=1",
		},
		PayloadType: 111,
	}, webrtc.RTPCodecTypeAudio)

	i := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(m, i); err != nil {
		t.Fatalf("RegisterDefaultInterceptors: %v", err)
	}
	api := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(i))
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("NewPeerConnection: %v", err)
	}
	return pc
}

func waitState(t *testing.T, pc *webrtc.PeerConnection, want webrtc.PeerConnectionState, timeout time.Duration, serverLog string) {
	t.Helper()
	if waitUntil(timeout, 100*time.Millisecond, func() bool { return pc.ConnectionState() == want }) {
		return
	}
	t.Fatalf("peer connection never reached %s (now %s)\n---- server log ----\n%s",
		want, pc.ConnectionState(), tailFile(serverLog, 160))
}

func waitUntil(timeout, interval time.Duration, fn func() bool) bool {
	deadline := time.Now().Add(timeout)
	for {
		if fn() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(interval)
	}
}

func findPipeline(pipelines []pipelineView, deviceIdentifier string) *pipelineView {
	for i := range pipelines {
		if pipelines[i].DeviceIdentifier == deviceIdentifier {
			return &pipelines[i]
		}
	}
	for i := range pipelines {
		if pipelines[i].Agent != nil {
			return &pipelines[i]
		}
	}
	return nil
}

func findSession(sessions []sessionView, deviceIdentifier string, receipt uint32) *sessionView {
	for i := range sessions {
		if sessions[i].DeviceIdentifier == deviceIdentifier && sessions[i].Receipt == receipt {
			return &sessions[i]
		}
	}
	return nil
}

func httpGetJSON(url string, out any) error {
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("GET %s: HTTP %d: %s", url, resp.StatusCode, body)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func getJSON(t *testing.T, url string, out any) {
	t.Helper()
	if err := httpGetJSON(url, out); err != nil {
		t.Fatalf("%v", err)
	}
}

func postJSON(t *testing.T, url string, body any, out any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal request body: %v", err)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Post(url, "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST %s: HTTP %d: %s", url, resp.StatusCode, payload)
	}
	if err := json.Unmarshal(payload, out); err != nil {
		t.Fatalf("POST %s: decode %q: %v", url, payload, err)
	}
}

func tailFile(path string, lines int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Sprintf("<cannot read %s: %v>", path, err)
	}
	text := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(text) > lines {
		text = text[len(text)-lines:]
	}
	return strings.Join(text, "\n")
}
