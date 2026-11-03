package webservice

import (
	"context"
	"crypto/subtle"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"webscreen/utils"
	"webscreen/webservice/android"
)

type WebMasterConfig struct {
	EnableAndroidDiscover bool
}

type WebMaster struct {
	// WSConns []*websocket.Conn

	WebRTCManager *WebRTCManager

	// health is the single authoritative state/health store of the service.
	// The UI subscribes to it through /api/status; it must never infer state
	// from a PID.
	health     *healthRegistry
	supervisor *agentSupervisor

	// authMu guards pin/jwtSecret, which can now be changed at runtime from the
	// settings page (previously the PIN was read once and logged in clear).
	authMu               sync.RWMutex
	pin                  string
	UnlockAttemptRecords map[string]UnlockAttemptRecord
	unlockMu             sync.Mutex
	jwtSecret            []byte

	config              WebMasterConfig
	router              *gin.Engine
	devicesConnected    map[string]Device
	devicesDiscovered   map[string]Device
	devicesDiscoveredMu sync.RWMutex
	pauseDiscovery      bool
	staticFS            fs.FS

	host string
	port string

	httpServer *http.Server
	closeOnce  sync.Once

	// extraWarnings are non-fatal notices surfaced in /api/status.
	extraWarnings []string
}

func New(config WebMasterConfig, staticFS fs.FS) *WebMaster {
	wm := &WebMaster{
		config:               config,
		devicesDiscovered:    make(map[string]Device),
		staticFS:             staticFS,
		UnlockAttemptRecords: make(map[string]UnlockAttemptRecord),
		WebRTCManager:        NewWebRTCManager(),
		health:               newHealthRegistry(),
	}
	wm.jwtSecret = loadOrCreateJWTSecret()
	wm.supervisor = newAgentSupervisor(wm.WebRTCManager, wm.health)
	return wm
}

func Default(staticFS fs.FS) *WebMaster {
	wm := New(WebMasterConfig{
		EnableAndroidDiscover: true,
	}, staticFS)
	return wm
}

// Health exposes the registry for tests and other subsystems.
func (wm *WebMaster) Health() *healthRegistry { return wm.health }

