package webservice

// Android 设备操作接口（doc/api.md 第 4 节）。
//
// 路由已在 webmaster.go 里接好（wm.registerDeviceOpsRoutes），本文件只负责
// 请求校验 + 调用 deviceaccess.go 的受控后端。所有接口都要求 device_id，
// 并先经过 deviceBackend.Resolve 做设备存在性校验。

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// registerDeviceOpsRoutes wires the Android device-operation endpoints
// (返回/主页/多任务/电源/锁屏/音量/静音/旋转/截图/亮灭屏/设备信息).
func (wm *WebMaster) registerDeviceOpsRoutes(api *gin.RouterGroup) {
	ops := api.Group("/device/ops")
	{
		ops.POST("/key", wm.handleDeviceKey)
		ops.POST("/rotate", wm.handleDeviceRotate)
		ops.POST("/volume", wm.handleDeviceVolume)
		ops.POST("/screenshot", wm.handleDeviceScreenshot)
		ops.POST("/screen-state", wm.handleScreenOnOff)
		ops.GET("/info", wm.handleDeviceInfo)
	}
}

// deviceKeyCodes 是 doc/api.md 第 4 节允许的按键名 → Android KEYCODE 映射。
// 说明：Android 没有独立的「锁屏」键码，lock 与 power 一样走 KEYCODE_POWER(26)，
// 由系统按当前状态执行亮屏/息屏/锁屏。sleep/wakeup 使用 223/224。
var deviceKeyCodes = map[string]int{
	"back":        4,
	"home":        3,
	"recents":     187,
	"power":       26,
	"lock":        26,
	"volume_up":   24,
	"volume_down": 25,
	"mute":        164,
	"camera":      27,
	"menu":        82,
	"enter":       66,
	"delete":      67,
	"wakeup":      224,
	"sleep":       223,
}

// deviceKeycodePassthroughRe 匹配 `keycode:<数字>` 透传形式。
var deviceKeycodePassthroughRe = regexp.MustCompile(`^keycode:([0-9]{1,5})$`)

// resolveDeviceKey 把请求里的 key 解析成 Android KEYCODE。
// 返回值只会是受控范围内的整数，后续以参数形式传给 `input keyevent`。
func resolveDeviceKey(key string) (int, error) {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" {
		return 0, apiErrorf(http.StatusBadRequest, "key is required")
	}
	if code, ok := deviceKeyCodes[k]; ok {
		return code, nil
	}
	if m := deviceKeycodePassthroughRe.FindStringSubmatch(k); m != nil {
		code, err := strconv.Atoi(m[1])
		if err == nil && code > 0 && code <= 0xFFFF {
			return code, nil
		}
	}
	return 0, apiErrorf(http.StatusBadRequest,
		"unsupported key %q (allowed: %s, or keycode:<number>)",
		key, strings.Join(sortedDeviceKeyNames(), ", "))
}

func sortedDeviceKeyNames() []string {
	names := make([]string, 0, len(deviceKeyCodes))
	for name := range deviceKeyCodes {
		names = append(names, name)
	}
	sortStrings(names)
	return names
}

// sortStrings 是一个很小的插入排序，避免为几项常量再引入 sort 依赖语义。
func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// bindJSON 统一处理 JSON 请求体：空体/坏 JSON 都返回 400。
func bindJSON(c *gin.Context, out any) error {
	if c.Request == nil || c.Request.Body == nil {
		return apiErrorf(http.StatusBadRequest, "JSON request body is required")
	}
	if err := c.ShouldBindJSON(out); err != nil {
		return apiErrorf(http.StatusBadRequest, "invalid request body: %v", err)
	}
	return nil
}

