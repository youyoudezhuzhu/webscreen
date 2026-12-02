package webservice

import (
	"context"
	"crypto/subtle"
	"fmt"
	"html"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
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
	// WSManager serves the WebSocket media transport (fallback for browsers
	// that cannot reach the NAS over WebRTC, e.g. behind the fnOS FN Connect
	// HTTP(S) relay where only WSS is available).
	WSManager *WebSocketManager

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

	config WebMasterConfig
	router *gin.Engine
	// fnOS unified gateway (FN Connect / remote access): the gateway forwards
	// /app/<appname>/... to a Unix socket without stripping the prefix, and
	// injects X-Trim-Userid after its own session check.
	gatewayPrefix       string
	gatewaySocket       string
	gatewayServer       *http.Server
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
		WSManager:            NewWebSocketManager(),
		health:               newHealthRegistry(),
	}
	// Both transports must serialise scrcpy startup for a device, and the
	// WebSocket fallback must be able to stop an abandoned WebRTC pipeline.
	wm.WSManager.agentInit = wm.WebRTCManager.agentInit
	wm.WSManager.BeforeAgentStart = wm.WebRTCManager.CloseIdleAgent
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

// SetGateway configures the fnOS unified-gateway entry: remote requests arrive
// on a Unix socket with the /app/<appname> prefix intact.
func (wm *WebMaster) SetGateway(prefix, socket string) {
	wm.gatewayPrefix = strings.TrimSuffix(prefix, "/")
	wm.gatewaySocket = socket
}

// prefixedHandler strips the fnOS gateway prefix and tells HTML pages which
// <base> to use. Browser requests that do not carry the prefix (direct LAN
// access on the TCP port) keep working unchanged.
func (wm *WebMaster) prefixedHandler(forGateway bool) http.Handler {
	prefix := wm.gatewayPrefix
	ginHandler := wm.router
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if forGateway {
			// Only the gateway listener is allowed to trust the fnOS session
			// headers; a TCP client could forge them.
			r.Header.Set("X-WS-Gateway", "1")
		} else {
			r.Header.Del("X-WS-Gateway")
		}
		base := "/"
		if prefix != "" && (r.URL.Path == prefix || strings.HasPrefix(r.URL.Path, prefix+"/")) {
			base = prefix + "/"
			if r.URL.Path == prefix {
				http.Redirect(w, r, prefix+"/", http.StatusTemporaryRedirect)
				return
			}
			r2 := r.Clone(r.Context())
			r2.URL.Path = strings.TrimPrefix(r.URL.Path, prefix)
			r2.Header.Set("X-WS-Base", base)
			ginHandler.ServeHTTP(w, r2)
			return
		}
		r.Header.Set("X-WS-Base", base)
		ginHandler.ServeHTTP(w, r)
	})
}

// serveHTML serves an embedded page with the deployment-dependent <base> and a
// small runtime base-path hint, so the same HTML works both at the server root
// and below /app/<appname>/ behind the fnOS gateway.
func (wm *WebMaster) serveHTML(ctx *gin.Context, name string) {
	data, err := fs.ReadFile(wm.staticFS, name)
	if err != nil {
		ctx.Status(http.StatusNotFound)
		return
	}
	base := ctx.GetHeader("X-WS-Base")
	if base == "" {
		base = "/"
	}
	inject := fmt.Sprintf(`<base href="%s"><script>window.__WS_BASE__=%q;</script>`, html.EscapeString(base), base)
	page := strings.Replace(string(data), "<head>", "<head>"+inject, 1)
	ctx.Data(http.StatusOK, "text/html; charset=utf-8", []byte(page))
}

