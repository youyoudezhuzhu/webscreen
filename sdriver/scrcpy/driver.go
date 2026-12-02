package scrcpy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"webscreen/sdriver"
	"webscreen/sdriver/comm"
	"webscreen/utils"
)

type ScrcpyDriver struct {
	VideoChan   chan sdriver.AVBox
	AudioChan   chan sdriver.AVBox
	ControlChan chan sdriver.Event

	// LinearBuffer 管理器
	videoBuffer *comm.LinearBuffer
	audioBuffer *comm.LinearBuffer

	mediaMeta  sdriver.MediaMeta
	deviceName string

	videoConn   net.Conn
	audioConn   net.Conn
	controlConn net.Conn

	options map[string]string

	capabilities sdriver.DriverCaps

	ctx       context.Context
	cancel    context.CancelFunc
	adbClient *ADBClient
	scid      string
	// socketName string

	// localMode is true when webscreen runs on the device itself (root, no adb)
	localMode bool
	// handle of the locally started scrcpy server
	localServerCmd *exec.Cmd
	localServerCtx context.Context

	// captureMode is standard | root | auto (see config.go). secureCapture is
	// the effective decision for this session (server launched as AID_SYSTEM,
	// secure mirror virtual display). Both are opt-in and never affect the
	// standard path.
	captureMode   string
	secureCapture bool
	// systemUID is the result of the su 1000 capability probe (diagnostics).
	systemUID bool

	// dead becomes true as soon as the scrcpy session is gone, so that a new
	// session rebuilds the pipeline instead of reusing a dead one.
	dead atomic.Bool
	// audioDead tracks the audio channel only. Audio is independent: losing it
	// must not stop video or control (requirement 4.5).
	audioDead atomic.Bool

	cacheMutex         sync.RWMutex
	LastVPS            []byte
	LastSPS            []byte
	LastPPS            []byte
	LastIDR            []byte
	LastPTS            uint64
	LastIDRRequestTime time.Time
}