// POST /api/device/ops/key   {"device_id":"...","key":"back"}
func (wm *WebMaster) handleDeviceKey(c *gin.Context) {
	var req struct {
		DeviceID string `json:"device_id"`
		Key      string `json:"key"`
	}
	if err := bindJSON(c, &req); err != nil {
		respondDeviceError(c, err)
		return
	}
	dev, ok := resolveDeviceParam(c, req.DeviceID)
	if !ok {
		return
	}
	code, err := resolveDeviceKey(req.Key)
	if err != nil {
		respondDeviceError(c, err)
		return
	}
	if err := deviceBackend.SendKey(c.Request.Context(), dev, code); err != nil {
		respondDeviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// deviceRotationValues 把文档里的方向名映射到 Android user_rotation。
// 0 = 0°，1 = 90°，3 = 270°（2 是 180°，文档未暴露）。
var deviceRotationValues = map[string]int{
	"natural": 0,
	"left":    1,
	"right":   3,
}

// POST /api/device/ops/rotate   {"device_id":"...","orientation":"natural|left|right"}
func (wm *WebMaster) handleDeviceRotate(c *gin.Context) {
	var req struct {
		DeviceID    string `json:"device_id"`
		Orientation string `json:"orientation"`
	}
	if err := bindJSON(c, &req); err != nil {
		respondDeviceError(c, err)
		return
	}
	dev, ok := resolveDeviceParam(c, req.DeviceID)
	if !ok {
		return
	}
	orientation := strings.ToLower(strings.TrimSpace(req.Orientation))
	rotation, found := deviceRotationValues[orientation]
	if !found {
		respondDeviceError(c, apiErrorf(http.StatusBadRequest,
			"orientation must be one of: natural, left, right"))
		return
	}
	if err := deviceBackend.SetRotation(c.Request.Context(), dev, rotation); err != nil {
		respondDeviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "orientation": orientation})
}

// POST /api/device/ops/volume
//
//	{"device_id":"...","action":"up|down|mute|unmute|set","level":0-100}
func (wm *WebMaster) handleDeviceVolume(c *gin.Context) {
	var req struct {
		DeviceID string `json:"device_id"`
		Action   string `json:"action"`
		Level    *int   `json:"level"`
	}
	if err := bindJSON(c, &req); err != nil {
		respondDeviceError(c, err)
		return
	}
	dev, ok := resolveDeviceParam(c, req.DeviceID)
	if !ok {
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "up", "down", "mute", "unmute":
		// level 对这几个动作无意义，忽略。
	case "set":
		if req.Level == nil {
			respondDeviceError(c, apiErrorf(http.StatusBadRequest,
				"level is required when action=set"))
			return
		}
		if *req.Level < 0 || *req.Level > 100 {
			respondDeviceError(c, apiErrorf(http.StatusBadRequest,
				"level must be within 0-100"))
			return
		}
	default:
		respondDeviceError(c, apiErrorf(http.StatusBadRequest,
			"action must be one of: up, down, mute, unmute, set"))
		return
	}
	level, muted, err := deviceBackend.SetVolume(c.Request.Context(), dev, action, req.Level)
	if err != nil {
		respondDeviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "level": level, "muted": muted})
}

// POST /api/device/ops/screenshot   {"device_id":"..."}   → image/png
func (wm *WebMaster) handleDeviceScreenshot(c *gin.Context) {
	var req struct {
		DeviceID string `json:"device_id"`
	}
	if err := bindJSON(c, &req); err != nil {
		respondDeviceError(c, err)
		return
	}
	dev, ok := resolveDeviceParam(c, req.DeviceID)
	if !ok {
		return
	}
	png, err := deviceBackend.Screenshot(c.Request.Context(), dev)
	if err != nil {
		respondDeviceError(c, err)
		return
	}
	if len(png) == 0 {
		respondDeviceError(c, apiErrorf(http.StatusInternalServerError, "screenshot is empty"))
		return
	}
	// 截图返回二进制，不走 JSON。
	c.Data(http.StatusOK, "image/png", png)
}

// POST /api/device/ops/screen-state   {"device_id":"...","on":true}
func (wm *WebMaster) handleScreenOnOff(c *gin.Context) {
	var req struct {
		DeviceID string `json:"device_id"`
		On       *bool  `json:"on"`
	}
	if err := bindJSON(c, &req); err != nil {
		respondDeviceError(c, err)
		return
	}
	dev, ok := resolveDeviceParam(c, req.DeviceID)
	if !ok {
		return
	}
	if req.On == nil {
		respondDeviceError(c, apiErrorf(http.StatusBadRequest, "on is required"))
		return
	}
	if err := deviceBackend.SetScreenState(c.Request.Context(), dev, *req.On); err != nil {
		respondDeviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "screen_on": *req.On})
}

// GET /api/device/ops/info?device_id=...
func (wm *WebMaster) handleDeviceInfo(c *gin.Context) {
	dev, ok := resolveDeviceParam(c, c.Query("device_id"))
	if !ok {
		return
	}
	info, err := deviceBackend.Info(c.Request.Context(), dev)
	if err != nil {
		respondDeviceError(c, err)
		return
	}
	if info.Encoders == nil {
		info.Encoders = []string{}
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":              true,
		"model":           info.Model,
		"android_version": info.AndroidVersion,
		"sdk":             info.SDK,
		"resolution":      info.Resolution,
		"battery":         info.Battery,
		"charging":        info.Charging,
		"encoders":        info.Encoders,
	})
}