// baseFor returns the deployment base path (used for redirects).
func (wm *WebMaster) baseFor(ctx *gin.Context) string {
	base := ctx.GetHeader("X-WS-Base")
	if base == "" {
		return "/"
	}
	return base
}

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
		wm.serveHTML(ctx, "unlock.html")
	})
	r.POST("/api/unlock", wm.handleUnlock)
	r.GET("/api/auth/info", wm.handleAuthInfo)

	r.GET("/", func(ctx *gin.Context) {
		ctx.Redirect(302, wm.baseFor(ctx)+"console")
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
			wm.serveHTML(ctx, "screen.html")
		})
		screen.GET("/ws", wm.handleScreenWS)
	}

	r.GET("/console", func(c *gin.Context) {
		wm.serveHTML(c, "console.html")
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

		// 屏幕采集模式能力检测（Root 特权采集，实验性）
		api.GET("/device/capture-mode", wm.handleCaptureMode)
		api.POST("/device/capture-mode", wm.handleCaptureMode)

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
		Handler:           wm.prefixedHandler(false),
		ReadHeaderTimeout: 10 * time.Second,
		// WebSocket connections are hijacked, so a global write timeout would
		// not help; keep the idle timeout for ordinary keep-alive requests.
		IdleTimeout: 120 * time.Second,
	}

	wm.Start()

	if wm.gatewaySocket != "" {
		if err := wm.startGatewaySocket(); err != nil {
			log.Printf("[gateway] cannot listen on %s: %v (FN Connect remote access will not work)", wm.gatewaySocket, err)
			wm.health.RecordError(CompHTTP, "gateway socket: "+err.Error())
		}
	}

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

// startGatewaySocket listens on the fnOS unified-gateway Unix socket.
func (wm *WebMaster) startGatewaySocket() error {
	_ = os.Remove(wm.gatewaySocket)
	if dir := filepath.Dir(wm.gatewaySocket); dir != "" {
		if err := os.MkdirAll(dir, 0o775); err != nil {
			return fmt.Errorf("mkdir %s: %w", dir, err)
		}
	}
	ln, err := net.Listen("unix", wm.gatewaySocket)
	if err != nil {
		return err
	}
	if err := os.Chmod(wm.gatewaySocket, 0o666); err != nil {
		log.Printf("[gateway] chmod socket: %v", err)
	}
	wm.gatewayServer = &http.Server{
		Handler:           wm.prefixedHandler(true),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		if err := wm.gatewayServer.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("[gateway] socket server stopped: %v", err)
		}
	}()
	log.Printf("fnOS gateway socket listening on %s (prefix=%s)", wm.gatewaySocket, wm.gatewayPrefix)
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
		if wm.gatewayServer != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = wm.gatewayServer.Shutdown(ctx)
			cancel()
			_ = os.Remove(wm.gatewaySocket)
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

// allowedOrigin decides whether a WebSocket upgrade from Origin is acceptable.
//
// The goal is to block cross-site WebSocket hijacking (a malicious page in the
// user's browser opening ws://<nas>:8079/screen/ws and controlling the phone)
// without breaking the legitimate ways this self-hosted app is reached:
//
//  1. direct access  http://<nas-ip>:8079        -> Origin host == Host host
//  2. reverse proxy on another port              -> same host, different port
//  3. same-machine relay (fnOS remote access, cloudflared, nginx on the NAS)
//     rewrites the Host header, so Origin can never match. Those requests come
//     from a loopback/local interface address, which a browser on another
//     machine cannot fake.
//
// Anything else is rejected and logged with the actual values, because a silent
// 403 here looks exactly like "the picture does not load".
//
// Escape hatches:
//   - webscreen_allowed_origins="https://a.example,https://b.example"
//   - webscreen_allow_any_origin=1   (old permissive behaviour)
//   - webscreen_strict_origin=1      (disable rule 3 and the allowlist)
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
	if err != nil || u.Host == "" {
		rejectOrigin(r, origin, "unparsable Origin")
		return false
	}

	originHost, _ := splitHostPortLoose(u.Host)
	hostHost, _ := splitHostPortLoose(r.Host)

	// Rule 1+2: same hostname, any port. A different port on the same host does
	// not create a cross-site attack surface, and reverse proxies commonly
	// terminate on 443/8080 while forwarding to 8079.
	if strings.EqualFold(originHost, hostHost) {
		// Still reject the (impossible in practice) case of an empty host.
		if originHost != "" {
			return true
		}
	}

	// Rule 5: fnOS unified gateway (FN Connect / remote access).
	//
	// The gateway terminates the browser connection, validates the fnOS session
	// and forwards the request to our Unix socket with Host rewritten to
	// "localhost"; the browser's Origin is the fnOS access domain
	// (e.g. https://<id>.fnos.net), so rules 1/2 can never match. The gateway
	// injects the trusted X-Trim-Userid header (only the gateway socket listener
	// sets X-WS-Gateway; the TCP listener strips it), and a same-origin
	// WebSocket handshake is tagged by the browser with
	// Sec-Fetch-Site: same-origin — a page hosted on another site sends
	// cross-site and stays rejected.
	if r.Header.Get("X-WS-Gateway") == "1" && r.Header.Get("X-Trim-Userid") != "" {
		fetchSite := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
		if fetchSite == "same-origin" || fetchSite == "same-site" {
			log.Printf("[ws] allowing WebSocket through fnOS gateway: origin=%q sec-fetch-site=%s user=%q",
				origin, fetchSite, r.Header.Get("X-Trim-Userid"))
			return true
		}
		// Some browsers/proxies omit fetch metadata. The gateway already
		// authenticated the fnOS user, so accept HTTPS origins, plus HTTP
		// origins that are clearly on the local network (fnOS web UI over
		// http://<LAN-IP>:5666 or a .local name): a cross-site page is a public
		// host and stays rejected.
		if fetchSite == "" && (strings.EqualFold(u.Scheme, "https") || isPrivateOrLocalHost(originHost)) {
			log.Printf("[ws] allowing WebSocket through fnOS gateway (no fetch metadata): origin=%q", origin)
			return true
		}
		rejectOrigin(r, origin, "gateway request without same-origin fetch metadata (Sec-Fetch-Site="+fetchSite+")")
		return false
	}

	strict := isTruthy(os.Getenv("webscreen_strict_origin"))
	if !strict {
		// Rule 3: an explicitly allowed origin/host.
		if originAllowlisted(origin, originHost) {
			return true
		}
		// Rule 4: the request comes from this machine (local relay) and the
		// forwarded Host is also this machine. A browser on another host has a
		// non-local remote address, so cross-site upgrades stay blocked.
		if isLocalHost(hostHost) && isLocalHost(remoteHost(r.RemoteAddr)) {
			log.Printf("[ws] allowing WebSocket through same-machine proxy: origin=%q host=%q peer=%q",
				origin, r.Host, r.RemoteAddr)
			return true
		}
	}

	rejectOrigin(r, origin, "origin host does not match Host")
	return false
}