// 一个ScrcpyDriver对应一个scrcpy实例，通过本地端口建立三个连接：视频、音频、控制
func New(config map[string]string) (*ScrcpyDriver, error) {
	var err error
	da := &ScrcpyDriver{
		VideoChan:   make(chan sdriver.AVBox, 10),
		AudioChan:   make(chan sdriver.AVBox, 10),
		ControlChan: make(chan sdriver.Event, 10),

		videoBuffer: comm.NewLinearBuffer(0),
		audioBuffer: comm.NewLinearBuffer(4 * 1024 * 1024), // 4MB 音频缓冲区

		// A fixed SCID made every session compete for the same abstract socket
		// name (and, in adb mode, the same reverse tunnel), so a second device -
		// or a reconnect before the previous server exited - could not stream.
		scid: newSCID(),

		capabilities: sdriver.DriverCaps{
			IsAndroid: true,
		},
	}
	da.ctx, da.cancel = context.WithCancel(context.Background())
	da.localMode = utils.IsLocalRootMode()
	da.adbClient = NewADBClient(config["deviceID"], da.scid, da.ctx)

	// scrcpy defaults video/audio/control to true. The web UI omits them
	// entirely for a device that was never configured, which would leave the
	// server waiting for stream sockets that we never open, so apply the same
	// defaults here and always pass every flag explicitly.
	if config["video"] == "" {
		config["video"] = "true"
	}
	if config["audio"] == "" {
		config["audio"] = "true"
	}
	if config["control"] == "" {
		config["control"] = "true"
	}
	if config["video_codec"] == "" {
		config["video_codec"] = "h264"
	}

	data, err := scrcpyServerData.ReadFile(SCRCPY_EMBED_PATH)
	if err != nil {
		log.Printf("[scrcpy] read scrcpy-server failed: %v", err)
		return nil, err
	}

	// The host listener port must be unique per session: it used to be the
	// constant 27183, so the second concurrently streamed device failed with
	// "bind: address already in use".
	localPort := SCRCPY_PROXY_PORT_DEFAULT
	if !da.localMode {
		if p, perr := allocateLocalPort(); perr == nil {
			localPort = p
		} else {
			log.Printf("[scrcpy] cannot allocate a local port, falling back to %s: %v", SCRCPY_PROXY_PORT_DEFAULT, perr)
		}
	}
	scrcpyServerPath := SCRCPY_SERVER_ANDROID_DST

	if da.localMode {
		// Running on the device itself: no adb, no reverse tunnel and no push.
		// The scrcpy server is started locally and listens on an abstract
		// socket that we connect to directly.
		scrcpyServerPath, err = writeLocalScrcpyServer(data)
		if err != nil {
			log.Printf("[scrcpy] store scrcpy-server failed: %v", err)
			return nil, err
		}
		log.Printf("[scrcpy] on-device mode (root, no adb), scrcpy-server stored at %s", scrcpyServerPath)
	} else {
		SCRCPY_SERVER_LOCAL_PATH := os.TempDir() + "/scrcpy-server"
		err = os.WriteFile(SCRCPY_SERVER_LOCAL_PATH, data, 0755)
		if err != nil {
			log.Printf("[scrcpy] write scrcpy-server to local file failed: %v", err)
			return nil, err
		}

		da.adbClient.ReverseRemove(fmt.Sprintf("localabstract:scrcpy_%s", da.scid))
		err = da.adbClient.Reverse(fmt.Sprintf("localabstract:scrcpy_%s", da.scid), "tcp:"+localPort)
		if err != nil {
			log.Printf("[scrcpy] Set up reverse tunnel failed: %v", err)
			// listener.Close()
			return nil, err
		}
		log.Printf("[scrcpy] set up reverse tunnel success: localabstract:scrcpy_%s -> tcp:%s", da.scid, localPort)

		err = da.adbClient.PushScrcpyServer(SCRCPY_SERVER_LOCAL_PATH, SCRCPY_SERVER_ANDROID_DST)
		if err != nil {
			log.Printf("[scrcpy] Push scrcpy-server failed: %v", err)
			return nil, err
		}
		os.Remove(SCRCPY_SERVER_LOCAL_PATH)
	}

	if !da.supportOpusAudio() {
		config["audio"] = "false"
		log.Println("[scrcpy] Device does not support Opus audio encoding, disabling audio.")
		da.ControlChan <- sdriver.TextMsgEvent{Msg: "[scrcpy] Device does not support Opus audio encoding, disabling audio."}
	}

	var listener net.Listener
	if da.localMode {
		// The scrcpy server accepts every stream socket before sending the
		// device metadata, so tell the listener how many connections to open.
		streams := 1 // video is always on for this driver
		if config["audio"] == "true" {
			streams++
		}
		if config["control"] == "true" {
			streams++
		}
		listener = newAbstractListener(fmt.Sprintf("scrcpy_%s", da.scid), LOCAL_CONNECT_TIMEOUT, streams)
	} else {
		listener, err = net.Listen("tcp", ":"+localPort)
		if err != nil {
			log.Printf("[scrcpy] Listen port failed: %v", err)
			return nil, err
		}
	}
	// 失败时必须收尾：listener 不关会让 tcp 端口 / 抽象 socket 一直被占，
	// reverse 隧道与已建立的连接也会残留下来，下一次会话就会撞端口或连到残留的
	// server，在读取设备元数据时再次拿到 EOF —— 这正是用户偶尔看到的
	// "服务器错误: failed to ensure agent: EOF" 的来源。
	// 注意 New() 原有的失败分支只处理了 Accept 失败；readDeviceMeta 失败那条
	// 路径此前是直接 return 的，漏掉了全部清理。
	setupOK := false
	defer func() {
		if setupOK {
			return
		}
		if listener != nil {
			listener.Close()
		}
		for _, c := range []net.Conn{da.videoConn, da.audioConn, da.controlConn} {
			if c != nil {
				c.Close()
			}
		}
		da.cleanupTunnel()
	}()

	// da.adbClient.cancel()
	log.Printf("[scrcpy] driver config: %v", config)
	video_codec_options := ""
	max_size, err := strconv.Atoi(config["max_size"])
	if err != nil {
		max_size = 3840
	}
	max_fps, err := strconv.Atoi(config["max_fps"])
	if err != nil {
		max_fps = 120
	}
	video_bit_rate_str, ok := config["video_bit_rate"]
	if !ok || video_bit_rate_str == "" {
		video_bit_rate_str = "4M"
		config["video_bit_rate"] = "4M" // 默认 4 Mbps
	}
	video_bit_rate, err := utils.ParseBitrate(video_bit_rate_str)
	if err != nil {
		return nil, fmt.Errorf("invalid video bit rate: %v", err)
	}
	if video_bit_rate <= 0 {
		// An empty/zero bit rate would be forwarded to scrcpy and the encoder
		// would not produce any frame (this is what the web UI sends when the
		// device was never configured), so fall back to a sane default.
		log.Printf("[scrcpy] invalid video bit rate %q, falling back to 4M", video_bit_rate_str)
		video_bit_rate = 4_000_000
		config["video_bit_rate"] = "4M"
	}
	codecConfigStr := config["webrtc_codec_level"]
	if codecConfigStr != "" {
		parts := strings.Split(codecConfigStr, "||")
		mimeType := parts[1]
		sdpFmtpLine := parts[2]
		if strings.EqualFold(mimeType, "video/AV1") {
			log.Println("AV1 Main 5.1")
			// --- AV1 ---
			// PAYLOAD_TYPE_AV1_PROFILE_MAIN_5_1
			video_codec_options += "profile=1"
			kv := strings.Split(sdpFmtpLine, ";")
			for _, item := range kv {
				item = strings.TrimSpace(item)
				if strings.HasPrefix(item, "level-idx=") {
					levelStr := strings.TrimPrefix(item, "level-idx=")
					levelID64, err := strconv.ParseUint(levelStr, 10, 32)
					if err != nil {
						log.Printf("Failed to parse level-idx: %v", err)
						return nil, err
					}
					levelID := uint(levelID64)
					switch levelID {
					case 8:
						log.Println("AV1 Level 4.0")
						max_size = min(max_size, 1920)
						video_bit_rate = min(video_bit_rate, 12_000_000)
					case 9:
						log.Println("AV1 Level 4.1")
						max_size = min(max_size, 1920)
						max_fps = min(max_fps, 60)
						video_bit_rate = min(video_bit_rate, 20_000_000)
					case 12:
						log.Println("AV1 Level 5.0")
						video_bit_rate = min(video_bit_rate, 30_000_000)
					case 13:
						log.Println("AV1 Level 5.1")
						video_bit_rate = min(video_bit_rate, 40_000_000)
					case 14:
						log.Println("AV1 Level 5.2")
						video_bit_rate = min(video_bit_rate, 60_000_000)
					case 15:
						log.Println("AV1 Level 5.3")
						video_bit_rate = min(video_bit_rate, 80_000_000)
					default:
						log.Println("AV1 Unexpected Level ID:", levelID)
						if levelID < 8 {
							video_bit_rate = min(video_bit_rate, 10_000_000)
						}
						if levelID > 15 {
							video_bit_rate = min(video_bit_rate, 80_000_000)
						}
					}
				}
			}
		} else if strings.EqualFold(mimeType, "video/H265") || strings.EqualFold(mimeType, "video/HEVC") {
			// --- H.265 (HEVC) ---
			// Main Profile
			video_codec_options += "profile=1"
			// FMTP example: "profile-id=1;tier-flag=0;level-id=123"
			// level-id=123 (Level 4.1), level-id=153 (Level 5.1)
			var levelID uint
			kv := strings.Split(sdpFmtpLine, ";")
			for _, item := range kv {
				item = strings.TrimSpace(item)
				if strings.HasPrefix(item, "level-id=") {
					levelStr := strings.TrimPrefix(item, "level-id=")
					levelID64, err := strconv.ParseUint(levelStr, 10, 32)
					if err != nil {
						log.Printf("Failed to parse level-id: %v", err)
						return nil, err
					}
					levelID = uint(levelID64)
					break
				}
			}
			switch levelID {
			case 123:
				log.Println("H.265 Level 4.1")
				max_size = min(max_size, 1920)
				max_fps = min(max_fps, 60)
				video_bit_rate = min(video_bit_rate, 20_000_000)
			case 150:
				log.Println("H.265 Level 5.0")
				video_bit_rate = min(video_bit_rate, 25_000_000)
			case 153:
				log.Println("H.265 Level 5.1")
				video_bit_rate = min(video_bit_rate, 40_000_000)
			case 156:
				log.Println("H.265 Level 5.2")
				video_bit_rate = min(video_bit_rate, 50_000_000)
			case 180:
				log.Println("H.265 Level 6.0")
				video_bit_rate = min(video_bit_rate, 60_000_000)
			default:
				log.Println("H.265 Unexpected Level ID:", levelID)
				if levelID < 123 {
					video_bit_rate = min(video_bit_rate, 10_000_000)
				}
				if levelID > 180 {
					video_bit_rate = min(video_bit_rate, 60_000_000)
				}
			}
		} else if strings.EqualFold(mimeType, "video/H264") {
			// --- H.264 (AVC) ---
			// profile-level-id : Baseline (42), Main (4d), High (64)
			// level-asymmetry-allowed=1 is supposed to be always set
			video_bit_rate = min(video_bit_rate, 300_000_000)
			if strings.Contains(sdpFmtpLine, "profile-level-id=42") {
				log.Println("H.264 Baseline Profile")
				video_codec_options += "profile=1"
			} else if strings.Contains(sdpFmtpLine, "profile-level-id=4d") {
				log.Println("H.264 Main Profile")
				video_codec_options += "profile=2"
			} else if strings.Contains(sdpFmtpLine, "profile-level-id=64") {
				log.Println("H.264 High Profile")
				video_codec_options += "profile=8"
			}
		}

	}

	video_codec_options_user := config["video_codec_options"]
	if video_codec_options_user != "" {
		video_codec_options = video_codec_options_user
		log.Printf("Using user-provided video codec options: %s", video_codec_options)
	}

	options := map[string]string{
		"CLASSPATH":           scrcpyServerPath,
		"Version":             SCRCPY_VERSION,
		"scid":                da.scid,
		"max_size":            strconv.Itoa(max_size),
		"max_fps":             strconv.Itoa(max_fps),
		"video":               config["video"],
		"video_bit_rate":      strconv.Itoa(video_bit_rate),
		"video_codec":         config["video_codec"],
		"video_codec_options": video_codec_options, // bitrate-mode=2 to enable CBR
		"audio":               config["audio"],
		// "audio_bit_rate":      config["audio_bit_rate"],
		// "audio_codec_options": "durationUs=10000", // 10ms
		"control":   config["control"],
		"cleanup":   "true",
		"log_level": "info",

		"video_encoder": config["video_encoder"],
	}
	if config["video_encoder"] != "" {
		options["video_encoder"] = config["video_encoder"]
		log.Printf("Using user-specified video encoder: %s", config["video_encoder"])
	}
	if config["no_video_codec_options"] == "true" {
		delete(options, "video_codec_options")
		log.Println("User requested to disable video codec options, ignoring all codec options.")
	}
	da.captureMode = strings.ToLower(strings.TrimSpace(config["capture_mode"]))
	if da.captureMode == "" {
		// Default capture mode is "auto": privileged capture is used when the
		// device allows it (su 1000 / AID_SYSTEM reachable), otherwise the
		// standard shell capture path is kept. This matches the operator's
		// request that rooted devices default to root capture.
		// Backward compatibility with the first experimental parameter name:
		if config["secure_capture"] == "true" {
			da.captureMode = "root"
		} else {
			da.captureMode = "auto"
		}
	}
	if da.captureMode == "root" || da.captureMode == "auto" {
		probe := da.probeSecureSupport()
		da.systemUID = probe.SystemUIDAvailable
		if probe.SystemUIDAvailable {
			da.secureCapture = true
			log.Printf("[scrcpy] capture mode %s: privileged capture enabled (server runs as AID_SYSTEM)", da.captureMode)
		} else if da.captureMode == "root" {
			log.Printf("[scrcpy] capture mode root requested but unavailable: %s", probe.SecureCaptureReason)
			return nil, fmt.Errorf("secure capture unavailable: %s", probe.SecureCaptureReason)
		} else {
			log.Printf("[scrcpy] capture mode auto: falling back to standard capture (%s)", probe.SecureCaptureReason)
		}
	}

	if da.secureCapture {
		// The patched scrcpy-server reads this option and creates a SECURE
		// mirror virtual display (FLAG_SECURE capture). Without it the server
		// runs in standard mode even if launched as uid 1000.
		options["secure_capture"] = "true"
	}

	if config["new_display"] == "true" {
		// scrcpy's --new-display format is "[<width>x<height>][/<dpi>]".
		// This used to be built from max_fps, i.e. "1080x2400/60" was sent as a
		// 60 dpi display (unusably large UI) and an empty max_fps made the
		// server abort while parsing. DPI is now an explicit setting.
		dpi := 420
		if v, err := strconv.Atoi(config["new_display_dpi"]); err == nil && v > 0 {
			dpi = v
		}
		res := strings.TrimSpace(config["resolution"])
		if res == "" {
			// Empty size => use the main display size. The "/<dpi>" form must be
			// used because the argv builder drops empty values entirely.
			options["new_display"] = fmt.Sprintf("/%d", dpi)
		} else if strings.Contains(res, "x") {
			options["new_display"] = fmt.Sprintf("%s/%d", res, dpi)
		} else {
			log.Printf("[scrcpy] ignoring invalid new_display resolution %q (expected <width>x<height>)", res)
			options["new_display"] = fmt.Sprintf("/%d", dpi)
		}
		log.Printf("[scrcpy] creating virtual display: new_display=%q", options["new_display"])

		// Optional virtual-display switches (all supported by scrcpy 5.0.1).
		if config["flex_display"] == "true" {
			options["flex_display"] = "true"
		}
		if config["keep_active"] == "true" {
			options["keep_active"] = "true"
		}
		if config["vd_system_decorations"] == "false" {
			options["vd_system_decorations"] = "false"
		}
	}

	if da.localMode {
		// With tunnel_forward the scrcpy server creates the listener itself
		// (LocalServerSocket -> abstract socket) and accepts the three
		// connections on it. The dummy byte must be turned off so the stream
		// framing stays identical to the adb (reverse tunnel) mode.
		options["tunnel_forward"] = "true"
		options["send_dummy_byte"] = "false"
	}

	if da.localMode {
		if err := da.startLocalScrcpyServer(options); err != nil {
			log.Printf("[scrcpy] start local scrcpy server failed: %v", err)
			listener.Close()
			return nil, err
		}
	} else if da.secureCapture {
		da.adbClient.StartScrcpyServerAsSystem(options)
	} else {
		da.adbClient.StartScrcpyServer(options)
	}
	da.options = options
	// log.Println("Scrcpy server started successfully")
	// conns := make([]net.Conn, 3)
	log.Println("start tcp listening")

	// 设置一个总的超时时间，如果在这个时间内没有建立所有连接，就认为失败
	// scrcpy-server 启动失败通常会很快退出，或者根本连不上。
	// 这个预算从 StartScrcpyServer 返回时开始计时，其中已经包含它内部的
	// 2 秒等待和 adb shell 启动耗时；5 秒在慢设备/模拟器上会让 scrcpy
	// 还没完成启动就被判超时，因此留出足够余量（仍由外层重试兜底）。
	timeout := time.Second * 15
	if tcpListener, ok := listener.(*net.TCPListener); ok {
		tcpListener.SetDeadline(time.Now().Add(timeout))
	}

	if options["video"] == "true" {
		conn, err := listener.Accept()
		if err != nil {
			log.Printf("[scrcpy] Accept failed (可能是 scrcpy-server 启动失败): %v", err)
			listener.Close()
			da.cleanupTunnel()
			return nil, fmt.Errorf("failed to accept connection from scrcpy-server: %v", err)
		}
		err = da.readDeviceMeta(conn)
		if err != nil {
			log.Println("Failed to read device metadata:", err)
			return nil, err
		}
		log.Printf("[scrcpy] Connected Device: %s", da.deviceName)

		da.assignConn(conn)
	}
	if options["audio"] == "true" {
		conn, err := listener.Accept()
		if err != nil {
			log.Printf("[scrcpy] Accept failed (可能是 scrcpy-server 启动失败): %v", err)
			listener.Close()
			da.cleanupTunnel()
			return nil, fmt.Errorf("failed to accept connection from scrcpy-server: %v", err)
		}
		da.assignConn(conn)
	}
	if options["control"] == "true" {
		conn, err := listener.Accept()
		if err != nil {
			log.Printf("[scrcpy] Accept failed (可能是 scrcpy-server 启动失败): %v", err)
			listener.Close()
			da.cleanupTunnel()
			return nil, fmt.Errorf("failed to accept connection from scrcpy-server: %v", err)
		}
		da.controlConn = conn
		da.capabilities.CanControl = true
		da.capabilities.CanClipboard = true
		// Do not claim UHID support unconditionally: when /dev/uhid is missing
		// or not accessible, the scrcpy server's controller throws a fatal
		// error on the first UHID message and the whole stream dies. Probing
		// lets the UI disable those buttons instead.
		//
		// In privileged mode the server runs as uid 1000 (AID_SYSTEM), which is
		// not in the "uhid" group, so /dev/uhid is not writable: keep UHID off
		// and let touch/keyboard injection (control channel) do the work.
		da.capabilities.CanUHID = da.detectUHID() && !da.secureCapture
		log.Println("Scrcpy Control Connection Established")
	}

	listener.Close()

	// "--start-app" is not a server option: the scrcpy client sends it as a
	// control message after the session is up. Do the same here so that a
	// virtual display can be populated with a specific app.
	if startApp := strings.TrimSpace(config["start_app"]); startApp != "" && da.controlConn != nil {
		if err := da.SendStartApp(startApp); err != nil {
			log.Printf("[scrcpy] start app %q failed: %v", startApp, err)
		} else {
			log.Printf("[scrcpy] requested start of app %q", startApp)
		}
	}

	// 甜点值
	if da.videoConn != nil {
		if tcpConn, ok := da.videoConn.(*net.TCPConn); ok {
			tcpConn.SetReadBuffer(4 * 1024 * 1024)
		}
	}
	if da.audioConn != nil {
		if tcpConn, ok := da.audioConn.(*net.TCPConn); ok {
			tcpConn.SetReadBuffer(64 * 1024)
		}
	}

	// 设更合理的读缓冲区大小
	// da.videoConn.(*net.TCPConn).SetReadBuffer(2 * 1024 * 1024)
	// da.audioConn.(*net.TCPConn).SetReadBuffer(64 * 1024)

	setupOK = true
	return da, nil
}

