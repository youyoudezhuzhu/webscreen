package sagent

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"webscreen/sdriver"
	linuxDriver "webscreen/sdriver/linux"
	"webscreen/sdriver/scrcpy"
	"webscreen/sdriver/sunshine"

	"github.com/pion/webrtc/v4"
)

type Agent struct {
	driver     sdriver.SDriver
	driverCaps sdriver.DriverCaps
	config     AgentConfig
	// chan
	videoCh   <-chan sdriver.AVBox
	audioCh   <-chan sdriver.AVBox
	controlCh chan sdriver.Event

	// WebRTC 相关
	videoTrack        *webrtc.TrackLocalStaticRTP
	audioTrack        *webrtc.TrackLocalStaticRTP
	startTime         time.Time
	useLocalTimestamp bool

	// WebSocket 回调
	OnVideoFrame func([]byte)
	OnAudioFrame func([]byte)

	// done is closed by Close() so that every goroutine started by this Agent
	// can exit. The driver never closes its output channels (its reader
	// goroutines merely return), so ranging over them forever leaked one
	// goroutine per agent rebuild - i.e. on every encoder/settings change.
	done     chan struct{}
	closeOne sync.Once
	closed   atomic.Bool

	// initWarning is delivered to the browser once the session is up (e.g. a
	// privileged-capture request that had to fall back to standard capture).
	initWarning string

	// --- health metrics (read by the supervisor and the diagnostics page) ---
	videoFrames    atomic.Uint64
	videoBytes     atomic.Uint64
	lastVideoNano  atomic.Int64
	audioFrames    atomic.Uint64
	lastAudioNano  atomic.Int64
	controlEvents  atomic.Uint64
	idrRequests    atomic.Uint64
	writeErrors    atomic.Uint64
	startedAtNano  atomic.Int64
	lastErrAtNano  atomic.Int64
	firstFrameNano atomic.Int64
	errMu          sync.RWMutex
	lastErr        string
}

// AgentStats is a point-in-time snapshot of one agent's media pipeline. It is
// used by /api/status and /api/diagnostics so the UI never has to guess whether
// video is actually flowing.
type AgentStats struct {
	DeviceID         string    `json:"device_id"`
	Alive            bool      `json:"alive"`
	StartedAt        time.Time `json:"started_at"`
	VideoFrames      uint64    `json:"video_frames"`
	VideoBytes       uint64    `json:"video_bytes"`
	LastVideoFrameAt time.Time `json:"last_video_frame_at"`
	VideoAgeMS       int64     `json:"video_age_ms"`
	FirstFrameMS     int64     `json:"first_frame_ms"`
	AudioFrames      uint64    `json:"audio_frames"`
	LastAudioFrameAt time.Time `json:"last_audio_frame_at"`
	AudioAgeMS       int64     `json:"audio_age_ms"`
	ControlEvents    uint64    `json:"control_events"`
	IDRRequests      uint64    `json:"idr_requests"`
	WriteErrors      uint64    `json:"write_errors"`
	LastError        string    `json:"last_error,omitempty"`
	LastErrorAt      time.Time `json:"last_error_at,omitempty"`
	VideoCodec       string    `json:"video_codec,omitempty"`
	AudioCodec       string    `json:"audio_codec,omitempty"`
}

// ========================
// SAgent 负责初始化driver并接受来自sdriver的数据，并处理来自前端的控制命令。
// 提供一系列Hook
// ========================
func New(config AgentConfig, videoTrack *webrtc.TrackLocalStaticRTP, audioTrack *webrtc.TrackLocalStaticRTP) *Agent {
	sa := &Agent{
		config:            config,
		videoTrack:        videoTrack,
		audioTrack:        audioTrack,
		useLocalTimestamp: config.UseLocalTimestamp,
		done:              make(chan struct{}),
	}
	log.Printf("AVSync: %v, UseLocalTimestamp: %v", config.AVSync, config.UseLocalTimestamp)
	log.Printf("Driver config: %+v", config.DriverConfig)
	return sa
}

// isPrivilegedCaptureRequested reports whether the session asked for the
// experimental root secure-capture mode.
func isPrivilegedCaptureRequested(cfg map[string]string) bool {
	if cfg == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(cfg["capture_mode"])) {
	case "root", "auto":
		return true
	}
	return cfg["secure_capture"] == "true"
}

// driverInitAttempts 是 scrcpy 会话启动的最大尝试次数（首次 + 重试）。
const driverInitAttempts = 3