func (wm *WebMaster) setRouter() {
	// Release mode by default: gin's debug mode prints every route and logs
	// every request. On a NAS that polls /api/status every few seconds this
	// fills the log file and burns CPU for no diagnostic value.
	if isTruthy(os.Getenv("webscreen_debug")) {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.SetMode(gin.ReleaseMode)
	}
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(accessLogger())

	// Do NOT trust X-Forwarded-For from arbitrary clients: the PIN lockout is
	// keyed by client IP, so a spoofable XFF would let an attacker rotate the
	// lockout key. Set webscreen_trusted_proxies (comma separated CIDRs) when
	// running behind a reverse proxy such as the fnOS gateway.
	if err := r.SetTrustedProxies(trustedProxies()); err != nil {
		log.Printf("SetTrustedProxies: %v", err)
	}

	// 前端资源是 //go:embed 进二进制的：升级后浏览器若沿用缓存的旧 HTML/JS，
	// 会出现"按钮在但点了没反应"（旧页面没有新脚本标签）这类极难排查的现象。
	// 因此统一禁止缓存，保证升级后刷新即生效。
	r.Use(func(c *gin.Context) {
		c.Header("Cache-Control", "no-cache, no-store, must-revalidate")
		c.Header("Pragma", "no-cache")
		c.Header("Expires", "0")
		c.Next()
	})

	subFS, _ := fs.Sub(wm.staticFS, "static")
	r.StaticFS("/static", http.FS(subFS))

	// ---------------------------------------------------------------
	// Public routes: everything the login page and the operational health
	// probes need. They must stay reachable without a token, otherwise the
	// fnOS start script and the Android app cannot tell "starting" from
	// "crashed".
	// ---------------------------------------------------------------
	r.GET("/healthz", wm.handleHealthz)

	r.GET("/unlock", func(ctx *gin.Context) {
		ctx.FileFromFS("unlock.html", http.FS(wm.staticFS))
	})
	r.POST("/api/unlock", wm.handleUnlock)
	r.GET("/api/auth/info", wm.handleAuthInfo)

	r.GET("/", func(ctx *gin.Context) {
		ctx.Redirect(302, "/console")
	})

	// ---------------------------------------------------------------
	// Authenticated routes
	// ---------------------------------------------------------------
	// Always install the auth middleware: it decides per request whether a PIN
	// is currently configured, so enabling/disabling auth from the settings page
	// takes effect immediately instead of after a restart.
	r.Use(wm.HybridAuthMiddleware())

	screen := r.Group("/screen")
	{
		screen.GET("/:id", func(ctx *gin.Context) {
			ctx.FileFromFS("screen.html", http.FS(wm.staticFS))
		})
		screen.GET("/ws", wm.handleScreenWS)
	}

	r.GET("/console", func(c *gin.Context) {
		c.FileFromFS("console.html", http.FS(wm.staticFS))
	})
	api := r.Group("/api")
	{
		api.GET("/device/list", wm.handleListDevices)
		api.POST("/device/connect", wm.handleConnectDevice)
		api.POST("/device/pair", wm.handlePairDevice)
		api.GET("/device/configDescription", wm.handleDeviceConfigDescription)

		// 统一设备管理（USB / Wi-Fi）：设备列表、事件日志、命名与连接控制
		api.GET("/adb/devices", wm.handleADBDevices)
		api.GET("/adb/events", wm.handleADBEvents)
		api.POST("/adb/usb/rescan", wm.handleADBRescanUSB)
		api.POST("/adb/device/name", wm.handleADBSetName)
		api.POST("/adb/device/wifi", wm.handleADBAddWiFi)
		api.POST("/adb/device/remove", wm.handleADBRemove)
		api.POST("/adb/device/disconnect", wm.handleADBDisconnect)
		api.POST("/adb/device/reconnect", wm.handleADBReconnect)

		// 受控端背光（隐私保护：屏幕黑，但不锁屏，串流照常）
		api.POST("/screen/backlight", wm.handleBacklight)

		// 服务状态 / 健康检查 / 诊断（UI 只订阅这些接口展示状态）
		api.GET("/status", wm.handleStatus)
		api.GET("/diagnostics", wm.handleDiagnostics)
		api.POST("/session/stats", wm.handleSessionStats)
		api.POST("/session/keyframe", wm.handleRequestKeyFrame)

		// 控制权治理：单控制者 / 只读 / 控制权交接
		api.GET("/control/state", wm.handleControlState)
		api.POST("/control/mode", wm.handleSetControlMode)
		api.POST("/control/take", wm.handleTakeControl)
		api.POST("/control/release", wm.handleReleaseControl)
		api.POST("/control/heartbeat", wm.handleControlHeartbeat)

		// 认证管理：登出、设置/修改 PIN
		api.POST("/auth/logout", wm.handleLogout)
		api.POST("/auth/pin", wm.handleSetPIN)

		// 设备操作（返回/主页/多任务/电源/音量/旋转/截图...）
		wm.registerDeviceOpsRoutes(api)
		// 文件管理（上传/下载/浏览/重命名/删除/APK 安装）
		wm.registerFileRoutes(api)
	}

	wm.router = r
}

// SetPIN sets the PIN used for web access.
//
// An empty PIN no longer silently opens the device to the whole LAN: main()
// either provides a PIN, generates and persists one, or the operator passed
// -no-auth explicitly. Either way the value is never logged.
func (wm *WebMaster) SetPIN(pin string) {
	wm.authMu.Lock()
	defer wm.authMu.Unlock()
	wm.pin = pin
	if pin == "" {
		log.Println("PIN authentication is DISABLED (explicit -no-auth)")
	} else {
		log.Println("PIN authentication enabled")
	}
}

func (wm *WebMaster) authMode() string {
	if wm.authEnabled() {
		return "pin"
	}
	return "none"
}

// pinMatches compares in constant time to avoid a timing side channel.
func (wm *WebMaster) pinMatches(candidate string) bool {
	wm.authMu.RLock()
	want := wm.pin
	wm.authMu.RUnlock()
	return subtle.ConstantTimeCompare([]byte(want), []byte(candidate)) == 1
}