// Alive reports whether the scrcpy session is still usable. A driver becomes
// dead when the scrcpy server exits or one of the stream connections breaks
// (e.g. the UHID controller error that kills the server), and must not be
// reused for a new session in that case.
func (da *ScrcpyDriver) Alive() bool {
	return !da.dead.Load()
}

// markDead flags the session as broken exactly once.
func (da *ScrcpyDriver) markDead(reason string) {
	if da.dead.CompareAndSwap(false, true) {
		log.Printf("[scrcpy] session is dead: %s", reason)
		// Non blocking: tell the connected browsers why the stream stopped.
		select {
		case da.ControlChan <- sdriver.TextMsgEvent{Msg: "[scrcpy] " + reason + "，请重新连接"}:
		default:
		}
	}
}

// markAudioDead flags only the audio pipeline as broken.
//
// The previous code called markDead() on an audio EOF, which killed the whole
// session (video froze too) for an audio-only problem.
func (da *ScrcpyDriver) markAudioDead(reason string) {
	if da.audioDead.CompareAndSwap(false, true) {
		log.Printf("[scrcpy] audio stream is dead: %s", reason)
		if da.audioConn != nil {
			_ = da.audioConn.Close()
		}
		select {
		case da.ControlChan <- sdriver.TextMsgEvent{Msg: "[scrcpy] 音频已中断（视频与控制不受影响）"}:
		default:
		}
	}
}