// rejectOrigin logs the mismatch with everything needed to diagnose it. Rate
// limited per (origin, host) pair so a retrying browser cannot flood the log.
func rejectOrigin(r *http.Request, origin, reason string) {
	key := origin + "|" + r.Host + "|" + r.RemoteAddr
	originRejectMu.Lock()
	if originRejectSeen == nil {
		originRejectSeen = make(map[string]struct{})
	}
	_, seen := originRejectSeen[key]
	if !seen && len(originRejectSeen) < 256 {
		originRejectSeen[key] = struct{}{}
	}
	originRejectMu.Unlock()
	if seen {
		return
	}
	log.Printf("[ws] rejected WebSocket upgrade (%s): origin=%q host=%q peer=%q — "+
		"if this is a trusted reverse proxy, set webscreen_allowed_origins=%q "+
		"or webscreen_allow_any_origin=1", reason, origin, r.Host, r.RemoteAddr, origin)
	// One-shot header dump: enough to diagnose a new deployment (fnOS gateway,
	// reverse proxy, tunnel) without flooding the log on the browser retry loop.
	log.Printf("[ws]   request headers: sec-fetch-site=%q sec-fetch-mode=%q gateway=%q trim-user=%q x-forwarded-host=%q x-real-ip=%q forwarded=%q referer=%q",
		r.Header.Get("Sec-Fetch-Site"), r.Header.Get("Sec-Fetch-Mode"), r.Header.Get("X-WS-Gateway"),
		r.Header.Get("X-Trim-Userid"), r.Header.Get("X-Forwarded-Host"), r.Header.Get("X-Real-IP"),
		r.Header.Get("Forwarded"), r.Header.Get("Referer"))
	names := make([]string, 0, len(r.Header))
	for k := range r.Header {
		if strings.EqualFold(k, "Cookie") || strings.EqualFold(k, "Authorization") {
			names = append(names, k+"=<redacted>")
			continue
		}
		names = append(names, k)
	}
	sort.Strings(names)
	log.Printf("[ws]   header names: %v", names)
}