func (sa *Agent) InitDriver(finalCodec webrtc.RTPCodecParameters) error {
	// A browser that never configured a device omits driver_config entirely;
	// writing into a nil map panics the whole process (all devices go down).
	if sa.config.DriverConfig == nil {
		sa.config.DriverConfig = make(map[string]string)
	}
	sa.config.DriverConfig["webrtc_codec_level"] = fmt.Sprintf("%d||%s||%s", finalCodec.PayloadType, finalCodec.MimeType, finalCodec.SDPFmtpLine)
	switch sa.config.DeviceType {
	// case DEVICE_TYPE_DUMMY:
	// 	// 初始化 Dummy Driver
	// 	dummyDriver, err := dummy.New(sa.config.DriverConfig)
	// 	if err != nil {
	// 		log.Printf("Failed to initialize dummy driver: %v", err)
	// 		return err
	// 	}
	// 	sa.driver = dummyDriver
	case DEVICE_TYPE_ANDROID:
		// 初始化 Android Driver（失败有限重试）
		//
		// scrcpy 会话启动是一次性握手：设备端 scrcpy-server 起得慢、上一会话的
		// socket/端口尚未释放等，都会让读取设备元数据时直接拿到 EOF，用户看到的
		// 就是“服务器错误: failed to ensure agent: EOF”。这类失败多为瞬时且可恢复，
		// 而 scrcpy.New 的失败路径会释放 listener/隧道/连接，因此重试是安全的。
		sa.config.DriverConfig["deviceID"] = sa.config.DeviceID
		secureRequested := isPrivilegedCaptureRequested(sa.config.DriverConfig)
		var lastErr error
		for attempt := 1; attempt <= driverInitAttempts; attempt++ {
			androidDriver, err := scrcpy.New(sa.config.DriverConfig)
			if err == nil {
				sa.driver = androidDriver
				if attempt > 1 {
					log.Printf("Android driver initialized on attempt %d/%d", attempt, driverInitAttempts)
				}
				break
			}
			lastErr = err
			log.Printf("Failed to initialize Android driver (attempt %d/%d): %v", attempt, driverInitAttempts, err)
			// Privileged capture is an optional capability: when it cannot be
			// used (no root, su ignores the uid, old Android, secure display
			// rejected...) fall back to the standard pipeline instead of
			// failing the whole session. The browser is told why.
			if secureRequested {
				secureRequested = false
				sa.config.DriverConfig["capture_mode"] = "standard"
				sa.config.DriverConfig["secure_capture"] = "false"
				sa.initWarning = "Root 特权采集不可用，已回退到标准采集：" + err.Error()
				sa.RecordError("secure capture unavailable, falling back to standard: %v", err)
				log.Printf("[secure-capture] %v — falling back to standard capture", err)
				continue
			}
			if attempt < driverInitAttempts {
				time.Sleep(time.Duration(attempt) * 500 * time.Millisecond)
			}
		}
		if sa.driver == nil {
			return lastErr
		}
	case DEVICE_TYPE_LINUX, "xvfb":
		// 初始化 Linux Driver
		driver, err := linuxDriver.New(sa.config.DriverConfig)
		if err != nil {
			log.Printf("Failed to initialize Linux driver: %v", err)
			return err
		}
		sa.driver = driver
	case DEVICE_TYPE_SUNSHINE:
		sunshine.SSTest()
	default:
		log.Printf("Unsupported device type: %s", sa.config.DeviceType)
		return fmt.Errorf("unsupported device type: %s", sa.config.DeviceType)
	}
	sa.driverCaps = sa.driver.Capabilities()
	sa.videoCh, sa.audioCh, sa.controlCh = sa.driver.GetReceivers()
	return nil
}

func (sa *Agent) Close() {
	sa.closeOne.Do(func() {
		log.Printf("Closing agent for device %s", sa.config.DeviceID)
		sa.closed.Store(true)
		// Stop the pipelined goroutines first, so nothing tries to write to a
		// track that is already being torn down.
		close(sa.done)
		if sa.driver != nil {
			sa.driver.Stop()
		}
	})
}

// Done reports a channel that is closed when the agent is shutting down.
func (sa *Agent) Done() <-chan struct{} { return sa.done }

// RecordError stores the last pipeline error (deduplicated by the caller).
func (sa *Agent) RecordError(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	sa.errMu.Lock()
	sa.lastErr = msg
	sa.errMu.Unlock()
	sa.lastErrAtNano.Store(time.Now().UnixNano())
}