// AudioAlive reports whether the audio channel is still usable.
func (da *ScrcpyDriver) AudioAlive() bool {
	return !da.audioDead.Load()
}

// newSCID returns an 8 character hexadecimal scrcpy session id.
//
// The value MUST fit in a signed 32-bit integer: the scrcpy server parses it
// with Java's Integer.parseInt(scid, 16), which throws NumberFormatException
// for anything >= 0x80000000. A fully random 32-bit value therefore failed
// ~50% of the time ("For input string: df2557ab"), which showed up as
// intermittent "cannot connect / slow first frame" because driver creation
// retries. Masking the high bit keeps the range at [0, 0x7fffffff].
func newSCID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Extremely unlikely; still avoid a constant so sessions cannot collide.
		b = [4]byte{byte(time.Now().UnixNano()), 0x5c, 0x1d, 0x01}
	}
	b[0] &= 0x7f
	if b[0] == 0 && b[1] == 0 && b[2] == 0 && b[3] == 0 {
		b[3] = 1
	}
	return hex.EncodeToString(b[:])
}

// allocateLocalPort reserves a free loopback TCP port for the scrcpy reverse
// tunnel and returns it as a string (the adb API takes a string).
func allocateLocalPort() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return strconv.Itoa(port), nil
}

// detectUHID reports whether virtual input devices can actually be created.
func (da *ScrcpyDriver) detectUHID() bool {
	if da.localMode {
		if _, err := os.Stat("/dev/uhid"); err != nil {
			log.Printf("[scrcpy] UHID unavailable: %v", err)
			return false
		}
		return true
	}
	if da.adbClient == nil {
		return false
	}
	return da.adbClient.HasUHID()
}