var (
	originRejectMu   sync.Mutex
	originRejectSeen map[string]struct{}

	localHostOnce sync.Once
	localHostSet  map[string]struct{}
)

// splitHostPortLoose splits "host:port", "[::1]:port" or a bare host.
func splitHostPortLoose(v string) (host, port string) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", ""
	}
	if h, p, err := net.SplitHostPort(v); err == nil {
		return strings.Trim(h, "[]"), p
	}
	return strings.Trim(v, "[]"), ""
}

// remoteHost extracts the address part of r.RemoteAddr.
func remoteHost(remoteAddr string) string {
	h, _ := splitHostPortLoose(remoteAddr)
	return h
}

// isLocalHost reports whether host refers to this machine: loopback, localhost,
// the wildcard address, or one of the local interface addresses.
// isPrivateOrLocalHost reports whether host is obviously on the local network
// (loopback, RFC1918, IPv6 ULA/link-local, single-label name or .local/.lan).
// Used only for gateway-forwarded requests that fnOS already authenticated.
func isPrivateOrLocalHost(host string) bool {
	host = strings.ToLower(strings.Trim(host, "[]"))
	if host == "" {
		return false
	}
	if isLocalHost(host) {
		return true
	}
	if !strings.Contains(host, ".") {
		return true // "nas", "fnos" ... intranet names
	}
	for _, suffix := range []string{".local", ".lan", ".home", ".internal"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			switch {
			case ip4[0] == 10:
				return true
			case ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31:
				return true
			case ip4[0] == 192 && ip4[1] == 168:
				return true
			case ip4[0] == 169 && ip4[1] == 254:
				return true
			}
		} else {
			if ip[0]&0xfe == 0xfc || (ip[0] == 0xfe && ip[1]&0xc0 == 0x80) {
				return true
			}
		}
	}
	return false
}

func isLocalHost(host string) bool {
	host = strings.ToLower(strings.Trim(host, "[]"))
	if host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() {
			return true
		}
		localHostOnce.Do(func() {
			localHostSet = make(map[string]struct{})
			if addrs, err := net.InterfaceAddrs(); err == nil {
				for _, a := range addrs {
					if n, ok := a.(*net.IPNet); ok {
						localHostSet[n.IP.String()] = struct{}{}
					}
				}
			}
		})
		if _, ok := localHostSet[ip.String()]; ok {
			return true
		}
		return false
	}
	return false
}

// originAllowlisted matches an exact origin or an exact origin host.
func originAllowlisted(origin, originHost string) bool {
	raw := strings.TrimSpace(os.Getenv("webscreen_allowed_origins"))
	if raw == "" {
		return false
	}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.EqualFold(entry, origin) {
			return true
		}
		if h, _ := splitHostPortLoose(entry); h != "" && strings.EqualFold(h, originHost) {
			return true
		}
	}
	return false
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