// Start brings the service up: state machine, device manager and supervisor.
// It is separate from Serve so that a failed HTTP bind leaves a clear ERROR
// state instead of a half-started process.
func (wm *WebMaster) Start() {
	wm.health.setState(StateStarting, "service starting")
	setStorageHealth(wm.health)

	// 统一设备管理器：USB 热插拔、RSA 授权状态与无线重连都由它跟踪。
	// 本机 root 模式下没有 adb，不需要它。
	if !utils.IsLocalRootMode() {
		android.GetManager().Start()
		wm.health.SetComponent(CompADB, CompOK, "adb device manager started", nil)
		wm.health.SetComponent(CompDevices, CompOK, "", nil)
	} else {
		wm.health.SetComponent(CompADB, CompDisabled, "on-device mode: adb is not used", nil)
		wm.health.SetComponent(CompDevices, CompOK, "local device", nil)
		wm.health.SetComponent(CompRoot, CompOK, "on-device mode", nil)
	}

	wm.health.SetComponent(CompHTTP, CompOK, "listening", nil)
	wm.supervisor.start()
	wm.health.setState(StateRunning, "service started")
}

// Serve starts the HTTP server and blocks until it stops.
func (wm *WebMaster) Serve(host, port string) error {
	wm.host = host
	wm.port = port
	wm.setRouter()

	wm.httpServer = &http.Server{
		Addr:              host + ":" + port,
		Handler:           wm.router,
		ReadHeaderTimeout: 10 * time.Second,
		// WebSocket connections are hijacked, so a global write timeout would
		// not help; keep the idle timeout for ordinary keep-alive requests.
		IdleTimeout: 120 * time.Second,
	}

	wm.Start()

	log.Printf("WebScreen %s listening on %s (mode=%s, auth=%s)",
		AppVersion, wm.httpServer.Addr, wm.modeName(), wm.authMode())
	err := wm.httpServer.ListenAndServe()
	if err != nil && err != http.ErrServerClosed {
		wm.health.SetComponent(CompHTTP, CompFailed, "listen failed: "+err.Error(), nil)
		wm.health.RecordError(CompHTTP, "listen failed: "+err.Error())
		wm.health.setState(StateError, "http listener failed: %v", err)
		return err
	}
	return nil
}

// Close shuts the service down in order: stop accepting new work, stop the
// supervisor, close every WebRTC session/agent, stop the adb manager.
func (wm *WebMaster) Close() {
	wm.closeOnce.Do(func() {
		wm.health.setState(StateStopping, "service stopping")

		if wm.httpServer != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = wm.httpServer.Shutdown(ctx)
			cancel()
		}

		wm.supervisor.stop()
		wm.WebRTCManager.CloseAll()
		if !utils.IsLocalRootMode() {
			android.GetManager().Stop()
		}
		wm.health.SetComponent(CompHTTP, CompDisabled, "stopped", nil)
		wm.health.setState(StateStopped, "service stopped")
		log.Println("WebScreen stopped")
	})
}

// AllowedOrigin decides whether a WebSocket upgrade from Origin is acceptable.
//
// Same-origin is always allowed. Cross-origin upgrades are rejected so that a
// malicious website cannot drive the phone through the user's browser
// (WebSocket hijacking). webscreen_allow_any_origin=1 restores the old
// permissive behaviour for unusual reverse-proxy setups.
func allowedOrigin(r *http.Request) bool {
	if isTruthy(os.Getenv("webscreen_allow_any_origin")) {
		return true
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		// Non-browser client (native app, script): no ambient credentials.
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

// accessLogger records only what an operator actually needs: failed requests and
// slow ones. Successful health probes, status polling and static assets are
// skipped so a long-running deployment does not fill its log with noise.
func accessLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		start := time.Now()
		c.Next()
		if path == "/healthz" || path == "/api/status" || path == "/api/diagnostics" ||
			strings.HasPrefix(path, "/static/") {
			return
		}
		latency := time.Since(start)
		status := c.Writer.Status()
		if status >= http.StatusBadRequest || latency > 2*time.Second {
			log.Printf("[http] %s %s -> %d (%s)", c.Request.Method, path, status, latency)
		}
	}
}

// trustedProxies parses webscreen_trusted_proxies into a CIDR list. The default
// (nil) means "trust nobody", which is the safe default.
func trustedProxies() []string {
	raw := strings.TrimSpace(os.Getenv("webscreen_trusted_proxies"))
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func isTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// containsDeviceID reports whether a pipeline identifier embeds the adb serial.
// Device identifiers look like "android_<deviceID>_<ip>_<port>".
func containsDeviceID(identifier, deviceID string) bool {
	if identifier == "" || deviceID == "" {
		return false
	}
	return strings.Contains(identifier, deviceID)
}