// probeSecureSupport runs the su-1000 capability probe (cached on the client).
func (da *ScrcpyDriver) probeSecureSupport() CaptureProbe {
	if da.localMode {
		return probeSecureCaptureLocal()
	}
	if da.adbClient == nil {
		return CaptureProbe{SecureCaptureReason: "no adb client"}
	}
	return da.adbClient.ProbeSecureCapture(8 * time.Second)
}

// SecureCapture reports whether this session runs in privileged mode.
func (da *ScrcpyDriver) SecureCapture() bool { return da.secureCapture }

// SystemUIDAvailable reports the cached result of the su-1000 probe.
func (da *ScrcpyDriver) SystemUIDAvailable() bool { return da.systemUID }

func (da *ScrcpyDriver) ShowDeviceInfo() {
	log.Printf("[scrcpy] Device Name: %s", da.deviceName)
	log.Printf("[scrcpy] media Meta: %v", da.mediaMeta)
}

// Please Ensure the input conn is not Control conn
func (da *ScrcpyDriver) assignConn(conn net.Conn) error {
	codecID := readCodecID(conn)
	switch codecID {
	case "h264", "h265", "av1":
		da.videoConn = conn
		da.mediaMeta.VideoCodec = codecID
		da.capabilities.CanVideo = true
		log.Println("Scrcpy Video Connection Established")
	case "aac ", "opus":
		da.audioConn = conn
		da.mediaMeta.AudioCodec = codecID
		da.capabilities.CanAudio = true
		log.Println("Audio Connection Established")
		// default:
		// 	da.controlConn = conn
		// 	log.Println("Scrcpy Control Connection Established")
	}
	return nil
}