// Stats returns a snapshot of the agent's media pipeline counters.
func (sa *Agent) Stats() AgentStats {
	now := time.Now()
	st := AgentStats{
		DeviceID:      sa.config.DeviceID,
		Alive:         sa.Alive(),
		VideoFrames:   sa.videoFrames.Load(),
		VideoBytes:    sa.videoBytes.Load(),
		AudioFrames:   sa.audioFrames.Load(),
		ControlEvents: sa.controlEvents.Load(),
		IDRRequests:   sa.idrRequests.Load(),
		WriteErrors:   sa.writeErrors.Load(),
	}
	if n := sa.startedAtNano.Load(); n > 0 {
		st.StartedAt = time.Unix(0, n)
	}
	if n := sa.lastVideoNano.Load(); n > 0 {
		st.LastVideoFrameAt = time.Unix(0, n)
		st.VideoAgeMS = now.Sub(st.LastVideoFrameAt).Milliseconds()
	}
	if n := sa.firstFrameNano.Load(); n > 0 {
		st.FirstFrameMS = time.Unix(0, n).Sub(st.StartedAt).Milliseconds()
	}
	if n := sa.lastAudioNano.Load(); n > 0 {
		st.LastAudioFrameAt = time.Unix(0, n)
		st.AudioAgeMS = now.Sub(st.LastAudioFrameAt).Milliseconds()
	}
	if n := sa.lastErrAtNano.Load(); n > 0 {
		st.LastErrorAt = time.Unix(0, n)
	}
	sa.errMu.RLock()
	st.LastError = sa.lastErr
	sa.errMu.RUnlock()
	if sa.driver != nil {
		meta := sa.driver.MediaMeta()
		st.VideoCodec = meta.VideoCodec
		st.AudioCodec = meta.AudioCodec
	}
	return st
}

// Alive reports whether the underlying driver session is still usable. It is
// used to drop a dead pipeline (crashed scrcpy server, broken socket) instead
// of reusing it for the next session.
func (sa *Agent) Alive() bool {
	if sa.driver == nil {
		return false
	}
	if a, ok := sa.driver.(interface{ Alive() bool }); ok {
		return a.Alive()
	}
	return true
}

func (sa *Agent) GetCodecInfo() (string, string) {
	if sa.driver == nil {
		return "", ""
	}
	m := sa.driver.MediaMeta()
	return m.VideoCodec, m.AudioCodec
}

// Notify asks the browser(s) to display a message (toast). It is used for
// situations that are handled automatically, e.g. falling back to another
// video codec, so the user is not left wondering why the stream differs from
// what was configured.
func (sa *Agent) Notify(msg string) {
	if sa.controlCh == nil {
		log.Printf("[agent] no control channel, cannot notify: %s", msg)
		return
	}
	select {
	case sa.controlCh <- sdriver.TextMsgEvent{Msg: msg}:
	default:
		log.Printf("[agent] dropped notification: %s", msg)
	}
}

func (sa *Agent) GetMediaMeta() sdriver.MediaMeta {
	if sa.driver == nil {
		return sdriver.MediaMeta{}
	}
	return sa.driver.MediaMeta()
}

func (sa *Agent) Capabilities() sdriver.DriverCaps {
	if sa.driver == nil {
		return sdriver.DriverCaps{}
	}
	return sa.driver.Capabilities()
}

func (sa *Agent) Start() {
	// The timestamp baseline must exist before the first frame can arrive,
	// otherwise an early frame would be stamped with an enormous PTS.
	sa.startTime = time.Now()
	sa.startedAtNano.Store(sa.startTime.UnixNano())
	err := sa.driver.Start()
	if err != nil {
		log.Printf("Failed to start driver: %v", err)
		sa.RecordError("driver start failed: %v", err)
		return
	}
	go sa.ServeVideoStream()
	go sa.ServeAudioStream()

	if sa.initWarning != "" {
		sa.Notify(sa.initWarning)
		sa.initWarning = ""
	}

	sa.driver.RequestIDR(true)
}

func (sa *Agent) PLIRequest() {
	if sa.driver == nil {
		return
	}
	sa.idrRequests.Add(1)
	sa.driver.RequestIDR(false)
}

func (sa *Agent) HandleEvent(raw []byte) error {
	if !sa.driverCaps.CanControl {
		return fmt.Errorf("driver does not support control events")
	}
	// Defence in depth: the control callback runs on Pion's datachannel
	// goroutine, which has no recover. A malformed message must never be able
	// to crash the process and take every device down with it.
	defer func() {
		if r := recover(); r != nil {
			sa.RecordError("panic while handling control event: %v", r)
			log.Printf("[agent] recovered from panic in control event handler: %v", r)
		}
	}()
	event, err := sa.parseEvent(raw)
	if err != nil {
		// A malformed control message must never break the video pipeline or
		// the control channel itself: log, count it, keep going.
		sa.RecordError("parse control event: %v", err)
		log.Printf("[agent] Failed to parse control event: %v", err)
		return err
	}
	// log.Printf("Parsed control event: %+v", event)
	sa.controlEvents.Add(1)
	if err := sa.driver.SendEvent(event); err != nil {
		sa.RecordError("send control event: %v", err)
		return err
	}
	return nil
}