func (da *ScrcpyDriver) readDeviceMeta(conn net.Conn) error {
	// 1. Device Name (64 bytes)
	nameBuf := make([]byte, 64)
	_, err := io.ReadFull(conn, nameBuf)
	if err != nil {
		return err
	}
	log.Println("read nameBuf from scrcpy: ", string(nameBuf))
	da.deviceName = string(nameBuf)
	return nil
}

func (da *ScrcpyDriver) updateVideoMetaFromSPS(sps []byte, codec string) {
	// log.Printf("last SPS len=%d, new SPS len=%d", len(da.LastSPS), len(sps))
	if da.LastSPS != nil && bytes.Equal(da.LastSPS, sps) {
		// log.Println("SPS unchanged, no need to update video meta")
		return
	}
	var spsInfo comm.SPSInfo
	var err error
	switch codec {
	case "h264":
		spsInfo, err = comm.ParseSPS_H264(sps, true)
	case "h265":
		spsInfo, err = comm.ParseSPS_H265(sps)
	default:
		log.Println("Unknown codec type for SPS parsing:", codec)
		return
	}

	if err != nil {
		log.Println("Failed to parse SPS for video meta update:", err)
		return
	}
	da.updateSize(spsInfo.Width, spsInfo.Height)
}

func (da *ScrcpyDriver) updateSize(width, height uint32) {
	da.mediaMeta.Width = width
	da.mediaMeta.Height = height
	log.Printf("[scrcpy] Updated Video Meta from session packet: Width=%d, Height=%d", da.mediaMeta.Width, da.mediaMeta.Height)
}

func readScrcpyFrameHeader(headerBuf []byte, header *ScrcpyFrameHeader) error {

	ptsAndFlags := binary.BigEndian.Uint64(headerBuf[0:8])
	packetSize := binary.BigEndian.Uint32(headerBuf[8:12])

	// 提取标志位
	isConfig := (headerBuf[0] & 0x40) != 0
	isKeyFrame := (headerBuf[0] & 0x20) != 0

	// 提取PTS (低61位)
	pts := ptsAndFlags & 0x1FFFFFFFFFFFFFFF
	header.IsConfig = isConfig
	header.IsKeyFrame = isKeyFrame
	header.PTS = pts
	header.Size = packetSize
	return nil
}

func readCodecID(conn net.Conn) string {
	// Codec ID (4 bytes)
	codecBuf := make([]byte, 4)
	if _, err := io.ReadFull(conn, codecBuf); err != nil {
		log.Println("Failed to read codec ID:", err)
		return ""
	}

	return string(codecBuf)
}

func createCopy(src []byte, context string) []byte {
	if len(src) == 0 {
		log.Printf("createCopy called with src length: %d, context: %s", len(src), context)
		log.Println("createCopy called with empty src")
		return nil
	}
	dst := make([]byte, len(src))
	copy(dst, src)
	return dst
}

func ShowFrameHeaderInfo(header ScrcpyFrameHeader) {
	log.Printf("[scrcpy] Frame Header - PTS: %d, Size: %d, IsConfig: %v, IsKeyFrame: %v",
		header.PTS, header.Size, header.IsConfig, header.IsKeyFrame)
}
